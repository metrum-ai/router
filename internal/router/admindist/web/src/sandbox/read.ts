// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { consoleURL } from "@/lib/consoleRoutes";
import registry from "./registry.json";
import { validArgs, type Operation } from "./layout";

const invalid = () => { throw new Error("Sandbox read unavailable"); };
const record = (v: unknown): v is Record<string, unknown> => !!v && typeof v === "object" && !Array.isArray(v);
const number = (v: unknown) => typeof v === "number" && Number.isFinite(v) ? v : invalid();
const label = (v: unknown) => typeof v === "string" && v.length <= 128 ? v : invalid();

// The browser uses the same projection manifest as the Go read handler.
export function registryReadTable(name: string, data: unknown) {
  if (!Object.hasOwn(registry, name) || !record(data)) return invalid();
  const fields = registry[name as keyof typeof registry].fields;
  const columns = fields.map(field =>
    field.startsWith("#") ? field.slice(1) + "Count" : field.split(".").at(-1)!
  );
  if (!Array.isArray(data.rows) || data.rows.length > 100) return invalid();
  return { columns, rows: data.rows.map(row => {
    if (!record(row)) return invalid();
    return columns.map(key => {
      const value = row[key];
      if (value === undefined) return "";
      if (typeof value === "boolean") return String(value);
      return typeof value === "number" ? number(value) : label(value);
    });
  }) };
}

export function isRegistryRead(name: string) {
  return Object.hasOwn(registry, name);
}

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
  if (Object.hasOwn(registry, name)) {
    return registryReadTable(name, data);
  }
  const inventory = {
    listCallers: ["id","owner","project","environment","status","groups"],
    getCallerQuota: ["id","project","environment","quota"],
    listAdminClients: ["id","kind","owner","status","expiry"],
    getAdminClient: ["id","kind","owner","status","expiry","permissions"],
    getAdminClientAccessReview: ["id","kind","owner","status","expiry","permissions"],
  } as const;
  if (Object.hasOwn(inventory, name)) {
    const columns = inventory[name as keyof typeof inventory];
    if (!Array.isArray(data.rows) || data.rows.length > 100) return invalid();
    return { columns, rows: data.rows.map(row => {
      if (!record(row)) return invalid();
      return columns.map(key => {
        if (["version","requests","totalTokens","costUsd"].includes(key)) return number(row[key]);
        const value = row[key];
        return typeof value === "string" && value.length <= 4096 ? value : invalid();
      });
    }) };
  }
  if (name === "getCallerQuotaPivot") {
    if (!Array.isArray(data.rows) || data.rows.length > 100) return invalid();
    const rows = data.rows.map(row => {
      if (!record(row) || typeof row.unlimited !== "boolean") return invalid();
      const bounds: unknown = row.bounds ?? [];
      if (!Array.isArray(bounds) || bounds.length > 4) return invalid();
      const limits = bounds.map(b => record(b) ? [label(b.dimension), number(b.amount), label(b.source), label(b.scope)].join(" ") : invalid());
      const daily = row.unlimited ? "Unlimited (explicit)" : row.dailyRequestLimit === null ? "No daily request limit" : number(row.dailyRequestLimit);
      return [label(row.user), label(row.callerKey), daily, row.remainingRequests === null ? "—" : number(row.remainingRequests), limits.join("; "), label(row.source), label(row.scope)];
    });
    return { columns: ["User","Caller key","Daily requests","Remaining","Other limits","Source","Scope"], rows };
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
