// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { consoleURL } from "@/lib/consoleRoutes";
import { validArgs, type Operation } from "./layout";

const invalid = () => { throw new Error("Sandbox read unavailable"); };
const record = (v: unknown): v is Record<string, unknown> => !!v && typeof v === "object" && !Array.isArray(v);
const number = (v: unknown) => typeof v === "number" && Number.isFinite(v) ? v : invalid();
const label = (v: unknown) => typeof v === "string" && v.length <= 128 ? v : invalid();

function table(name: Operation, data: unknown) {
  if (!record(data)) return invalid();
  if (name === "getReportSummary") {
    const keys = ["requests","errors","tokens","costUsd"];
    return { columns: ["Metric","Value"], rows: keys.map(k => [k, number(data[k])]) };
  }
  if (name === "getMetricSeries") {
    if (!Array.isArray(data.series) || data.series.length > 16) return invalid();
    const rows = data.series.flatMap(s => {
      if (!record(s) || !Array.isArray(s.points) || s.points.length > 128) return invalid();
      return s.points.map(p => record(p) ? [label(s.name), label(p.x), number(p.y)] : invalid());
    });
    return { columns: ["Series","Bucket","Value"], rows };
  }
  const events = name === "getSecurityEvents";
  const items = events ? data.events : name === "getRequest" ? [data] : data.requests;
  if (items === null) return { columns: [], rows: [] };
  if (!Array.isArray(items) || items.length > 100) return invalid();
  const rows = items.map(v => {
    if (!record(v)) return invalid();
    return events ? [label(v.timeUtc), number(v.status), label(v.outcome)] :
      [label(v.requestId ?? ""), label(v.timeUtc), number(v.status), number(v.latencyMs), number(v.tokens)];
  });
  return { columns: events ? ["Time","Status","Outcome"] : ["Request","Time","Status","Latency (ms)","Tokens"], rows };
}

async function boundedJSON(response: Response, limit: number) {
  if (!response.ok || !response.body) return invalid();
  const reader = response.body.getReader();
  let size = 0;
  const chunks = [];
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > limit) { await reader.cancel(); return invalid(); }
    chunks.push(value);
  }
  const bytes = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) { bytes.set(chunk, offset); offset += chunk.length; }
  return JSON.parse(new TextDecoder().decode(bytes)) as unknown;
}

// CSRF discovery rotates the session cookie. Serialize each token/POST pair.
let pending: Promise<unknown> = Promise.resolve();
export function withAssistantCSRF<T>(send: (token: string) => Promise<T>, signal?: AbortSignal | null) {
  const next = pending.then(async () => {
    signal?.throwIfAborted();
    const csrf = await fetch(consoleURL("api/assistant/csrf"), { credentials: "same-origin", mode: "same-origin", redirect: "error", cache: "no-store", signal });
    if (!csrf.ok) throw new AssistantStatusError(csrf.status);
    const body = await boundedJSON(csrf, 4096);
    if (!record(body) || typeof body.csrf_token !== "string" || !body.csrf_token || body.csrf_token.length > 512) return invalid();
    return send(body.csrf_token);
  });
  pending = next.catch(() => {});
  return next;
}
export class AssistantStatusError extends Error {
  constructor(public status: number) { super("Assistant session request failed"); }
}

export async function sandboxRead(name: Operation, args: unknown, parent: AbortSignal) {
  if (!validArgs(name, args)) return invalid();
  const signal = AbortSignal.any([parent, AbortSignal.timeout(8000)]);
  const response = await withAssistantCSRF(token => fetch(consoleURL("api/assistant/sandbox/read"), {
    method: "POST", credentials: "same-origin", redirect: "error", mode: "same-origin", cache: "no-store", signal,
    headers: { "Content-Type": "application/json", "X-CSRF-Token": token },
    body: JSON.stringify({name, args}),
  }), signal);
  return table(name, await boundedJSON(response, 65536));
}
