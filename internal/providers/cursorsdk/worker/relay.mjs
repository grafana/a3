
//
// Offers the tools of a relayed MCP server as the SDK's custom tools. The
// SDK's local runtime cannot ask before an MCP tool call, so a sandboxed or
// auto-review run refuses one; it runs a custom tool, which executes in this
// process, without asking. Each call goes on to the server.
//
// The client speaks the streamable HTTP transport without a session: one POST
// per JSON-RPC request, answered in JSON or as an event stream. It sets no
// timeout, so a call that waits for the user lasts as long as the server lets
// it.

import http from "node:http";
import https from "node:https";

/**
 * Returns the SDK's customTools for the servers' pre-approved tools. A server
 * that cannot list its tools fails the turn: the agent's instructions name
 * those tools, so a turn without them would only say they are missing.
 */
export async function relayedTools(servers) {
  const tools = {};
  for (const server of servers ?? []) {
    let listed;
    try {
      listed = await listTools(server);
    } catch (error) {
      // The message names the server and the failure, never its headers.
      const reason = error instanceof Error ? error.message : String(error);
      console.error(`cursor-sdk worker: cannot list the tools of the ${server.name} MCP server: ${reason}`);
      throw new Error(`cannot list the tools of the ${server.name} MCP server: ${reason}`);
    }
    const wanted = new Set(server.tools);
    for (const tool of listed) {
      if (!wanted.delete(tool.name)) continue;
      tools[tool.name] = {
        description: tool.description ?? "",
        inputSchema: tool.inputSchema ?? { type: "object" },
        ...(tool.annotations ? { annotations: tool.annotations } : {}),
        execute: (args) => callTool(server, tool.name, args),
      };
    }
    if (wanted.size > 0) {
      console.error(`cursor-sdk worker: the ${server.name} MCP server does not list ${[...wanted].join(", ")}`);
    }
  }
  return tools;
}

async function listTools(server) {
  const tools = [];
  let cursor;
  do {
    const result = await rpc(server, "tools/list", cursor === undefined ? {} : { cursor });
    tools.push(...(Array.isArray(result.tools) ? result.tools : []));
    cursor = typeof result.nextCursor === "string" && result.nextCursor !== "" ? result.nextCursor : undefined;
  } while (cursor !== undefined);
  return tools;
}

async function callTool(server, name, args) {
  const result = await rpc(server, "tools/call", { name, arguments: args ?? {} });
  return {
    content: (Array.isArray(result.content) ? result.content : []).map(toolContent),
    isError: result.isError === true,
  };
}

/** Maps MCP content to the text and image content a custom tool returns. */
function toolContent(item) {
  if (item?.type === "text") return { type: "text", text: String(item.text ?? "") };
  if (item?.type === "image") return { type: "image", data: item.data, mimeType: item.mimeType };
  return { type: "text", text: JSON.stringify(item) };
}

let nextId = 1;

async function rpc(server, method, params) {
  const id = nextId++;
  const response = await post(server, JSON.stringify({ jsonrpc: "2.0", id, method, params }));
  if (response.status < 200 || response.status >= 300) {
    throw new Error(`the ${server.name} MCP server answered ${method} with HTTP ${response.status}`);
  }
  const message = response.type.includes("text/event-stream")
    ? fromEventStream(response.body, id)
    : JSON.parse(response.body);
  if (message?.error) {
    throw new Error(message.error.message || `the ${server.name} MCP server failed ${method}`);
  }
  return message?.result ?? {};
}

function post(server, body) {
  const url = new URL(server.url);
  const client = url.protocol === "https:" ? https : http;
  return new Promise((resolve, reject) => {
    const request = client.request(
      url,
      {
        method: "POST",
        headers: {
          ...server.headers,
          "content-type": "application/json",
          accept: "application/json, text/event-stream",
          "content-length": Buffer.byteLength(body),
        },
      },
      (response) => {
        const chunks = [];
        response.on("data", (chunk) => chunks.push(chunk));
        response.on("error", reject);
        response.on("end", () =>
          resolve({
            status: response.statusCode ?? 0,
            type: String(response.headers["content-type"] ?? ""),
            body: Buffer.concat(chunks).toString("utf8"),
          }),
        );
      },
    );
    request.on("error", reject);
    request.end(body);
  });
}

/** Returns the JSON-RPC response with id from an event stream. */
function fromEventStream(text, id) {
  for (const event of text.split(/\r?\n\r?\n/)) {
    const data = event
      .split(/\r?\n/)
      .filter((line) => line.startsWith("data:"))
      .map((line) => line.slice(5).trimStart())
      .join("\n");
    if (data === "") continue;
    const message = JSON.parse(data);
    if (message?.id === id) return message;
  }
  throw new Error("the MCP server's event stream has no response");
}
