
//
// Runs one turn of a Cursor local agent through the official @cursor/sdk
// package. a3 starts one worker per turn; protocol.mjs describes the
// exchange. The SDK is loaded from the folder the start request names, so
// this script can live anywhere.

import { writeFileSync } from "node:fs";
import { createInterface } from "node:readline";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { PROTOCOL_VERSION, decode, errorFields, flush, reserveStdout, send } from "./protocol.mjs";
import { relayedTools } from "./relay.mjs";
import { loopbackHelper } from "./sandbox.mjs";

reserveStdout();

/** The turn's state, shared by the request handlers. */
const turn = {
  agent: undefined,
  run: undefined,
  cancelled: false,
  /** Steers that arrived before the run started. */
  pendingSteers: [],
  /** Runs that Cursor queued from a steer; the turn waits for them too. */
  queuedRuns: [],
  finished: false,
  /** Ends a running sign-in. */
  login: undefined,
  /** The token usage of the turn's runs so far, as the SDK's TokenUsage. */
  usage: undefined,
};

/** The runs whose usage the turn already counts. */
const counted = new WeakSet();

/** Adds a run's usage to the turn's once: its RunResult.usage, else what the run reported so far. */
function countRun(run, usage = run?.usage) {
  if (run === undefined || counted.has(run)) return;
  counted.add(run);
  if (!usage) return;
  const sum = turn.usage ?? { inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0, totalTokens: 0, reasoningTokens: 0 };
  for (const key of Object.keys(sum)) sum[key] += Number(usage[key] ?? 0);
  turn.usage = sum;
}

async function loadSdk(sdkDir) {
  const entry = join(sdkDir, "node_modules", "@cursor", "sdk", "dist", "esm", "index.js");
  return import(pathToFileURL(entry).href);
}

function checkVersion(request) {
  if (request.version !== PROTOCOL_VERSION) {
    throw new Error(`a3 speaks worker protocol ${request.version}; this worker speaks ${PROTOCOL_VERSION}`);
  }
}

async function start(request) {
  checkVersion(request);
  if ((request.localNetwork || request.autoReview) && request.sandbox !== true) {
    throw new Error("LocalNetwork and AutoReview require an explicitly enabled sandbox");
  }
  const sdk = await loadSdk(request.sdkDir);
  // The SDK reads custom tools from local.customTools only, and keeps none
  // across a resume. Set on the agent, they reach every run of it, also a
  // run that a steer queues.
  const customTools = request.summarize ? {} : await relayedTools(request.relayedServers);
  const options = {
    model: request.model,
    mode: request.mode,
    ...(request.apiKey ? { apiKey: request.apiKey } : {}),
    local: {
      cwd: request.cwd,
      autoReview: request.autoReview,
      settingSources: request.settingSources,
      ...(request.sandbox === undefined ? {} : { sandboxOptions: sandboxOptions(request) }),
      enableAgentRetries: true,
      ...(Object.keys(customTools).length > 0 ? { customTools } : {}),
    },
  };
  turn.agent = request.agentId
    ? await sdk.Agent.resume(request.agentId, options)
    : await sdk.Agent.create(options);
  send({ type: "agent", agentId: turn.agent.agentId });
  if (turn.cancelled) return finish(sdk, request, { status: "cancelled" });

  if (request.summarize) {
    turn.run = await turn.agent.summarize();
  } else {
    turn.run = await turn.agent.send(request.message, {
      model: request.model,
      mode: request.mode,
      ...(request.mcpServers ? { mcpServers: request.mcpServers } : {}),
      onDelta: ({ update }) => send({ type: "update", update }),
    });
  }
  send({ type: "run", runId: turn.run.id });
  if (turn.cancelled) await cancelRun();
  for (const steer of turn.pendingSteers.splice(0)) void steerRun(steer);

  let result = await turn.run.wait();
  countRun(turn.run, result.usage);
  // A steer that Cursor queued starts a run of its own after this one.
  while (result.status === "finished" && turn.queuedRuns.length > 0 && !turn.cancelled) {
    turn.run = turn.queuedRuns.shift();
    result = await turn.run.wait();
    countRun(turn.run, result.usage);
    if (typeof result.result === "string" && result.result !== "") {
      send({ type: "update", update: { type: "text-delta", text: `\n\n${result.result}` } });
    }
  }
  return finish(sdk, request, result);
}

// In the sandbox, localNetwork runs the SDK's commands through a helper that
// allows loopback; refer to sandbox.mjs.
function sandboxOptions(request) {
  if (request.sandbox === false) return { enabled: false };
  if (request.sandbox !== true) throw new Error("invalid sandbox selection");
  const binaryPath = request.localNetwork ? loopbackHelper(request.sdkDir, request.cwd) : undefined;
  return { enabled: true, ...(binaryPath ? { binaryPath } : {}) };
}

async function finish(sdk, request, result) {
  await reportContextUsage(sdk, request);
  send({ type: "done", status: result.status, ...doneUsage(), ...(result.error ? { error: errorFields(result.error) } : {}) });
  turn.finished = true;
}

function doneUsage() {
  return turn.usage ? { usage: turn.usage } : {};
}

// Cursor keeps the conversation's context fill on its latest checkpoint.
async function reportContextUsage(sdk, request) {
  if (turn.agent === undefined) return;
  try {
    const platform = await sdk.createAgentPlatform({ workspaceRef: request.cwd });
    const checkpoint = await platform.checkpointStore.loadLatest(turn.agent.agentId);
    const details = checkpoint?.tokenDetails;
    const used = Number(details?.usedTokens ?? 0);
    const max = Number(details?.maxTokens ?? 0);
    if (max > 0) send({ type: "contextUsage", usedTokens: used, maxTokens: max });
  } catch (error) {
    console.error("cursor-sdk worker: no context usage:", errorFields(error)?.message);
  }
}

async function steerRun(request) {
  if (turn.run === undefined) {
    turn.pendingSteers.push(request);
    return;
  }
  if (typeof turn.run.steer !== "function" || turn.finished) {
    send({ type: "steered", id: request.id, outcome: "followup" });
    return;
  }
  try {
    const outcome = await turn.run.steer(request.text);
    if (outcome === "complete_delivered") {
      send({ type: "steered", id: request.id, outcome: "delivered" });
    } else if (typeof outcome === "object" && outcome?.outcome === "queued") {
      if (outcome.run) turn.queuedRuns.push(outcome.run);
      send({ type: "steered", id: request.id, outcome: "queued" });
    } else {
      send({ type: "steered", id: request.id, outcome: "followup" });
    }
  } catch (error) {
    send({ type: "steered", id: request.id, outcome: "followup", error: errorFields(error) });
  }
}

async function cancelRun() {
  turn.cancelled = true;
  const runs = [turn.run, ...turn.queuedRuns].filter((run) => run !== undefined);
  for (const run of runs) {
    try {
      await run.cancel();
    } catch (error) {
      if (error?.name !== "AbortError") console.error("cursor-sdk worker: cancel:", errorFields(error)?.message);
    }
  }
}

async function listModels(request) {
  checkVersion(request);
  const sdk = await loadSdk(request.sdkDir);
  const models = await sdk.Cursor.models.list(request.apiKey ? { apiKey: request.apiKey } : {});
  send({ type: "models", models: (Array.isArray(models) ? models : []).flatMap(modelChoice) });
  turn.finished = true;
}

// Keeps the fields a3 reads, as strings, so one odd field in Cursor's catalog
// cannot fail the whole list.
function modelChoice(model) {
  if (typeof model?.id !== "string" || model.id === "") return [];
  const text = (value) => (typeof value === "string" ? value : "");
  const list = (value) => (Array.isArray(value) ? value : []);
  const variants = list(model.variants).map((variant) => ({
    displayName: text(variant?.displayName),
    params: list(variant?.params)
      .filter((param) => typeof param?.id === "string" && param.id !== "" && param.value != null)
      .map((param) => ({ id: param.id, value: String(param.value) })),
    ...(variant?.isDefault === true ? { isDefault: true } : {}),
  }));
  const parameters = list(model.parameters)
    .filter((parameter) => typeof parameter?.id === "string" && parameter.id !== "")
    .map((parameter) => ({
      id: parameter.id,
      displayName: text(parameter.displayName),
      values: list(parameter.values)
        .filter((entry) => entry?.value != null && String(entry.value) !== "")
        .map((entry) => ({ value: String(entry.value), displayName: text(entry.displayName) })),
    }));
  return [
    {
      id: model.id,
      displayName: text(model.displayName),
      ...(parameters.length > 0 ? { parameters } : {}),
      ...(variants.length > 0 ? { variants } : {}),
    },
  ];
}

// Cursor's browser sign-in: the SDK mints a named, expiring user API key once
// the user signs in on the page. store: null keeps it out of the SDK's own
// ~/.cursor/sdk/auth.json; a3's caller keeps it.
async function login(request) {
  checkVersion(request);
  const sdk = await loadSdk(request.sdkDir);
  turn.login = new AbortController();
  const result = await sdk.Cursor.auth.login({
    openBrowser: false,
    store: null,
    signal: turn.login.signal,
    apiKeyName: request.apiKeyName,
    onLoginUrl: (url) => send({ type: "loginUrl", url }),
  });
  const credential = {
    apiKey: result.apiKey,
    ...(result.email ? { email: result.email } : {}),
    ...(result.apiKeyExpiresAtMs ? { apiKeyExpiresAtMs: result.apiKeyExpiresAtMs } : {}),
  };
  writeFileSync(request.credentialFile, JSON.stringify(credential), { mode: 0o600, flag: "wx" });
  send({ type: "login" });
  turn.finished = true;
}

function exit(code) {
  try {
    turn.agent?.close();
  } catch {
    // The process ends anyway.
  }
  // The SDK can keep handles open, so the worker exits by itself once its
  // frames have left.
  flush(() => process.exit(code));
}

/** Runs the turn's first request to its end, then exits. */
function runToEnd(work, failure) {
  work.then(
    () => exit(0),
    (error) => {
      failure(error);
      exit(0);
    },
  );
}

function handle(request) {
  switch (request.type) {
    case "start":
      runToEnd(start(request), (error) => {
        countRun(turn.run);
        send({ type: "done", status: turn.cancelled ? "cancelled" : "error", ...doneUsage(), error: errorFields(error) });
      });
      return;
    case "models":
      runToEnd(listModels(request), (error) => send({ type: "models", error: errorFields(error) }));
      return;
    case "login":
      runToEnd(login(request), (error) => send({ type: "login", error: errorFields(error) }));
      return;
    case "steer":
      void steerRun(request);
      return;
    case "cancel":
      turn.login?.abort();
      void cancelRun();
      return;
    default:
      console.error(`cursor-sdk worker: unknown request ${JSON.stringify(request.type)}`);
  }
}

process.on("SIGTERM", () => {
  if (turn.finished || turn.run === undefined) exit(0);
  else void cancelRun().finally(() => exit(0));
});

// a3 may close stdin once it has sent its requests; the turn goes on.
for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
  const request = decode(line);
  if (request === undefined) {
    console.error("cursor-sdk worker: a request line is not valid JSON");
    continue;
  }
  handle(request);
}
