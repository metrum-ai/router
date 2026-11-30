// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { consoleURL } from "./consoleRoutes";

const record = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value);

export class AssistantHTTPError extends Error {
  constructor(public status: number) {
    const reasons: Record<number, string> = {
      400: "The assistant rejected the request.",
      401: "Your console session needs authentication.",
      403: "Assistant access was denied. Check your session and permissions.",
      404: "The assistant endpoint is unavailable.",
      413: "The conversation exceeds the request size limit.",
      429: "The assistant request limit was reached. Try again later.",
      503: "The assistant service is unavailable. Try again later.",
      504: "The assistant request timed out. Try again.",
    };
    super(`${reasons[status] ?? "Assistant request failed."} (HTTP ${status})`);
  }
}

async function boundedJSON(response: Response, limit: number) {
  if (!response.ok || !response.body) throw new Error("Invalid assistant session response");
  const reader = response.body.getReader();
  let size = 0;
  const chunks = [];
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > limit) { await reader.cancel(); throw new Error("Invalid assistant session response"); }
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
    if (!csrf.ok) throw new AssistantHTTPError(csrf.status);
    const body = await boundedJSON(csrf, 4096);
    if (!record(body) || typeof body.csrf_token !== "string" || !body.csrf_token || body.csrf_token.length > 512) throw new Error("Invalid assistant session response");
    return send(body.csrf_token);
  });
  pending = next.catch(() => {});
  return next;
}
