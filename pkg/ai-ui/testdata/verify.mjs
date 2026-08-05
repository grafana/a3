import { readFile } from "node:fs/promises";
import {
  AbstractChat,
  DefaultChatTransport,
  lastAssistantMessageIsCompleteWithApprovalResponses,
  lastAssistantMessageIsCompleteWithToolCalls,
  readUIMessageStream,
  uiMessageChunkSchema,
} from "ai";
import assert from "node:assert/strict";

const stream = `${await readFile(new URL("ui-message-stream.sse", import.meta.url), "utf8")}\n`;
const schema = uiMessageChunkSchema();

const chunks = [
  ...stream.split("\n")
    .filter(line => line.startsWith("data: "))
    .map(line => line.slice("data: ".length))
    .filter(data => data !== "[DONE]"),
  ...(await readFile(new URL("ui-message-chunks.jsonl", import.meta.url), "utf8"))
    .trim()
    .split("\n"),
];

for (const data of chunks) {
  const chunk = JSON.parse(data);
  const result = await schema.validate(chunk);
  if (!result.success) {
    throw new Error(`invalid ${chunk.type} chunk: ${result.error}`);
  }
  if (chunk.type === "data-conversation") {
    assert.deepEqual(Object.keys(chunk.data.capabilities), ["interrupt", "followUp", "interactions"]);
    assert.equal(typeof chunk.data.capabilities.interrupt, "boolean");
    assert.equal(typeof chunk.data.capabilities.followUp, "boolean");
    assert.equal(typeof chunk.data.capabilities.interactions, "boolean");
  }
}

let requestBody;
const transport = new DefaultChatTransport({
  api: "https://a3.invalid/api/chat",
  fetch: async (_url, init) => {
    requestBody = JSON.parse(init.body);
    return new Response(stream, {
      headers: {
        "content-type": "text/event-stream",
        "x-vercel-ai-ui-message-stream": "v1",
      },
    });
  },
});
const userMessage = {
  id: "user-1",
  role: "user",
  parts: [{ type: "text", text: "hello" }],
};
const response = await transport.sendMessages({
  chatId: "chat-1",
  messages: [userMessage],
  trigger: "submit-message",
  messageId: "user-1",
});

let rendered;
const renderedText = [];
const activityStatuses = [];
const processStates = [];
for await (const message of readUIMessageStream({ stream: response })) {
  rendered = message;
  const text = message.parts.find(part => part.type === "text");
  if (text) renderedText.push(text.text);
  const activity = message.parts.find(part => part.type === "data-activity");
  if (activity) activityStatuses.push(activity.data.status);
  const conversation = message.parts.find(part => part.type === "data-conversation");
  if (conversation) processStates.push(conversation.data.state);
}
assert.equal(requestBody.id, "chat-1");
assert.deepEqual(requestBody.messages, [userMessage]);
assert.equal(requestBody.trigger, "submit-message");
assert.equal(requestBody.messageId, "user-1");
assert.equal(rendered.id, "assistant-1");
assert.deepEqual(rendered.metadata, { state: "settled" });
const lane = rendered.parts.find(part => part.type === "data-lane-status");
assert.equal(lane.id, "lane-1");
assert.equal(lane.data.phase, "queued");
assert.equal(rendered.parts[0].type, "step-start");
const text = rendered.parts.find(part => part.type === "text");
assert.equal(text.text, "hello world");
assert.equal(text.state, "done");
assert.ok(renderedText.includes("hello "), "expected an incremental text update");
const activities = rendered.parts.filter(part => part.type === "data-activity");
assert.equal(activities.length, 1, "same-ID activities should reconcile in place");
assert.equal(activities[0].id, "command-1");
assert.equal(activities[0].data.status, "completed");
assert.equal(activities[0].data.detail, "tests passed");
assert.equal(activities[0].data.textOffset, 6);
assert.ok(activityStatuses.includes("running"), "expected the running activity update");
assert.equal(activityStatuses.at(-1), "completed");
const conversations = rendered.parts.filter(part => part.type === "data-conversation");
assert.equal(conversations.length, 1, "same-ID conversation updates should reconcile in place");
assert.equal(conversations[0].id, "a3-conversation-1");
assert.equal(conversations[0].data.state, "completed");
assert.equal(conversations[0].data.provider, "codex");
assert.deepEqual(conversations[0].data.capabilities, { interrupt: true, followUp: false, interactions: false });
assert.equal(conversations[0].data.pid, 43122);
assert.equal(conversations[0].data.pgid, 43122);
assert.equal(conversations[0].data.exitCode, 0);
assert.equal(conversations[0].data.time, "2026-08-04T22:00:02Z");
assert.ok(processStates.includes("running"), "expected the running conversation update");
assert.equal(processStates.at(-1), "completed");

function fixtureStream(...chunks) {
  return `${chunks.map(chunk => `data: ${JSON.stringify(chunk)}\n\n`).join("")}data: [DONE]\n\n`;
}

function fixtureState() {
  return {
    status: "ready",
    error: undefined,
    messages: [],
    pushMessage(message) {
      this.messages.push(message);
    },
    popMessage() {
      this.messages.pop();
    },
    replaceMessage(index, message) {
      this.messages[index] = message;
    },
    snapshot(value) {
      return structuredClone(value);
    },
  };
}

class FixtureChat extends AbstractChat {}

async function interactionRoundTrip({
  chatId,
  assistantId,
  pauseChunks,
  sendAutomaticallyWhen,
  respond,
}) {
  const bodies = [];
  let resolveContinuation;
  const continuationBody = new Promise(resolve => {
    resolveContinuation = resolve;
  });
  const resumeStream = fixtureStream(
    { type: "start", messageId: assistantId },
    // This fresh step is required so automatic-submit helpers do not see the
    // completed interaction from the previous slice as the current step.
    { type: "start-step" },
    { type: "text-start", id: `${assistantId}-text` },
    { type: "text-delta", id: `${assistantId}-text`, delta: "continued" },
    { type: "text-end", id: `${assistantId}-text` },
    { type: "finish-step" },
    { type: "finish", finishReason: "stop" },
  );
  const streams = [fixtureStream(...pauseChunks), resumeStream];
  const transport = new DefaultChatTransport({
    api: "https://a3.invalid/api/chat",
    fetch: async (_url, init) => {
      const body = JSON.parse(init.body);
      bodies.push(body);
      const index = bodies.length - 1;
      if (index === 1) resolveContinuation(body);
      if (index >= streams.length) {
        throw new Error(`unexpected automatic request ${index + 1}`);
      }
      return new Response(streams[index], {
        headers: {
          "content-type": "text/event-stream",
          "x-vercel-ai-ui-message-stream": "v1",
        },
      });
    },
  });
  const state = fixtureState();
  let generated = 0;
  const chat = new FixtureChat({
    id: chatId,
    generateId: () => `generated-${++generated}`,
    state,
    transport,
    sendAutomaticallyWhen,
  });
  const userMessage = {
    id: "user-1",
    role: "user",
    parts: [{ type: "text", text: "hello" }],
  };
  await chat.sendMessage(userMessage);
  assert.deepEqual(bodies[0], {
    id: chatId,
    messages: [userMessage],
    trigger: "submit-message",
  });
  await respond(chat);
  const body = await continuationBody;
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(bodies.length, 2, "a resumed slice must not trigger an interaction loop");
  assert.equal(body.id, chatId);
  assert.equal(body.trigger, "submit-message");
  assert.equal(body.messageId, assistantId);
  return { body, state };
}

const approvalInput = {
  id: "interaction-approval",
  provider: "codex",
  kind: "permission",
  title: "Run tests?",
  message: "The agent wants to run tests.",
  decisions: [
    { id: "allow-once", label: "Allow once", description: "Run once", effect: "allow", scope: "once" },
    { id: "deny", label: "Deny", description: "Do not run", effect: "deny", scope: "once" },
  ],
  questions: [],
  context: { tool: "shell", command: "go test ./...", workdir: "", reason: "verify", detail: "" },
};
const approval = await interactionRoundTrip({
  chatId: "chat-approval",
  assistantId: "assistant-approval",
  pauseChunks: [
    { type: "start", messageId: "assistant-approval" },
    { type: "start-step" },
    {
      type: "tool-input-available",
      toolCallId: "interaction-approval",
      toolName: "a3_approval",
      input: approvalInput,
      dynamic: true,
      title: "Run tests?",
    },
    { type: "tool-approval-request", approvalId: "interaction-approval-approval", toolCallId: "interaction-approval" },
    { type: "finish-step" },
    { type: "finish", finishReason: "tool-calls" },
  ],
  sendAutomaticallyWhen: lastAssistantMessageIsCompleteWithApprovalResponses,
  respond: chat => chat.addToolApprovalResponse({
    id: "interaction-approval-approval",
    approved: true,
    reason: "approved in fixture",
  }),
});
assert.deepEqual(approval.body.messages, [
  { id: "user-1", role: "user", parts: [{ type: "text", text: "hello" }] },
  {
    id: "assistant-approval",
    role: "assistant",
    parts: [
      { type: "step-start" },
      {
        type: "dynamic-tool",
        toolName: "a3_approval",
        toolCallId: "interaction-approval",
        state: "approval-responded",
        input: approvalInput,
        title: "Run tests?",
        approval: { id: "interaction-approval-approval", approved: true, reason: "approved in fixture" },
      },
    ],
  },
]);

const questionInput = {
  id: "interaction-question",
  provider: "claude",
  kind: "question",
  title: "Input required",
  message: "Choose an environment.",
  decisions: [],
  questions: [{
    id: "environment",
    prompt: "Environment",
    kind: "select",
    required: true,
    options: [
      { id: "staging", label: "Staging", description: "" },
      { id: "production", label: "Production", description: "" },
    ],
  }],
  context: { tool: "", command: "", workdir: "", reason: "", detail: "" },
};
const questionOutput = {
  answers: [{ questionId: "environment", values: ["production"] }],
};
const question = await interactionRoundTrip({
  chatId: "chat-question",
  assistantId: "assistant-question",
  pauseChunks: [
    { type: "start", messageId: "assistant-question" },
    { type: "start-step" },
    {
      type: "tool-input-available",
      toolCallId: "interaction-question",
      toolName: "a3_interaction",
      input: questionInput,
      dynamic: true,
      title: "Input required",
    },
    { type: "finish-step" },
    { type: "finish", finishReason: "tool-calls" },
  ],
  sendAutomaticallyWhen: lastAssistantMessageIsCompleteWithToolCalls,
  respond: chat => chat.addToolOutput({
    tool: "a3_interaction",
    toolCallId: "interaction-question",
    output: questionOutput,
  }),
});
assert.deepEqual(question.body.messages.at(-1).parts.at(-1), {
  type: "dynamic-tool",
  toolName: "a3_interaction",
  toolCallId: "interaction-question",
  state: "output-available",
  input: questionInput,
  output: questionOutput,
  title: "Input required",
});

const secret = "fixture-secret-never-in-history";
const secretInput = {
  id: "interaction-secret",
  provider: "pi",
  kind: "form",
  title: "Authenticate",
  message: "",
  decisions: [],
  questions: [{ id: "token", prompt: "API token", kind: "secret", required: true, options: [] }],
  context: { tool: "", command: "", workdir: "", reason: "", detail: "" },
};
const secretResponse = {
  interactionId: "interaction-secret",
  answers: [{ questionId: "token", values: [secret] }],
};
const secretRoundTrip = await interactionRoundTrip({
  chatId: "chat-secret",
  assistantId: "assistant-secret",
  pauseChunks: [
    { type: "start", messageId: "assistant-secret" },
    { type: "start-step" },
    {
      type: "tool-input-available",
      toolCallId: "interaction-secret",
      toolName: "a3_interaction",
      input: secretInput,
      dynamic: true,
      title: "Authenticate",
    },
    { type: "finish-step" },
    { type: "finish", finishReason: "tool-calls" },
  ],
  sendAutomaticallyWhen: lastAssistantMessageIsCompleteWithToolCalls,
  respond: chat => chat.addToolOutput({
    tool: "a3_interaction",
    toolCallId: "interaction-secret",
    output: { redacted: true },
    options: { body: { a3: { interactionResponse: secretResponse } } },
  }),
});
assert.deepEqual(secretRoundTrip.body.a3, { interactionResponse: secretResponse });
assert.deepEqual(secretRoundTrip.body.messages.at(-1).parts.at(-1).output, { redacted: true });
assert.ok(!JSON.stringify(secretRoundTrip.body.messages).includes(secret), "secret entered AI SDK message history");

console.log("Vercel AI SDK rendered streams and round-tripped approval, form, and redacted secret interactions");
