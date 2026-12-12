import { readFile } from "node:fs/promises";
import {
  DefaultChatTransport,
  readUIMessageStream,
  uiMessageChunkSchema,
  validateUIMessages,
  jsonSchema,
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
    assert.deepEqual(Object.keys(chunk.data.capabilities), ["interrupt", "followUp", "interactions", "permissionInteractions"]);
    assert.equal(typeof chunk.data.capabilities.interrupt, "boolean");
    assert.equal(typeof chunk.data.capabilities.followUp, "boolean");
    assert.equal(typeof chunk.data.capabilities.interactions, "boolean");
    assert.equal(typeof chunk.data.capabilities.permissionInteractions, "boolean");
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
const interactionStatuses = [];
for await (const message of readUIMessageStream({ stream: response })) {
  rendered = message;
  const text = message.parts.find(part => part.type === "text");
  if (text) renderedText.push(text.text);
  const activity = message.parts.find(part => part.type === "data-activity");
  if (activity) activityStatuses.push(activity.data.status);
  const conversation = message.parts.find(part => part.type === "data-conversation");
  if (conversation) processStates.push(conversation.data.state);
  const interaction = message.parts.find(part => part.type === "data-interaction");
  if (interaction) interactionStatuses.push(interaction.data.status);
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
assert.deepEqual(conversations[0].data.capabilities, {
  interrupt: true,
  followUp: false,
  interactions: true,
  permissionInteractions: true,
});
assert.equal(conversations[0].data.pid, 43122);
assert.equal(conversations[0].data.pgid, 43122);
assert.equal(conversations[0].data.exitCode, 0);
assert.equal(conversations[0].data.time, "2026-08-04T22:00:02Z");
assert.ok(processStates.includes("running"), "expected the running conversation update");
assert.equal(processStates.at(-1), "completed");
const interactions = rendered.parts.filter(part => part.type === "data-interaction");
assert.equal(interactions.length, 1, "same-ID interactions should reconcile in place");
assert.equal(interactions[0].id, "permission-1");
assert.equal(interactions[0].data.status, "completed");
assert.equal(interactions[0].data.choices[0].permissionEffect, "allow_once");
assert.deepEqual(interactions[0].data.response.choiceIds, ["allow"]);
assert.ok(interactionStatuses.includes("running"), "expected the running interaction update");
assert.equal(interactionStatuses.at(-1), "completed");

console.log("Vercel DefaultChatTransport rendered live text, named data, activity, interactions, conversation state, and settled metadata");

// This fixture is also produced by PipeStream in the Go regression test.
// Names after data- are literal SDK schema keys, including dots.
const namespaceStream = `${await readFile(new URL("namespaced-events.sse", import.meta.url), "utf8")}\n`;
const namespaceTransport = new DefaultChatTransport({
  api: "https://a3.invalid/api/chat",
  fetch: async () => new Response(namespaceStream, { headers: {
    "content-type": "text/event-stream", "x-vercel-ai-ui-message-stream": "v1",
  } }),
});
const namespaceResponse = await namespaceTransport.sendMessages({
  chatId: "namespace-test", messages: [userMessage], trigger: "submit-message",
});
let namespaceMessage;
for await (const message of readUIMessageStream({ stream: namespaceResponse, terminateOnError: true })) {
  namespaceMessage = message;
}
const applicationNotice = namespaceMessage.parts.find(part => part.type === "data-notice");
const libraryNotice = namespaceMessage.parts.find(part => part.type === "data-a3.notice");
assert.equal(applicationNotice.data.message, "application notice");
assert.equal(libraryNotice.data.message, "library notice");
assert.notEqual(applicationNotice, libraryNotice);
const validatedNames = [];
const namedSchema = name => jsonSchema({}, { validate: async value => {
  validatedNames.push(name);
  return { success: true, value };
} });
const validated = await validateUIMessages({ messages: [namespaceMessage], dataSchemas: {
  notice: namedSchema("notice"),
  "a3.notice": namedSchema("a3.notice"),
  "a3.application": namedSchema("a3.application"),
} });
assert.deepEqual(validated, [namespaceMessage]);
assert.deepEqual(validatedNames.sort(), ["a3.application", "a3.notice", "notice"]);
assert.equal((await schema.validate(libraryNotice)).success, true);
console.log("Vercel SDK preserved data-notice and data-a3.notice with separate literal schema keys");
