// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { request } from "node:http";
import { isAbsolute } from "node:path";

const maxBytes = 256 * 1024;
const classes = new Set(["invalid-arguments", "forbidden", "not-found", "unavailable", "internal"]);
const object = value => value !== null && typeof value === "object" && !Array.isArray(value);
const unavailable = () => new Error("Router tool service unavailable.");

function socketClient(socketPath, token) {
  if (!socketPath || !isAbsolute(socketPath) || !token || /[\r\n]/.test(token)) throw unavailable();
  return (path, payload, signal) => new Promise((resolve, reject) => {
    const body = payload === undefined ? undefined : Buffer.from(JSON.stringify(payload));
    if (body && body.length > maxBytes) return reject(unavailable());
    const req = request({
      socketPath, path, method: body ? "POST" : "GET", agent: false, signal,
      headers: { authorization: "Bearer " + token, accept: "application/json",
        ...(body && { "content-type": "application/json", "content-length": body.length }) },
    }, res => {
      if (res.statusCode < 200 || res.statusCode >= 300) {
        res.destroy();
        reject(unavailable());
        return;
      }
      const chunks = [];
      let size = 0;
      res.on("error", () => reject(unavailable()));
      res.on("data", chunk => {
        size += chunk.length;
        if (size > maxBytes) { res.destroy(); reject(unavailable()); }
        else chunks.push(chunk);
      });
      res.on("end", () => {
        try { resolve(size ? JSON.parse(Buffer.concat(chunks).toString("utf8")) : undefined); }
        catch { reject(unavailable()); }
      });
    });
    req.on("error", () => reject(unavailable()));
    req.end(body);
  });
}

function toolResult(reply) {
  let value;
  if (object(reply) && Object.hasOwn(reply, "error")) {
    const error = reply.error;
    if (!classes.has(error?.class) || typeof error.message !== "string" ||
        !error.message.trim() || error.message.length > 2048) throw unavailable();
    value = { error: { class: error.class, message: error.message } };
  } else if (object(reply) && Object.hasOwn(reply, "data")) value = { data: reply.data };
  else throw unavailable();
  return { content: [{ type: "text", text: JSON.stringify(value) }], details: {} };
}

export default async function routerExtension(pi) {
  const call = socketClient(process.env.ROUTER_TOOL_SOCKET, process.env.ROUTER_TOOL_TOKEN);
  const definitions = await call("/tools", undefined, AbortSignal.timeout(10000));
  if (!Array.isArray(definitions) || definitions.length > 128) throw unavailable();
  const names = new Set();
  for (const descriptor of definitions) {
    const fn = descriptor?.function;
    if (descriptor?.type !== "function" || typeof fn?.name !== "string" ||
        !/^[A-Za-z_][A-Za-z0-9_-]{0,63}$/.test(fn.name) || names.has(fn.name) ||
        typeof fn.description !== "string" || !object(fn.parameters) || fn.parameters.type !== "object") throw unavailable();
    names.add(fn.name);
  }
  const toolRounds = Number(process.env.ROUTER_TOOL_ROUNDS);
  const toolCalls = Number(process.env.ROUTER_TOOL_CALLS);
  let remaining = Number(process.env.ROUTER_OUTPUT_TOKENS);
  const reserve = Math.min(4096, Math.ceil(remaining / 4));
  pi.on("before_provider_request", ({payload}, ctx) => {
    // Only the stateless Responses adapter has this reviewed payload contract.
    if (ctx.model?.api !== "openai-responses" || !object(payload) ||
        payload.store !== false || !Array.isArray(payload.input) ||
        payload.previous_response_id != null || payload.conversation != null ||
        (payload.tools !== undefined && !Array.isArray(payload.tools)) ||
        !Number.isSafeInteger(remaining) || remaining <= 0) return;
    const operatorCap = payload.max_output_tokens;
    if (operatorCap !== undefined && (!Number.isSafeInteger(operatorCap) || operatorCap <= 0)) return;
    const cap = remaining - (payload.tools?.length ? reserve : 0);
    if (cap > 0) return {...payload, max_output_tokens: Math.min(operatorCap ?? cap, cap)};
  });
  let calls = 0;
  let rounds = 0;
  pi.on("turn_end", ({message}) => {
    if (message?.api === "openai-responses" && Number.isSafeInteger(message.usage?.output) && message.usage.output >= 0) {
      remaining -= message.usage.output;
    }
    rounds++;
    if (rounds >= toolRounds || calls >= toolCalls || (message?.api === "openai-responses" && remaining <= reserve)) pi.setActiveTools([]);
  });
  let ready = false;
  for (const { function: fn } of definitions) {
    pi.registerTool({
      name: fn.name, label: fn.name, description: fn.description, parameters: fn.parameters,
      async execute(_id, args, signal) {
        if (!ready) throw unavailable();
        calls++;
        return toolResult(await call("/call", { name: fn.name, arguments: args }, signal));
      },
    });
  }
  pi.on("session_start", async (_event, ctx) => {
    ready = false;
    const tools = pi.getActiveTools();
    await call("/ready", { tools }, AbortSignal.timeout(10000));
    ready = tools.length === names.size && new Set(tools).size === names.size &&
      tools.every(name => names.has(name));
    if (!ready) throw unavailable();
    if (ctx?.model?.api === "openai-responses" && remaining <= reserve) pi.setActiveTools([]);
  });
}
