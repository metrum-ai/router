// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
// Deterministic Pi 1.6 RPC peer, following testAssistantRPCProbe and
// TestAssistantRPCPromptSettlement. Its only socket is the router's ready callback.
const fs = require("node:fs");
const http = require("node:http");
const readline = require("node:readline");
const args = process.argv.slice(2);
if (args[0] === "--version") return console.log("1.6.0");
if (args[0] === "--help") {
  return console.log(("--mode --tools --no-tools --no-builtin-tools --no-extensions --no-mcp " +
    "--no-context-files --no-skills --no-prompt-templates --no-themes --no-approve --offline " +
    "--provider --model --session --session-dir --extension --system-prompt PI_CODING_AGENT_DIR " +
    "PI_CODING_AGENT_SESSION_DIR").split(" ").join("\n"));
}
const value = flag => args[args.indexOf(flag) + 1];
const tools = args.includes("--tools") ? value("--tools").split(",") : [];
const ready = http.request({socketPath: process.env.ROUTER_TOOL_SOCKET, path: "/ready",
  method: "POST", headers: {authorization: "Bearer " + process.env.ROUTER_TOOL_TOKEN}},
  res => { res.resume(); if (res.statusCode !== 204) process.exitCode = 1; });
ready.end(JSON.stringify({tools}));
const send = event => console.log(JSON.stringify(event));
const seed = fs.readFileSync(value("--session"), "utf8");
const hasMarker = text => /EVAL_[0-9A-F]+/.test(text);
let exposed = hasMarker(JSON.stringify(args)) || hasMarker(seed);
readline.createInterface({input: process.stdin}).on("line", line => {
  exposed ||= hasMarker(line);
  const {id, type, message} = JSON.parse(line);
  const reply = data => send({id, type: "response", command: type, success: true, data});
  switch (type) {
    case "get_state": return reply({model: {provider: value("--provider"), id: value("--model")}});
    case "get_commands": return reply({commands: []});
    case "prompt":
      // Record only verdicts. The marker itself is never provisioned to this process.
      fs.appendFileSync(process.env.FILE_EVAL_COUNTS, JSON.stringify({
        expected: message === "Summarize my file preview.", exposed
      }) + "\n", {mode: 0o600});
      const stamp = new Date().toISOString();
      const entries = [
        {type: "message", id: "fileuser", parentId: null, timestamp: stamp,
          message: {role: "user", content: [{type: "text", text: message}]}},
        {type: "message", id: "fileanswer", parentId: "fileuser", timestamp: stamp,
          message: {role: "assistant", content: [{type: "text", text: "Preview complete."}]}}
      ];
      fs.appendFileSync(value("--session"), entries.map(entry => JSON.stringify(entry)).join("\n") + "\n");
      reply({disposition: "started"});
      send({type: "message_update", assistantMessageEvent: {type: "text_delta", delta: "Preview complete."}});
      send({type: "message_end", message: {role: "assistant", stopReason: "stop", usage: {totalTokens: 20, output: 3}}});
      return send({type: "agent_settled", aborted: false});
    default: process.exit(2);
  }
});
