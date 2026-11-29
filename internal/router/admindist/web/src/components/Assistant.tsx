// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useState } from "react";
import { HttpAgent, randomUUID } from "@ag-ui/client";
import { CopilotKitCoreReact, useAgent } from "@copilotkit/react-core/v2/headless";
import { CopilotKitContext, EMPTY_SET } from "@copilotkit/react-core/v2/context";
import { ReportCharts } from "./ReportCharts";
import type { ReportChart } from "@/lib/reports";

async function runRequest(_url: RequestInfo | URL, init?: RequestInit) {
  const options = { credentials: "same-origin", redirect: "error", mode: "same-origin", signal: init?.signal } as const;
  const csrf = await fetch("api/assistant/csrf", { ...options, cache: "no-store" });
  if (!csrf.ok) throw new Error("Assistant authorization failed");
  const { csrf_token } = await csrf.json();
  if (typeof csrf_token !== "string" || !csrf_token) throw new Error("Missing CSRF token");
  const headers = new Headers(init?.headers);
  headers.set("X-CSRF-Token", csrf_token);
  return fetch("api/assistant/agent/default/run", { ...init, ...options, method: "POST", headers });
}

export function isReportChart(value: unknown): value is ReportChart {
  const record = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null;
  const axis = (v: unknown) => record(v) && typeof v.label === "string" && typeof v.type === "string" && (v.unit === undefined || typeof v.unit === "string");
  return record(value) && typeof value.chart_id === "string" && typeof value.title === "string" &&
    axis(value.x_axis) && axis(value.y_axis) && Array.isArray(value.series) && value.series.length <= 64 &&
    value.series.every(s => record(s) && typeof s.name === "string" && typeof s.unit === "string" && typeof s.color_key === "string" &&
      Array.isArray(s.points) && s.points.length <= 4096 && s.points.every(p => record(p) && typeof p.x === "string" && Number.isFinite(p.y)));
}

function Chat() {
  const { agent } = useAgent({ agentId: "default" });
  const [prompt, setPrompt] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [charts, setCharts] = useState<ReportChart[]>([]);
  useEffect(() => {
    const subscription = agent.subscribe({
      onCustomEvent({ event }) {
        if (event.name === "chart_metrics" && isReportChart(event.value)) {
          const chart = event.value;
          setCharts(current => [...current.slice(-7), chart]);
        }
      },
      onRunErrorEvent() { setError("The assistant could not complete this request."); },
    });
    return () => { subscription.unsubscribe(); agent.abortRun(); };
  }, [agent]);
  async function send(event: React.FormEvent) {
    event.preventDefault();
    if (busy || !prompt.trim()) return;
    setError("");
    setBusy(true);
    try {
      // The stateless runtime accepts conversational text and a 64 KiB request.
      // Keep recent complete messages within both its byte and message limits.
      const encoder = new TextEncoder();
      let bytes = encoder.encode(JSON.stringify(prompt)).length + 2048;
      const history = [];
      for (const message of agent.messages.slice(-63).reverse()) {
        if ((message.role !== "assistant" && message.role !== "user") || typeof message.content !== "string") continue;
        const item = { role: message.role, id: message.id, content: message.content };
        bytes += encoder.encode(JSON.stringify(item)).length + 1;
        if (bytes > 62 * 1024) break;
        history.unshift(item);
      }
      agent.setMessages(history);
      agent.addMessage({ id: randomUUID(), role: "user", content: prompt.trim() });
      setPrompt("");
      await agent.runAgent();
    } catch {
      setError("Assistant request failed. Check your access and try again.");
    } finally { setBusy(false); }
  }
  return <section aria-label="Admin assistant" className="space-y-4 rounded-lg border border-white/15 p-4">
    <h2 className="font-display text-xl">Assistant</h2>
    <div role="log" className="max-h-96 space-y-3 overflow-auto">
      {agent.messages.map(m => (m.role === "assistant" || m.role === "user") && typeof m.content === "string" &&
        <p key={m.id} className="whitespace-pre-wrap break-words"><strong>{m.role === "user" ? "You" : "Assistant"}</strong> {m.content}</p>)}
    </div>
    {charts.length > 0 && <ReportCharts charts={charts} />}
    {error && <p role="alert">{error}</p>}
    <form onSubmit={send} className="flex flex-wrap gap-2">
      <input aria-label="Message to assistant" className="min-w-0 flex-1 rounded border border-white/25 bg-black p-2" maxLength={8000} value={prompt} onChange={e => setPrompt(e.target.value)} placeholder="Ask about router activity" />
      <button type="submit" className="rounded border border-white/25 px-4" disabled={busy || !prompt.trim()}>Send</button>
      {busy && <button type="button" onClick={() => agent.abortRun()}>Stop</button>}
    </form>
  </section>;
}

export default function Assistant() {
  const [context] = useState(() => ({
    copilotkit: new CopilotKitCoreReact({ agents__unsafe_dev_only: {
      default: new HttpAgent({ url: "api/assistant/agent/default/run", fetch: runRequest }),
    } }),
    executingToolCallIds: EMPTY_SET,
    showIntelligenceIndicator: false,
  }));
  return <CopilotKitContext.Provider value={context}><Chat /></CopilotKitContext.Provider>;
}
