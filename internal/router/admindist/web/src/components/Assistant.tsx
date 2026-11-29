// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { HttpAgent, randomUUID } from "@ag-ui/client";
import { CopilotKitCoreReact, useAgent, useCopilotKit } from "@copilotkit/react-core/v2/headless";
import { CopilotKitContext, EMPTY_SET } from "@copilotkit/react-core/v2/context";
import { ConfirmationCard, readProposal, type WriteProposal } from "./ConfirmationCard";
import { InputCard, formOptions, readInputForm, type InputForm } from "./InputForm";
import { AssistantMarkdown } from "./AssistantMarkdown";
import { AssistantResult, readResult, type ReadResult } from "./AssistantResult";
import { consoleURL } from "@/lib/consoleRoutes";

import type { ActivityMessage, RunAgentInput } from "@ag-ui/core";
import { z } from "zod";
import { visualEvents, visualType } from "@/sandbox/activity";
import { withAssistantCSRF, AssistantStatusError } from "@/sandbox/read";

const Visual = lazy(() => import("@/sandbox/Visual"));
const genericFailure = "Assistant request failed. Try again.";
const runErrors = new Map<string, string>([
  ["checkpoint-incompatible","This conversation is read-only. Choose New conversation to continue."],
  ["checkpoint-failed","The conversation could not be saved."],
  ["router-restarting", "The router restarted while answering. Ask again."],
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
  ["rate-limit", "Too many assistant requests this minute. Try again next minute."],
  ["daily-budget", "The daily assistant token budget is exhausted. Try again after midnight UTC."],
  ["message-size", "The assistant conversation exceeded its size limit."],
  ["assistant-input", "The assistant could not accept this input."],
  ["tool-failed", "The assistant could not complete a read tool."],
  ["tool-call-invalid", "The model requested an invalid or unavailable tool."],
  ["assistant-timeout", "The assistant request timed out. Try again."],
  ["assistant-canceled", "Assistant request canceled."],
  ["assistant-failed", "The assistant could not complete the request."],
  ["provider-timeout", "The assistant provider timed out. Try again."],
  ["abort", "Assistant request stopped."],
]);

class AssistantHTTPError extends Error {
  constructor(status: number, code?: string | null) {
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
    super(code && runErrors.has(code) ? `${runErrors.get(code)} (${code})` : `${reasons[status] ?? "Assistant request failed."} (HTTP ${status})`);
  }
}

async function runRequest(url: RequestInfo | URL, init?: RequestInit) {
  const options = { credentials: "same-origin", redirect: "error", mode: "same-origin", signal: init?.signal } as const;
  const response = await withAssistantCSRF(token => {
    const headers = new Headers(init?.headers);
    headers.set("X-CSRF-Token", token);
    return fetch(url, { ...init, ...options, method: "POST", headers });
  }, init?.signal).catch(error => {
    if (error instanceof AssistantStatusError) throw new AssistantHTTPError(error.status);
    throw error;
  });
  if (!response.ok) throw new AssistantHTTPError(response.status, response.headers.get("X-Assistant-Error-Class"));
  return response;
}

const suggestions = ["Summarize usage over the last 24 hours", "Chart request volume", "Show token usage by provider"];

class ConversationAgent extends HttpAgent {
  protected connect(input: RunAgentInput) {
    return new HttpAgent({ url: consoleURL("api/assistant/agent/default/connect"), fetch: runRequest }).run(input);
  }
}

function Chat({ threadId, readOnly, cleared }: { threadId: string; readOnly: boolean; cleared: () => void }) {
  const { agent } = useAgent({ agentId: "default" });
  const [prompt, setPrompt] = useState("");
  const [error, setError] = useState("");
  const [incomplete, setIncomplete] = useState<Record<string, string>>({});
  const active = useRef({ id: "", text: "" });
  function markIncomplete() {
    const { id, text } = active.current;
    if (id) setIncomplete(previous => ({ ...previous, [id]: text }));
  }
  const [busy, setBusy] = useState(true);
  const [proposalTurns,setProposalTurns] = useState<Map<string,string>>(new Map());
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
      const records = await Promise.all([...formTurns.keys()].map(async id => {
        const response = await fetch(consoleURL("api/assistant/forms?form_id="+encodeURIComponent(id)), {...formOptions,signal:controller.signal});
        if ([401,403,404].includes(response.status)) return [];
        if (!response.ok) throw Error();
        const data = await response.json();
        return (Array.isArray(data.forms) ? data.forms : []).map(readInputForm).filter((f:InputForm|undefined): f is InputForm => f?.form_id === id);
      }));
      if (!controller.signal.aborted) setForms(records.flat());
    }
    void load().catch(() => { if (!controller.signal.aborted) { setForms([]); setError("Could not load your requested input."); } });
    return () => controller.abort();
  }, [revision,formTurns]);
  function inputCard(form: InputForm) {
    return <InputCard key={form.form_id} form={form} refresh={refreshForms} onProposal={proposal =>
      setProposals(previous => [...previous.filter(p => p.proposal.id !== proposal.id),{turn:formTurns.get(form.form_id)!,proposal}])} />;
  }
  useEffect(() => {
    const controller = new AbortController();
    async function restore() {
      const ids = new Set(proposalTurns.keys());
      for (const form of forms) if (form.proposal_id) ids.add(form.proposal_id);
      const records = await Promise.all([...ids].map(async id => {
        const response = await fetch(consoleURL("api/assistant/approvals?proposal_id="+encodeURIComponent(id)), {...formOptions,signal:controller.signal});
        if ([401,403,404].includes(response.status)) return [];
        if (!response.ok) throw new AssistantHTTPError(response.status);
        const data = await response.json();
        return (Array.isArray(data.proposals) ? data.proposals : []).map(readProposal).filter((p:WriteProposal|undefined): p is WriteProposal => p?.id === id);
      }));
      if (!controller.signal.aborted) setRestored(records.flat());
    }
    void restore().catch(() => { if (!controller.signal.aborted) setError("Could not load your saved proposals."); });
    return () => controller.abort();
  }, [approvalRevision,proposalTurns,forms]);
  const [results, setResults] = useState<{ turn: string; result: ReadResult }[]>([]);
  const { copilotkit } = useCopilotKit();
  const Renderer = copilotkit.renderActivityMessages.find(r => r.activityType === visualType)?.render;
  const [visuals, setVisuals] = useState<{ turn: string; message: ActivityMessage }[]>([]);
  const transcript = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  useEffect(() => {
    if (follow.current && transcript.current) transcript.current.scrollTop = transcript.current.scrollHeight;
  }, [agent.messages, results, visuals, proposals, busy]);
  useEffect(() => {
    let requestedInput = false;
    const subscription = agent.subscribe({
      onMessagesChanged({ messages }) {
        let turn = "";
        const live: typeof visuals = [];
        for (const message of messages) {
          if (message.role === "user") turn = message.id;
          if (turn && message.role === "activity" && message.activityType === visualType) live.push({ turn, message });
        }
        if (live.length) setVisuals(previous => [...previous.filter(old => !live.some(item => item.message.id === old.message.id)), ...live].slice(-8));
      },
      onCustomEvent({ event, input }) {
        if (event.name === "conversation_results" && Array.isArray(event.value)) {
          const formRefs = new Map<string,string>();
          const proposalRefs = new Map<string,string>();
          for (const item of event.value) {
            if (typeof item.turn !== "string") continue;
            if (item.name==="request_input" && typeof item.value?.form_id==="string") formRefs.set(item.value.form_id,item.turn);
            if (item.name==="proposal" && typeof item.value?.proposal_id==="string") proposalRefs.set(item.value.proposal_id,item.turn);
          }
          setFormTurns(formRefs);
          setProposalTurns(proposalRefs);

          setResults(event.value.flatMap(item => {
            const result = readResult(item.name, item.value);
            return result && typeof item.turn === "string" ? [{ turn: item.turn, result }] : [];
          }));
          return;
        }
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
        setVisuals(current => current.map(v => v.message.content.generating === true ?
          { ...v, message: { ...v.message, content: { generating: false } } } : v));
      },
      onTextMessageContentEvent({ event }) { active.current.text += event.delta; },
      onRunErrorEvent({ event }) {
        if (event.code === "router-restarting") { markIncomplete(); setError(runErrors.get(event.code)!); return; }
        const truncated = "Answer truncated before a complete sentence.";
        const reason = event.code === "tokens" && event.message === truncated ? truncated : runErrors.get(event.code ?? "");
        setError(reason ? `${reason} (${event.code})` : genericFailure);
      },
    });
    let mounted = true;
    agent.connectAgent().catch(() => { if (mounted) setError("Conversation could not be restored."); })
      .finally(() => { if (mounted) setBusy(false); });
    return () => { mounted = false; subscription.unsubscribe(); agent.abortRun(); };
  }, [agent]);
  async function send(text: string) {
    if (busy || readOnly || !text.trim()) return;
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
      active.current = { id: randomUUID(), text: "" };
      agent.addMessage({ id: active.current.id, role: "user", content: text.trim() });
      setPrompt("");
      await agent.runAgent();
    } catch (cause) {
      if (active.current.text) markIncomplete();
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
    <button type="button" className="self-end px-4 py-2" onClick={async () => {
      if (!window.confirm("Permanently delete this conversation?")) return;
      try {
        const result = await withAssistantCSRF(token => fetch(consoleURL("api/assistant/thread"), {
          method: "DELETE", credentials: "same-origin", headers: { "X-CSRF-Token": token },
        }));
        if (!result.ok) throw new AssistantHTTPError(result.status);
        cleared();
      } catch { setError("Conversation could not be deleted."); }
    }}>New conversation</button>
    <div role="log" ref={transcript} onScroll={e => { const el = e.currentTarget; follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 64; }}
      className="min-h-0 flex-1 overflow-y-auto py-6">
      {turns.length === 0 && !forms.length && restored.length === 0 && <div className="flex h-full flex-col justify-center">
        <h1 className="font-display text-3xl text-white sm:text-5xl">What would you like to know?</h1>
        <div className="mt-6 flex flex-wrap gap-2">{suggestions.map(s => <button key={s} type="button" onClick={() => void send(s)} className="rounded-full border border-white/25 px-4 py-2 text-sm hover:bg-white/10">{s}</button>)}</div>
      </div>}
      {turns.map(turn => <article key={turn.id} aria-label="Conversation turn" className="mb-8 space-y-3">
        <p className="ml-auto w-fit max-w-[90%] whitespace-pre-wrap wrap-anywhere rounded-2xl bg-white/10 px-4 py-3"><span className="sr-only">You: </span>{turn.question}</p>
        {turn.answers.map((answer, i) => <AssistantMarkdown key={i} text={answer} />)}
        {Object.hasOwn(incomplete, turn.id) && <>
          {!turn.answers.length && incomplete[turn.id] && <AssistantMarkdown text={incomplete[turn.id]} />}
          <p className="text-sm">Incomplete answer</p>
          <button type="button" disabled={busy} onClick={() => void send(turn.question)}>Retry</button>
        </>}
        {Renderer && visuals.filter(v => v.turn === turn.id).map(v => <Suspense key={v.message.id} fallback={<p>Loading visual…</p>}>
          <Renderer activityType={visualType} content={v.message.content} message={v.message} agent={agent} />
        </Suspense>)}
        {forms.filter(f => formTurns.get(f.form_id) === turn.id).map(inputCard)}
        {Array.from(new Map([
          ...proposals.filter(p=>p.turn===turn.id).map(({proposal})=>[proposal.id,proposal] as const),
          ...restored.filter(p=>proposalTurns.get(p.id)===turn.id || forms.some(f=>f.proposal_id===p.id && formTurns.get(f.form_id)===turn.id)).map(p=>[p.id,p] as const),
        ]).values(),p=><ConfirmationCard key={p.id} proposal={p} />)}
        {results.filter(item => item.turn === turn.id).map((item, i) => <AssistantResult key={i} result={item.result} />)}
      </article>)}
      {busy && <p role="status" className="text-sm text-white/65">Working…</p>}
    </div>
    {readOnly && <p role="status">This conversation is read-only. Choose New conversation to continue.</p>}
    {error && <p role="alert" className="pb-2 text-sm">{error}</p>}
    <form onSubmit={e => { e.preventDefault(); void send(prompt); }} className="mb-3 flex items-end gap-2 rounded-2xl border border-white/25 bg-black p-3">
      <textarea aria-label="Message to assistant" rows={2} className="min-w-0 flex-1 resize-none bg-transparent p-1" maxLength={8000} value={prompt} onChange={e => setPrompt(e.target.value)}
        onKeyDown={e => { if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); void send(prompt); } }} placeholder="Ask about router activity" />
      {busy ? <button type="button" className="rounded-xl border px-4 py-2" onClick={async () => {
        try {
          const result = await withAssistantCSRF(token => fetch(consoleURL("api/assistant/agent/default/stop/" + encodeURIComponent(threadId)), { method: "POST", headers: { "X-CSRF-Token": token } }));
          if (!result.ok) throw new AssistantHTTPError(result.status);
          agent.abortRun();
        } catch { setError("Run could not be stopped."); }
      }}>Stop</button> :
        <button type="submit" className="rounded-xl bg-white px-4 py-2 text-black disabled:opacity-50" disabled={readOnly || !prompt.trim()}>Send</button>}
    </form>
  </main>;
}

function Thread({ threadId, readOnly, cleared }: { threadId: string; readOnly:boolean; cleared: () => void }) {
  const [context] = useState(() => ({
    copilotkit: new CopilotKitCoreReact({ renderActivityMessages: [{ activityType: visualType, content: z.record(z.unknown()), render: Visual }], agents__unsafe_dev_only: {
      default: new ConversationAgent({ threadId, url: consoleURL("api/assistant/agent/default/run"), fetch: runRequest }).use(visualEvents),
    } }),
    executingToolCallIds: EMPTY_SET,
    showIntelligenceIndicator: false,
  }));
  return <CopilotKitContext.Provider value={context}><Chat threadId={threadId} readOnly={readOnly} cleared={cleared} /></CopilotKitContext.Provider>;
}

export default function Assistant() {
  const [threadId, setThreadId] = useState("");
  const [readOnly,setReadOnly] = useState(false);
  const [error, setError] = useState(false);
  useEffect(() => {
    if (threadId) return;
    const controller = new AbortController();
    fetch(consoleURL("api/assistant/thread"), { credentials: "same-origin", cache: "no-store", signal: controller.signal })
      .then(async response => {
        if (!response.ok) throw new AssistantHTTPError(response.status);
        const data = await response.json();
        if (typeof data.threadId !== "string" || !data.threadId) throw new Error();
        if (!controller.signal.aborted) {setReadOnly(data.readOnly===true);setThreadId(data.threadId);}
      }).catch(() => { if (!controller.signal.aborted) setError(true); });
    return () => controller.abort();
  }, [threadId]);
  if (error) return <p role="alert">Conversation unavailable.</p>;
  if (!threadId) return <p role="status">Loading conversation…</p>;
  return <Thread key={threadId} threadId={threadId} readOnly={readOnly} cleared={() => setThreadId("")} />;
}
