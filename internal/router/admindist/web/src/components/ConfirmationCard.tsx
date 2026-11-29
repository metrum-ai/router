// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useId, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { consoleURL } from "@/lib/consoleRoutes";
import { AssistantStatusError, withAssistantCSRF } from "@/sandbox/read";

export type WriteProposal = {
  valid?: boolean;
  state?: "outcome_unknown" | "pending" | "applying" | "confirmed" | "expired" | "stale" | "canceled";
  id: string;
  operation: string;
  method: string;
  path: string;
  body: string;
  etag?: string;
  backupID?: string;
  destructive: boolean;
  phrase: string;
};

export function readProposal(input: unknown): WriteProposal | undefined {
  if (!input || typeof input !== "object" || Array.isArray(input)) return;
  const p = input as Record<string, unknown>;
  if (typeof p.proposal_id !== "string" || !p.proposal_id || p.proposal_id.length > 512 ||
      typeof p.operation_id !== "string" || !/^[A-Za-z][A-Za-z0-9]{0,127}$/.test(p.operation_id) ||
      typeof p.method !== "string" || !["POST", "PUT", "PATCH", "DELETE"].includes(p.method) ||
      typeof p.path !== "string" || !p.path.startsWith("/admin/v1/") || p.path.length > 2048 || /[\u0000-\u001f]/.test(p.path) ||
      typeof p.destructive !== "boolean") return;
  const backup = p.operation_id === "startControlPlaneBackup";
  if (backup ? p.etag !== undefined : typeof p.etag !== "string" || !p.etag.trim() || p.etag.length > 512) return;
  const receipt = backup ? backupReceiptID(p.backup) : undefined;
  const phrase = p.confirmation_text;
  if (typeof phrase !== "string" || phrase.length > 2048 || (p.destructive ? !phrase.trim() || /[\r\n]/.test(phrase) : phrase !== "")) return;
  if (p.body != null && (typeof p.body !== "object" || Array.isArray(p.body))) return;
  const body = p.body == null ? "" : JSON.stringify(p.body, null, 2);
  if (body.length > 65536) return;
  const state = p.state;
  if (state !== undefined && state !== "outcome_unknown" && state !== "pending" && state !== "applying" && state !== "confirmed" && state !== "expired" && state !== "stale" && state !== "canceled") return;
  return { state, valid: typeof p.valid === "boolean" ? p.valid : undefined, id: p.proposal_id, operation: p.operation_id, method: p.method, path: p.path,
    body, etag: typeof p.etag === "string" ? p.etag : undefined, backupID: receipt, destructive: p.destructive, phrase };
}

function backupReceiptID(value: unknown): string | undefined {
  if (!value || typeof value !== "object") return;
  const receipt = value as Record<string, unknown>;
  if (receipt.status === "accepted" && typeof receipt.operation_id === "string" && /^[0-9a-f]{32}$/.test(receipt.operation_id)) return receipt.operation_id;
}

function failure(status: number) {
  switch (status) {
    case 400: return "Confirmation was rejected. Request a new proposal.";
    case 401: return "Your console session expired. Sign in and request a new proposal.";
    case 403: return "You do not have permission to apply this change.";
    case 404: case 410: return "This proposal is unavailable. Request a new proposal.";
    case 409: case 412: return "The proposal is stale. Review the current resource and request a new proposal.";
    case 429: return "The request limit was reached. Try again later.";
    default: return "The outcome could not be verified. Check the current resource before retrying.";
  }
}

export function ConfirmationCard({ proposal }: { proposal: WriteProposal }) {
  const restored = proposal.state;
  const posture = proposal.operation === "saveAdminSecurityPostureReport";
  const postureInDoubt = posture && (restored === "applying" || restored === "outcome_unknown");
  const verifyPosture = "Submission may already have saved the report. Check the latest security posture summary before submitting another.";
  const validation = proposal.operation === "validateConfigGroupTargets" || proposal.operation === "validateProvider";
  const [valid, setValid] = useState(proposal.valid);
  const [phase, setPhase] = useState<"review" | "applying" | "applied" | "canceled" | "rejected">(restored === "confirmed" ? "applied" : restored === "canceled" ? "canceled" : postureInDoubt || restored === "expired" || restored === "outcome_unknown" || restored === "stale" ? "rejected" : "review");
  const phraseId = useId();
  const [backupID, setBackupID] = useState(proposal.backupID);
  const adminKey = proposal.operation === "issueAdminKey" || proposal.operation === "rotateAdminKey";
  const [published, setPublished] = useState(true);
  const [keyID, setKeyID] = useState("");
  const [issued, setIssued] = useState("");
  const [typed, setTyped] = useState("");
  const [error, setError] = useState(postureInDoubt ? verifyPosture : restored === "outcome_unknown" ? "The operation outcome is unverified. Check the current resource and audit history." : restored === "expired" ? "This proposal expired." : restored === "stale" ? failure(412) : "");
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);
  const matches = !proposal.destructive || typed === proposal.phrase;

  async function decide(cancel = false) {
    if (active.current || phase !== "review" || (!cancel && !matches)) return;
    const controller = new AbortController();
    active.current = controller;
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(30000)]);
    setPhase("applying");
    setError("");
    try {
      const response = await withAssistantCSRF(token => fetch(consoleURL(cancel ? "api/assistant/approvals?proposal_id=" + encodeURIComponent(proposal.id) : "api/assistant/apply"), {
        method: cancel ? "DELETE" : "POST", credentials: "same-origin", mode: "same-origin", redirect: "error", cache: "no-store", signal,
        headers: { "Content-Type": "application/json", "X-CSRF-Token": token },
        body: cancel ? undefined : JSON.stringify({ proposal_id: proposal.id, confirmation: typed }),
      }), signal);
      if (!cancel && validation && (response.status === 200 || response.status === 422)) {
        const result = await response.json();
        if (typeof result.valid !== "boolean" || result.valid !== response.ok) throw Error();
        setValid(result.valid);
      } else if (!response.ok) throw new AssistantStatusError(response.status);
      if (!cancel && (((adminKey || proposal.operation === "issueCaller") && response.status === 201) ||
          (proposal.operation === "rotateCaller" && response.status === 200))) {
        const body = await response.text();
        if (body) {
          const { token, published, id } = JSON.parse(body);
          if (adminKey && typeof id === "string") setKeyID(id);
          setPublished(published !== false);
          if (typeof token === "string") setIssued(token);
        }
      }
      if (!cancel && proposal.operation === "startControlPlaneBackup") {
        const id = backupReceiptID(await response.json());
        if (response.status !== 202 || !id) throw new Error("Invalid backup receipt");
        setBackupID(id);
      }
      setPhase(cancel ? "canceled" : "applied");
      setTyped("");
    } catch (cause) {
      if (controller.signal.aborted) return;
      const status = cause instanceof AssistantStatusError ? cause.status : 0;
      if (posture && !cancel && (status === 0 || status === 409 || status >= 500)) {
        setError(verifyPosture); setPhase("rejected"); return;
      }
      setError(failure(status));
      setPhase(status >= 400 && status < 500 && status !== 429 ? "rejected" : "review");
    } finally { active.current = null; }
  }

  return <section aria-label="Proposed change" className="my-3 space-y-3 rounded-xl border border-white/20 bg-white/5 p-4">
    <h3 className="font-display text-lg">{validation ? "Review validation request" : "Review proposed change"}</h3>
    <p className="break-all font-mono text-sm">{proposal.method} {proposal.path}</p>
    <dl className="grid gap-1 text-sm">
      <dt className="text-white/60">Operation</dt><dd>{proposal.operation}</dd>
      {proposal.etag && <><dt className="text-white/60">Current ETag</dt><dd className="break-all font-mono">{proposal.etag}</dd></>}
    </dl>
    <div><h4 className="text-sm text-white/60">Proposed body</h4>
      <pre className="max-h-56 overflow-auto whitespace-pre-wrap break-all text-sm">{proposal.body || "No request body"}</pre>
    </div>
    {issued && createPortal(
      <aside aria-label={adminKey ? "Issued admin key" : "Issued caller token"} className="fixed inset-x-4 bottom-4 z-50 space-y-3 rounded border bg-black p-4 text-white">
        <p>Save this {adminKey ? "admin key" : "caller token"} now. It is shown once.</p>
        {adminKey && keyID && <p>Key ID <code>{keyID}</code></p>}
        {!published && <p>The key was committed. Machine credential publication is pending.</p>}
        <code className="block break-all">{issued}</code>
        <button type="button" onClick={() => setIssued("")}>Dismiss token</button>
      </aside>, document.body)}
    {error && <p role="alert">{error}</p>}
    {phase === "review" || phase === "applying" ? <>
      {proposal.destructive && <label className="block text-sm">
        <span id={phraseId}>Type <strong className="select-all font-mono">{proposal.phrase}</strong> to confirm this destructive change.</span>
        <input aria-label="Destructive confirmation" aria-describedby={phraseId} value={typed} onChange={event => setTyped(event.target.value)}
          disabled={phase === "applying"} autoComplete="off" spellCheck={false} className="mt-2 block w-full rounded border border-white/25 bg-black p-2" />
      </label>}
      <div className="flex gap-2">
        <button type="button" onClick={() => void decide()} disabled={!matches || phase === "applying"} className="rounded bg-white px-3 py-2 text-black disabled:opacity-50">{phase === "applying" ? (validation ? "Validating…" : "Applying…") : validation ? "Run validation" : "Confirm change"}</button>
        <button type="button" disabled={phase === "applying"} onClick={() => void decide(true)} className="rounded border border-white/25 px-3 py-2">Cancel</button>
      </div>
    </> : phase !== "rejected" && <p role="status">{phase === "applied" ? (validation ? (valid === true ? "Validation passed." : valid === false ? "Validation failed." : "Validation result unavailable.") : backupID ? `Backup accepted. Operation ID ${backupID}` : "Change applied.") : "Proposal canceled."}</p>}
  </section>;
}
