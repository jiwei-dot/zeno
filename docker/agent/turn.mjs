#!/usr/bin/env node
// One chat turn. ANTHROPIC_API_KEY here is the container credential, not the provider key.
// Skills are Claude's own files under the project and user directories. Resume continues one session.
import { query } from "@anthropic-ai/claude-agent-sdk";

const message = (await readStdin()).trim();
if (!message) {
  process.exit(0);
}

const tools = [
  "bash_exec",
  "file_read",
  "file_write",
  "file_list",
  "browser_open",
  "browser_move",
  "browser_click",
  "browser_double_click",
  "browser_right_click",
  "browser_drag",
  "browser_scroll",
  "browser_type",
  "browser_key",
  "browser_screenshot",
].map((name) => `mcp__cloud_computer__${name}`);

const allowed = new Set(tools);
allowed.add("Skill");

const skillNames = (process.env.ZENO_SKILLS || "")
  .split(",")
  .map((name) => name.trim())
  .filter(Boolean);

const options = {
  model: process.env.ZENO_MODEL || "deepseek-flash",
  cwd: "/opt/zeno/project",
  settingSources: ["user", "project"],
  skills: skillNames,
  strictMcpConfig: true,
  permissionMode: "dontAsk",
  permissionPrompts: "none",
  // Emit raw token deltas so the control plane can stream thinking/text live.
  includePartialMessages: true,
  disallowedTools: ["Bash", "Read", "Edit", "Write", "Glob", "Grep", "WebFetch", "WebSearch"],
  allowedTools: [...tools, "Skill"],
  mcpServers: {
    cloud_computer: {
      type: "http",
      url: process.env.ZENO_MCP_URL,
      headers: { Authorization: `Bearer ${process.env.ZENO_CREDENTIAL || ""}` },
      alwaysLoad: true,
    },
  },
  hooks: {
    PreToolUse: [
      {
        onFailure: "block",
        hooks: [
          async (input) => {
            const name = input.tool_name || "";
            if (allowed.has(name)) {
              return {};
            }
            return {
              hookSpecificOutput: {
                hookEventName: "PreToolUse",
                permissionDecision: "deny",
                permissionDecisionReason: "Only the cloud computer tools and Claude skills are allowed",
              },
            };
          },
        ],
      },
    ],
  },
  env: {
    ...process.env,
    ANTHROPIC_BASE_URL: process.env.ZENO_PROXY_URL || process.env.ANTHROPIC_BASE_URL,
    ANTHROPIC_API_KEY: process.env.ZENO_CREDENTIAL || "",
  },
};

if (process.env.ZENO_RESUME) {
  options.resume = process.env.ZENO_RESUME;
} else if (process.env.ZENO_SESSION_ID) {
  options.sessionId = process.env.ZENO_SESSION_ID;
}

for await (const event of query({
  prompt: message,
  options,
})) {
  if (event?.type === "system" && event.subtype === "init") {
    process.stdout.write(JSON.stringify({
      type: "system",
      subtype: "init",
      session_id: event.session_id || "",
      skills: event.skills || [],
    }) + "\n");
    continue;
  }
  if (event?.type === "stream_event") {
    const inner = event.event?.type;
    if (
      inner === "message_start" ||
      inner === "message_delta" ||
      inner === "content_block_start" ||
      inner === "content_block_delta" ||
      inner === "content_block_stop" ||
      inner === "message_stop"
    ) {
      process.stdout.write(JSON.stringify({
        type: "stream_event",
        session_id: event.session_id || "",
        parent_tool_use_id: event.parent_tool_use_id ?? null,
        event: event.event,
      }) + "\n");
    }
    continue;
  }
  if (event?.type === "user" || event?.type === "assistant" || event?.type === "result") {
    process.stdout.write(JSON.stringify(event) + "\n");
  }
}

function readStdin() {
  return new Promise((resolve, reject) => {
    const chunks = [];
    process.stdin.on("data", (chunk) => chunks.push(chunk));
    process.stdin.on("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
    process.stdin.on("error", reject);
  });
}
