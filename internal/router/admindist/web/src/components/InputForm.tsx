// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useId, useRef, useState } from "react";
import { z } from "zod";
import { consoleURL } from "@/lib/consoleRoutes";
import { withAssistantCSRF } from "@/sandbox/read";
import { readProposal, type WriteProposal } from "./ConfirmationCard";

const name = z.string().min(1).max(256);
const safeKey = name.refine(key => !["constructor", "__proto__", "prototype"].includes(key));
const fieldSchema = z.object({
  name: safeKey, label: name, type: z.enum(["text","number","boolean","single-choice","multi-choice","date","duration","key-value","secret"]),
  required: z.boolean().optional(), min: z.number().optional(), max: z.number().optional(), unit: name.optional(),
  choices: z.array(name).max(1024).optional(),
  prefill: z.unknown().optional(), suggestion: z.unknown().optional(), source: name.optional(),
});
const schema = z.object({
  form_id: name, proposal_id: name.optional(), operation: name, state: z.enum(["pending","submitted","cancelled","expired"]),
  fields: z.array(fieldSchema).max(128).nullish(), expires_at: z.string().optional(),
});
type Field = z.infer<typeof fieldSchema>;
export type InputForm = z.infer<typeof schema>;
export function readInputForm(raw: unknown) {
  const result = schema.safeParse(raw);
  if (!result.success) return;
  const fields = result.data.fields ?? [];
  if ((result.data.state === "pending" && !fields.length) || new Set(fields.map(f => f.name)).size !== fields.length ||
      fields.some(f => f.type === "secret" && (f.prefill != null || f.suggestion != null))) return;
  return result.data;
}
export const formOptions = { credentials: "same-origin", mode: "same-origin", redirect: "error", cache: "no-store" } as const;

function printable(value: unknown) {
  if (value == null) return "";
  return typeof value === "object" ? JSON.stringify(value) : String(value);
}

function FieldControl({field, id, invalid}: {field: Field; id: string; invalid: boolean}) {
  const attrs = {id, name:field.name, required:field.required, "aria-invalid":invalid || undefined,
    "aria-describedby":invalid ? id + "-error" : undefined, className:"block w-full rounded border border-white/30 bg-black p-2"};
  const value = field.prefill;
  switch (field.type) {
    case "single-choice": case "multi-choice":
      return <select {...attrs} multiple={field.type === "multi-choice"} defaultValue={Array.isArray(value) ? value.map(String) : printable(value)}>
        {field.type === "single-choice" && <option value="">Select a value</option>}
        {field.choices?.map(c => <option key={c} value={c}>{c}</option>)}</select>;
    case "boolean": return <select {...attrs} defaultValue={printable(value)}><option value="">Select a value</option><option value="true">Yes</option><option value="false">No</option></select>;
    case "key-value": return <textarea {...attrs} defaultValue={printable(value)} placeholder={'{"key":"value"}'} />;
    case "secret": return <input {...attrs} type="password" autoComplete="new-password" spellCheck={false} />;
    case "number": return <input {...attrs} type="number" step="any" min={field.min} max={field.max} defaultValue={printable(value)} />;
    default: return <input {...attrs} type={field.type === "date" ? "date" : "text"} defaultValue={printable(value)} />;
  }
}

export function InputCard({form, onProposal, refresh}: {form: InputForm; onProposal: (p: WriteProposal) => void; refresh: () => void}) {
  const prefix = useId();
  const element = useRef<HTMLFormElement>(null);
  const active = useRef<AbortController | null>(null);
  const [busy,setBusy] = useState(false);
  const [state,setState] = useState(form.state);
  const [errors,setErrors] = useState<Record<string,string>>({});
  const [error,setError] = useState("");
  useEffect(() => () => active.current?.abort(), []);
  useEffect(() => { setState(form.state); }, [form.state]);
  useEffect(() => {
    if (state !== "pending" || !form.expires_at) return;
    const remaining = Date.parse(form.expires_at) - Date.now();
    if (!Number.isFinite(remaining)) return;
    const timer = window.setTimeout(refresh, Math.max(100, remaining + 100));
    return () => clearTimeout(timer);
  }, [form.expires_at,state,refresh]);

  function invalid(problems: Record<string,string>) {
    setErrors(problems);
    const first = form.fields?.find(f => Object.hasOwn(problems,f.name));
    const control = first && element.current?.elements.namedItem(first.name);
    if (control instanceof HTMLElement) control.focus();
  }
  async function decide(cancel: boolean) {
    if (active.current || !element.current) return;
    const values: Record<string,unknown> = Object.create(null);
    const data = cancel ? new FormData() : new FormData(element.current);
    const problems: Record<string,string> = Object.create(null);
    if (!cancel) for (const field of form.fields ?? []) {
      const raw = data.get(field.name);
      if (field.type === "multi-choice") {
        values[field.name] = data.getAll(field.name);
        continue;
      }
      if (raw === null || raw === "") continue;
      if (field.type === "key-value") {
        try {
          const entries: unknown = JSON.parse(String(raw));
          if (!entries || typeof entries !== "object" || Array.isArray(entries) || !Object.values(entries).every(v => typeof v === "string")) throw Error();
          values[field.name] = entries;
        } catch { problems[field.name] = "Enter a JSON object with text values."; }
      }
      else if (field.type === "boolean") values[field.name] = raw === "true";
      else if (field.type === "number") values[field.name] = Number(raw);
      else values[field.name] = raw;
    }
    if (Object.keys(problems).length) { invalid(problems); return; }
    const controller = new AbortController();
    active.current = controller;
    setBusy(true); setErrors({}); setError("");
    try {
      const signal = AbortSignal.any([controller.signal,AbortSignal.timeout(30000)]);
      const response = await withAssistantCSRF(token => fetch(consoleURL("api/assistant/forms/" + (cancel ? "cancel" : "submit")), {
        ...formOptions, method:"POST", headers:{"Content-Type":"application/json","X-CSRF-Token":token}, signal,
        body: JSON.stringify(cancel ? {form_id:form.form_id} : {form_id:form.form_id,values}),
      }),signal);
      if (response.status === 422) {
        const result = await response.json().catch(() => ({}));
        for (const f of form.fields ?? []) if (result.errors && Object.hasOwn(result.errors,f.name)) problems[f.name] = "Check this value and try again.";
        invalid(problems); setError(Object.keys(problems).length ? "Review the highlighted fields." : "The router could not validate these values."); return;
      }
      if (!response.ok) { if ([401,403,404,409,410,412].includes(response.status)) refresh(); throw Error(); }
      const result = await response.json();
      const proposal = readProposal(result.proposal);
      const outcome = readInputForm(result.form);
      if (outcome?.form_id !== form.form_id || outcome.state !== (cancel ? "cancelled" : "submitted") || (!cancel && !proposal)) {
        refresh();
        throw Error();
      }
      if (proposal) onProposal(proposal);
      setState(outcome.state);
      refresh();
    } catch { if (!controller.signal.aborted) setError("Could not verify the form outcome. Reload to check its status."); }
    finally { active.current = null; if (!controller.signal.aborted) setBusy(false); }
  }
  return <section aria-label={form.operation} className="my-3 rounded-xl border border-white/20 p-4">
    <h3 className="text-lg">{form.operation}</h3>
    {state !== "pending" ? <p role="status">Form {state}.</p> :
      <form ref={element} aria-label="Requested input" onSubmit={e => { e.preventDefault(); void decide(false); }} className="space-y-3">
        {form.operation === "saveAdminSecurityPostureReport" && <p>Enter the generation time from your security doctor report. Select each observed result and leave unchecked items blank. Saving replaces the latest summary.</p>}
        {(form.operation === "putProvider" || form.operation === "validateProvider") && <p>Set the provider key in the router service environment on every replica, or map a deployment secret to an environment variable. Enter only the variable name here (for example, PROVIDER_API_KEY). Restart the service after changing its environment.</p>}
        {(form.fields ?? []).map((f,i) => {
          const id = prefix + i;
          return <div key={f.name}><label htmlFor={id}>{f.label}{f.unit && " (" + f.unit + ")"}{f.required && " (required)"}</label>
            <FieldControl field={f} id={id} invalid={!!errors[f.name]} />
            {f.source && <p>Source: {f.source}</p>}
            {f.suggestion != null && <p>Suggested value: {printable(f.suggestion)}</p>}
            {errors[f.name] && <p role="alert" id={id+"-error"}>{errors[f.name]}</p>}</div>;
        })}
        {error && <p role="alert">{error}</p>}
        <button type="submit" disabled={busy} className="rounded bg-white px-3 py-2 text-black">{form.operation === "validateConfigGroupTargets" || form.operation === "validateProvider" ? "Review validation" : "Review change"}</button>
        <button type="button" disabled={busy} className="ml-2 rounded border px-3 py-2" onClick={() => void decide(true)}>Cancel form</button>
      </form>}
  </section>;
}
