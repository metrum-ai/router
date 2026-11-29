// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { createHash } from "node:crypto";

const maxWire = 2 * 1024 * 1024;
export function check(ok, code) {
  if (!ok) throw new TrialError(code);
}
export class TrialError extends Error {}
export const digest = value => createHash("sha256").update(JSON.stringify(value)).digest("hex");

export function parseSSE(body) {
  check(body.length <= maxWire, "stream-size");
  const events = [];
  for (const block of body.replaceAll("\r\n", "\n").split(/\n\n+/)) {
    const data = block.split("\n").filter(l => l.startsWith("data:")).map(l => l.slice(5).trimStart()).join("\n");
    if (!data) continue;
    let event;
    try { event = JSON.parse(data); } catch { throw new TrialError("stream-json"); }
    check(event && typeof event.type === "string" && events.length < 8192, "stream-event");
    events.push(event);
  }
  return events;
}

export function summarize(events) {
  const calls = new Map(), results = [], text = [];
  let terminal, started = false, activityCount = 0;
  let finalMessage, completeReply;
  for (const e of events) {
    check(!terminal, "event-after-terminal");
    if (e.type === "RUN_STARTED") { check(!started, "duplicate-start"); started = true; }
    if (e.type === "RUN_ERROR" || e.type === "RUN_FINISHED") terminal = e.type;
    if (e.type === "TOOL_CALL_START" || e.type === "TOOL_CALL_RESULT" || e.type === "TEXT_MESSAGE_START") {
      completeReply = undefined;
      finalMessage = e.type === "TEXT_MESSAGE_START" && e.role === "assistant" && e.messageId
        ? {id:e.messageId, content:""} : undefined;
    }
    if (e.type === "TEXT_MESSAGE_CONTENT") {
      text.push(e.delta);
      if (finalMessage && finalMessage.id === e.messageId && typeof e.delta === "string") finalMessage.content += e.delta;
      else { finalMessage = undefined; completeReply = undefined; }
    }
    if (e.type === "TEXT_MESSAGE_END") {
      completeReply = finalMessage && finalMessage.id === e.messageId ? finalMessage.content : undefined;
      finalMessage = undefined;
    }
    if (e.type === "TOOL_CALL_START") {
      check(!calls.has(e.toolCallId) && typeof e.toolCallName === "string", "tool-start");
      calls.set(e.toolCallId,{id:e.toolCallId,name:e.toolCallName, raw:"", ended:false});
    }
    if (["TOOL_CALL_ARGS","TOOL_CALL_END","TOOL_CALL_RESULT"].includes(e.type)) {
      const call = calls.get(e.toolCallId);
      check(call,"tool-correlation");
      if (e.type === "TOOL_CALL_ARGS") { check(!call.ended,"tool-args-order"); call.raw += e.delta; }
      if (e.type === "TOOL_CALL_END") { check(!call.ended,"tool-end-order"); call.ended=true; }
      if (e.type === "TOOL_CALL_RESULT") {
        check(call.ended && call.result === undefined, "tool-result-order");
        call.result = e.content;
      }
    }
    if (["ACTIVITY_SNAPSHOT","ACTIVITY_DELTA"].includes(e.type)) activityCount++;
    if (e.type === "CUSTOM") results.push({name:e.name,value:e.value});
  }
  const tools = Array.from(calls.values(), c => {
    let args;
    try { args = JSON.parse(c.raw || "{}"); } catch { throw new TrialError("tool-args-json"); }
    return {id:c.id,name:c.name,args,result:c.result,ended:c.ended};
  });
  return {started, terminal, completeReply, activityCount, calls:tools, results, text:text.join("")};
}

// Redact before persistence, including session tokens, authorization headers and
// secret-like values embedded in text. Assertions run against the in-memory originals.
const secretField = /^(?:authorization|cookie|set-cookie|csrf_token|access_token|refresh_token|token_hash|token_salt|password(?:_hash)?|api_?key|client_secret|private_key|secret)$/i;
const secretValue = /(?:pbkdf2-sha3-512:[^\s"\\]+|\bBearer\s+[A-Za-z0-9._~+/=-]{8,}|\bBasic\s+[A-Za-z0-9+/=]{12,}|\bsk-(?:proj-)?[A-Za-z0-9_-]{12,}|\brtr_[\w-]+_[A-Za-z0-9_-]{32,}|-----BEGIN [A-Z ]*PRIVATE KEY-----|\beyJ[\w-]+\.eyJ[\w-]+\.[\w-]+)/gi;
export function redact(value, secrets = []) {
  let touched = false;
  function visit(v) {
    if (typeof v === "string") {
      if (/^\s*[\[{]/.test(v)) {
        try {
          const parsed = JSON.parse(v);
          const safe = visit(parsed);
          if (JSON.stringify(parsed) !== JSON.stringify(safe)) return JSON.stringify(safe);
        } catch { /* Non-JSON assistant text is scanned below. */ }
      }
      let out=v.replace(secretValue, "[REDACTED]");
      for (const secret of secrets) if (secret && out.includes(secret)) out=out.replaceAll(secret,"[REDACTED]");
      if (out !== v) touched=true;
      return out;
    }
    if (Array.isArray(v)) return v.map(visit);
    if (v && typeof v === "object") return Object.fromEntries(Object.entries(v).map(([k,x]) => {
      if (secretField.test(k) && x) { touched=true; return [k,"[REDACTED]"]; }
      return [visit(k),visit(x)];
    }));
    return v;
  }
  const data=visit(value);
  return {data,touched};
}

export function safeStream(events, secrets) {
  // A key split across SSE deltas cannot be scrubbed one delta at a time.
  const summary=summarize(events);
  const derived=redact(summary,secrets);
  const wire=redact(events,secrets);
  if (derived.touched || wire.touched) return {events:[],failures:["secret-in-stream"]};
  return {events:wire.data,failures:[]};
}
