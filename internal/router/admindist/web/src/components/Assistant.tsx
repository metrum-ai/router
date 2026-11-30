// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useCallback, useEffect, useRef, useState } from "react";
import { HttpAgent, randomUUID } from "@ag-ui/client";
import { CopilotKitCoreReact, useAgent } from "@copilotkit/react-core/v2/headless";
import { CopilotKitContext, EMPTY_SET } from "@copilotkit/react-core/v2/context";
import { AssistantHTTPError, withAssistantCSRF } from "@/lib/assistantCSRF";
import { ConfirmationCard, readProposal, type WriteProposal } from "./ConfirmationCard";
import { InputCard, formOptions, readInputForm, type InputForm } from "./InputForm";
import { AssistantResult, readResult, type ReadResult } from "./AssistantResult";
import { consoleURL } from "@/lib/consoleRoutes";

const genericFailure = "Assistant request failed. Try again.";
const runErrors = new Map<string, string>([
  ["assistant-run-failed", "The assistant could not complete this run."],
  ["provider-response", "The model provider returned an invalid response."],
  ["provider-model", "The configured model is unavailable."],
  ["provider-context-limit", "The conversation exceeded the model context limit."],
  ["provider-response-limit", "The provider response exceeded the size limit."],
  ["provider-configuration", "The assistant model configuration is unavailable."],
  ["provider-connection", "The assistant could not reach the model provider."],
  ["provider-rejected", "The model provider rejected the request."],
  ["provider-auth", "The model provider denied access. Check its configured credentials."],
  ["provider-rate-limit", "The model provider reached its rate or quota limit."],
  ["provider-unavailable", "The model provider is unavailable. Try again later."],
  ["assistant-limit", "The assistant reached its processing limit."],
  ["assistant-input", "The assistant could not accept this input."],
  ["tool-failed", "The assistant could not complete a read tool."],
  ["tool-call-invalid", "The model requested an invalid or unavailable tool."],
  ["assistant-timeout", "The assistant request timed out. Try again."],
  ["assistant-canceled", "Assistant request canceled."],
  ["assistant-failed", "The assistant could not complete the request."],
  ["provider-timeout", "The assistant provider timed out. Try again."],
  ["abort", "Assistant request stopped."],
]);

async function runRequest(_url: RequestInfo | URL, init?: RequestInit) {
  const options = { credentials: "same-origin", redirect: "error", mode: "same-origin", signal: init?.signal } as const;
  return withAssistantCSRF(async token => {
    const headers = new Headers(init?.headers);
    headers.set("X-CSRF-Token", token);
    const response = await fetch(consoleURL("api/assistant/agent/default/run"), { ...init, ...options, method: "POST", headers });
    if (!response.ok) throw new AssistantHTTPError(response.status);
    return response;
  }, init?.signal);
}

const suggestions = ["Summarize usage over the last 24 hours", "Chart request volume", "Show token usage by provider"];

function Chat() {
  const { agent } = useAgent({ agentId: "default" });
  const [prompt, setPrompt] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [proposals, setProposals] = useState<{ turn: string; proposal: WriteProposal }[]>([]);
  const [restored, setRestored] = useState<WriteProposal[]>([]);
  const [forms,setForms] = useState<InputForm[]>([]);
  const [formTurns,setFormTurns] = useState<Map<string,string>>(new Map());
  const [approvalRevision,setApprovalRevision] = useState(0);
  const [revision,setRevision] = useState(0);
  const refreshForms = useCallback(() => setRevision(n => n + 1), []);
  useEffect(() => {
    const controller = new AbortController();
    async function load() {
      const response = await fetch(consoleURL("api/assistant/forms"), {...formOptions,signal:controller.signal});
      if (controller.signal.aborted) return;
      if ([401,403,404].includes(response.status)) { setForms([]); return; }
      if (!response.ok) throw Error();
      const data = await response.json();
      if (!controller.signal.aborted) setForms(Array.isArray(data.forms) ?
        data.forms.slice(0,128).map(readInputForm).filter((f: InputForm | undefined): f is InputForm => !!f) : []);
    }
    void load().catch(() => { if (!controller.signal.aborted) { setForms([]); setError("Could not load your requested input."); } });
    return () => controller.abort();
  }, [revision]);
  function inputCard(form: InputForm) {
    return <InputCard key={form.form_id} form={form} refresh={refreshForms} onProposal={proposal =>
      setRestored(previous => [...previous.filter(p => p.id !== proposal.id),proposal])} />;
  }
  useEffect(() => {
    const controller = new AbortController();
    async function restore() {
      const response = await fetch(consoleURL("api/assistant/approvals"), { credentials: "same-origin", mode: "same-origin", redirect: "error", cache: "no-store", signal: controller.signal });
      if (response.status === 404) return;
      if (!response.ok) throw new AssistantHTTPError(response.status);
      const data = await response.json();
      if (Array.isArray(data.proposals) && !controller.signal.aborted) {
        setRestored(data.proposals.map(readProposal).filter((p: WriteProposal | undefined): p is WriteProposal => !!p));
      }
    }
    void restore().catch(() => { if (!controller.signal.aborted) setError("Could not load your saved proposals."); });
    return () => controller.abort();
  }, [approvalRevision]);
  const [results, setResults] = useState<{ turn: string; result: ReadResult }[]>([]);
  const transcript = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  useEffect(() => {
    if (follow.current && transcript.current) transcript.current.scrollTop = transcript.current.scrollHeight;
  }, [agent.messages, results, proposals, forms, busy]);
  useEffect(() => {
    let requestedInput = false;
    const subscription = agent.subscribe({
      onCustomEvent({ event, input }) {
        const turn = [...input.messages].reverse().find(m => m.role === "user")?.id;
        if (turn && event.name === "request_input") {
          const id = event.value?.form_id;
          if (typeof id === "string" && id.length > 0 && id.length <= 256) {
            requestedInput = true;
            setFormTurns(previous => new Map([...previous, [id,turn] as const].slice(-128)));
            refreshForms();
          }
          return;
        }
        if (turn && event.name === "proposal") {
          const proposal = readProposal(event.value);
          if (proposal) setProposals(current => current.some(item => item.proposal.id === proposal.id)
            ? current : [...current.slice(-15), { turn, proposal }]);
          return;
        }
        const result = readResult(event.name, event.value);
        if (turn && result) setResults(current => [...current.slice(-15), { turn, result }]);
      },
      onRunFinalized() {
        if (requestedInput) {
          requestedInput = false;
          refreshForms();
          setApprovalRevision(n => n + 1);
        }
      },
      onRunErrorEvent({ event }) {
        const reason = runErrors.get(event.code ?? "");
        setError(reason ? `${reason} (${event.code})` : genericFailure);
      },
    });
    return () => { subscription.unsubscribe(); agent.abortRun(); };
  }, [agent, refreshForms]);
  async function send(text: string) {
    if (busy || !text.trim()) return;
    follow.current = true;
    setError("");
    setBusy(true);
    try {
      // The stateless runtime accepts conversational text and a 64 KiB request.
      // Keep recent complete messages within both its byte and message limits.
      const encoder = new TextEncoder();
      let bytes = encoder.encode(JSON.stringify(text)).length + 2048;
      const history = [];
      for (const message of agent.messages.slice(-63).reverse()) {
        if ((message.role !== "assistant" && message.role !== "user") || typeof message.content !== "string") continue;
        const item = { role: message.role, id: message.id, content: message.content };
        bytes += encoder.encode(JSON.stringify(item)).length + 1;
        if (bytes > 62 * 1024) break;
        history.unshift(item);
      }
      agent.setMessages(history);
      agent.addMessage({ id: randomUUID(), role: "user", content: text.trim() });
      setPrompt("");
      await agent.runAgent();
    } catch (cause) {
      setError(current => current || (cause instanceof AssistantHTTPError ? cause.message : genericFailure));
    } finally { setBusy(false); }
  }
  const turns: { id: string; question: string; answers: string[] }[] = [];
  for (const message of agent.messages) {
    if (typeof message.content !== "string") continue;
    if (message.role === "user") turns.push({ id: message.id, question: message.content, answers: [] });
    if (message.role === "assistant") turns.at(-1)?.answers.push(message.content);
  }
  return <main aria-label="Admin assistant" className="mx-auto flex min-h-0 w-full max-w-5xl flex-1 flex-col px-4 sm:px-8">
    <div role="log" ref={transcript} onScroll={e => { const el = e.currentTarget; follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 64; }}
      className="min-h-0 flex-1 overflow-y-auto py-6">
      {restored.filter(p => !proposals.some(live => live.proposal.id === p.id)).map(p => <ConfirmationCard key={p.id} proposal={p} />)}
      {forms.filter(f => !turns.some(t => t.id === formTurns.get(f.form_id))).map(inputCard)}
      {turns.length === 0 && !forms.length && restored.length === 0 && <div className="flex h-full flex-col justify-center">
        <h1 className="font-display text-3xl text-white sm:text-5xl">What would you like to know?</h1>
        <div className="mt-6 flex flex-wrap gap-2">{suggestions.map(s => <button key={s} type="button" onClick={() => void send(s)} className="rounded-full border border-white/25 px-4 py-2 text-sm hover:bg-white/10">{s}</button>)}</div>
      </div>}
      {turns.map(turn => <article key={turn.id} aria-label="Conversation turn" className="mb-8 space-y-3">
        <p className="ml-auto w-fit max-w-[90%] whitespace-pre-wrap wrap-anywhere rounded-2xl bg-white/10 px-4 py-3"><span className="sr-only">You: </span>{turn.question}</p>
        {turn.answers.map((answer, i) => <p key={i} className="whitespace-pre-wrap wrap-anywhere"><span className="sr-only">Assistant: </span>{answer}</p>)}
        {forms.filter(f => formTurns.get(f.form_id) === turn.id).map(inputCard)}
        {proposals.filter(item => item.turn === turn.id).map(({ proposal }) => <ConfirmationCard key={proposal.id} proposal={proposal} />)}
        {results.filter(item => item.turn === turn.id).map((item, i) => <AssistantResult key={i} result={item.result} />)}
      </article>)}
      {busy && <p role="status" className="text-sm text-white/65">Working…</p>}
    </div>
    {error && <p role="alert" className="pb-2 text-sm">{error}</p>}
    <form onSubmit={e => { e.preventDefault(); void send(prompt); }} className="mb-3 flex items-end gap-2 rounded-2xl border border-white/25 bg-black p-3">
      <textarea aria-label="Message to assistant" rows={2} className="min-w-0 flex-1 resize-none bg-transparent p-1" maxLength={8000} value={prompt} onChange={e => setPrompt(e.target.value)}
        onKeyDown={e => { if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); void send(prompt); } }} placeholder="Ask about router activity" />
      {busy ? <button type="button" className="rounded-xl border px-4 py-2" onClick={() => agent.abortRun()}>Stop</button> :
        <button type="submit" className="rounded-xl bg-white px-4 py-2 text-black disabled:opacity-50" disabled={!prompt.trim()}>Send</button>}
    </form>
  </main>;
}

export default function Assistant() {
  const [context] = useState(() => ({
    copilotkit: new CopilotKitCoreReact({ agents__unsafe_dev_only: {
      default: new HttpAgent({ url: consoleURL("api/assistant/agent/default/run"), fetch: runRequest }),
    } }),
    executingToolCallIds: EMPTY_SET,
    showIntelligenceIndicator: false,
  }));
  return <CopilotKitContext.Provider value={context}><Chat /></CopilotKitContext.Provider>;
}
