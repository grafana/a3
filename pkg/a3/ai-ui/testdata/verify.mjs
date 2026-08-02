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
for await (const message of readUIMessageStream({ stream: response })) {
  rendered = message;
}
assert.equal(requestBody.id, "chat-1");
assert.deepEqual(requestBody.messages, [userMessage]);
assert.equal(requestBody.trigger, "submit-message");
assert.equal(requestBody.messageId, "user-1");
assert.equal(rendered.id, "assistant-1");
assert.equal(rendered.parts[0].type, "step-start");
assert.equal(rendered.parts[1].type, "text");
assert.equal(rendered.parts[1].text, "hello");
assert.equal(rendered.parts[1].state, "done");

console.log("Vercel DefaultChatTransport accepted and rendered the A3 stream");
