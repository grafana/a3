
//
// Lets a sandboxed command serve and reach loopback ports, so a local dev
// server can start and answer, while the rest of the sandbox holds.
//
// @cursor/sdk 1.5.2 has no option for the sandbox's network: without a
// ~/.cursor/sandbox.json, a sandboxed command gets no network at all, and a
// bind on 127.0.0.1 fails with EPERM. The SDK runs every sandboxed command
// as `cursorsandbox --policy <file> [--preflight-only] -- <command>`, and
// takes a host's own helper in local.sandboxOptions.binaryPath. So the
// worker passes a small shell script there: it rewrites the policy file with
// allowLoopback, then execs the real helper with the same arguments. The
// helper itself enforces the loopback-only rule; the script only widens the
// network to loopback. If the rewrite fails, the original policy runs.
//
// Run as a script, this file rewrites the policy file named by its argument.

import { createHash } from "node:crypto";
import { chmodSync, existsSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

/** The addresses a sandboxed command may bind and reach. */
export const LOOPBACK = ["127.0.0.0/8", "::1/128", "localhost"];

/**
 * Returns the helper's policy with loopback allowed. A policy without
 * network gets a loopback-only one; an allow list gets loopback added; a
 * policy that allows all network, or no sandbox, is returned as is.
 */
export function allowLoopback(policy) {
  const sandbox = policy?.sandbox;
  if (sandbox?.type !== "workspace_readwrite" && sandbox?.type !== "workspace_readonly") return policy;
  if (sandbox.networkAccess !== true) {
    return {
      ...policy,
      sandbox: { ...sandbox, networkAccess: true },
      networkPolicy: { version: 1, default: "deny", allow: LOOPBACK },
    };
  }
  const network = policy.networkPolicy;
  if (network === undefined || network.default === "allow") return policy;
  return { ...policy, networkPolicy: { ...network, allow: [...new Set([...(network.allow ?? []), ...LOOPBACK])] } };
}

/** The real helper: the one the SDK would discover in its platform package. */
function realHelper(sdkDir) {
  const configured = process.env.CURSOR_SDK_SANDBOX_BINARY?.trim();
  if (configured) return configured;
  const pkg = `sdk-${process.platform}-${process.arch}`;
  return join(sdkDir, "node_modules", "@cursor", pkg, "bin", "cursorsandbox");
}

function shellQuote(value) {
  return `'${value.replaceAll("'", `'\\''`)}'`;
}

/**
 * The sandbox files the SDK reads: the user's and the workspace's. When one
 * exists, its network rule is the user's choice, and the policy stays as is.
 */
export function sandboxConfigFiles(cwd, home = homedir()) {
  return [join(home, ".cursor", "sandbox.json"), join(cwd, ".cursor", "sandbox.json")];
}

/**
 * Returns the path of a helper script that allows loopback and runs the real
 * helper, written next to this file. Undefined when the user or the
 * workspace has its own sandbox file, when there is no real helper to wrap,
 * or on Windows, which has no shell for the script: the SDK then finds its
 * own helper, and loopback stays blocked.
 */
export function loopbackHelper(sdkDir, cwd, home = homedir()) {
  if (process.platform === "win32") return undefined;
  const configured = sandboxConfigFiles(cwd, home).find((file) => existsSync(file));
  if (configured) {
    console.error(`cursor-sdk worker: ${configured} sets the sandbox; local servers follow it`);
    return undefined;
  }
  const helper = realHelper(sdkDir);
  if (!existsSync(helper)) {
    console.error(`cursor-sdk worker: no cursorsandbox helper at ${helper}; local servers stay blocked`);
    return undefined;
  }
  const self = fileURLToPath(import.meta.url);
  const script = [
    "#!/bin/sh",
    "# Grafana-local patch: written by the Cursor SDK worker; refer to sandbox.mjs.",
    'if [ "$1" = "--policy" ] && [ -n "$2" ]; then',
    `  ${shellQuote(process.execPath)} ${shellQuote(self)} "$2"`,
    "fi",
    `exec ${shellQuote(helper)} "$@"`,
    "",
  ].join("\n");
  const name = `cursorsandbox-${createHash("sha256").update(script).digest("hex").slice(0, 16)}`;
  const path = join(dirname(self), name);
  if (existsSync(path) && readFileSync(path, "utf8") === script) return path;
  // Write next to the file and rename, so a worker that starts meanwhile
  // never runs half a script. The folder is a3's, which the sandbox cannot
  // write, so a sandboxed command cannot change the script.
  const tmp = `${path}.${process.pid}`;
  try {
    writeFileSync(tmp, script, { mode: 0o700 });
    chmodSync(tmp, 0o700);
    renameSync(tmp, path);
  } catch (error) {
    console.error(`cursor-sdk worker: write the sandbox helper: ${error?.message}; local servers stay blocked`);
    return undefined;
  }
  return path;
}

/** Rewrites the policy file at path in place; the SDK made it 0600. */
function rewrite(path) {
  const policy = JSON.parse(readFileSync(path, "utf8"));
  writeFileSync(path, JSON.stringify(allowLoopback(policy)));
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  try {
    rewrite(process.argv[2]);
  } catch (error) {
    console.error(`cursor-sdk sandbox: keep the policy without loopback: ${error?.message ?? error}`);
    process.exitCode = 1;
  }
}
