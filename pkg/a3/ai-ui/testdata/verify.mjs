import { readFile } from "node:fs/promises";
import {
  DefaultChatTransport,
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
for await (const message of readUIMessageStream({ stream: response })) {
  rendered = message;
  const text = message.parts.find(part => part.type === "text");
  if (text) renderedText.push(text.text);
  const activity = message.parts.find(part => part.type === "data-activity");
  if (activity) activityStatuses.push(activity.data.status);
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

console.log("Vercel DefaultChatTransport rendered live text, named data, activity, and settled metadata");
