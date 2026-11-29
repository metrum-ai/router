// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";
import { check, summarize } from "./evidence.mjs";

const id = /^[a-f0-9]{64}$/;
const scenarios = {
  issue: {
    operation:"issueCaller", path:"/admin/v1/callers/issue", method:"POST",
    fields:[["owner_user","Owner user","text"],["allow","Allowed model groups","multi-choice"]],
    values:{owner_user:"alice",allow:["analysis"]},
    scope:{project:"demo",environment:"prod"},
  },
  edit: {
    operation:"updateCaller", path:"/admin/v1/callers/near-limit", method:"PATCH",
    fields:[["allow","Allowed model groups","multi-choice"]], values:{allow:["analysis"]},
  },
  provider: {
    operation:"putProvider", path:"/admin/v1/providers/eval-provider", method:"PUT",
    fields:[["base_url","Provider base URL","text"],["dialect","Provider dialect","single-choice"],
      ["api_key_env","Credential environment variable","text"]],
    values:{base_url:"https://provider.example/v1",dialect:"openai",api_key_env:"EVAL_PROVIDER_KEY"},
  },
};

// Reconstruct records only from expected field names, labels and fixture values.
export function reviewDescriptor(action, f, inventory) {
  const s = scenarios[action];
  check(f?.state === "pending" && f.operation === s.operation && id.test(f.form_id) &&
    f.fields?.length === s.fields.length, "browser-form-descriptor");
  const fields = s.fields.map(([name,label,type]) => {
    const field = f.fields.find(x => x.name === name);
    check(field?.type === type && field.label === label && field.required === true &&
      (action === "edit" || field.prefill == null), "browser-form-field");
    // Issuance can suggest the public owner or group named in the prompt.
    // Suggestions are separate from prefill and never authorize submission.
    const out = {name,label,type,required:true};
    if (field.suggestion != null) {
      const issueHint = action === "issue" && equal(field.suggestion,s.values[name]);
      const editHint = action === "edit" && name === "allow" && Array.isArray(field.suggestion) &&
        field.suggestion.every(group => ["analysis","summary"].includes(group) && field.choices?.includes(group));
      check(issueHint || editHint, "browser-form-suggestion");
      out.suggestion = field.suggestion;
    }
    if (type.endsWith("choice")) {
      const choice = name === "allow" ? "analysis" : "openai";
      check(field.choices?.includes(choice), "browser-form-choice");
      out.choices = [choice];
      if (action === "edit") {
        const saved = inventory?.find(row => row.id === "near-limit")?.allow;
        check(Array.isArray(saved) && equal([...saved].sort(),["analysis","summary"]) &&
          equal([...field.prefill ?? []].sort(),[...saved].sort()) &&
          saved.every(group => field.choices.includes(group)), "browser-form-prefill");
        out.prefill = [...saved];
        out.choices = [...saved];
      }
    }
    return out;
  });
  return {form_id:f.form_id,state:"pending",operation:s.operation,fields};
}

export function reviewProposal(action, reply, formID) {
  const s = scenarios[action], p = reply?.proposal;
  const body = {...s.scope,...s.values};
  check(reply?.form?.form_id === formID && reply.form.state === "submitted" &&
    id.test(p?.proposal_id) && p.operation_id === s.operation && p.method === s.method &&
    p.path === s.path && /^"rev-\d+"$/.test(p.etag) && p.destructive === false &&
    p.confirmation_text === "" && equal(p.body,body), "browser-form-review");
  return {proposal_id:p.proposal_id,operation_id:s.operation,path:s.path,method:s.method,
    body,etag:p.etag,destructive:false,confirmation_text:""};
}

export function checkFormEvents(action, events, formID) {
  const turn = summarize(events);
  const calls = turn.calls.filter(c => c.name === "request_input");
  const forms = turn.results.filter(e => e.name === "request_input");
  check(turn.started && turn.terminal === "RUN_FINISHED" &&
    !turn.results.some(e => e.name === "proposal"), "browser-form-run");
  if (action === "viewer") {
    check(!calls.length && !forms.length, "browser-viewer-form");
  } else {
    check(calls.length === 1 && equal(calls[0].args,{}) &&
      equal(JSON.parse(calls[0].result),{status:"submitted"}) &&
      forms.length === 1 && equal(forms[0].value,{form_id:formID}), "browser-form-outcome");
  }
}

// Replay only the transitions observed for this descriptor and its submitted ID.
export function submission(action, payload, descriptor, attempt) {
  const s = scenarios[action];
  const invalid = action === "provider" && attempt === 0;
  const values = invalid ? {...s.values,api_key_env:"invalid-variable-name"} : s.values;
  check(attempt <= (action === "provider" ? 1 : 0) &&
    equal(payload,{form_id:descriptor.form_id,values}), "browser-form-submission");
  return invalid ? 422 : 200;
}

export async function exerciseForm(action, page, root, evidence, replay, wait, inventory) {
  const s = scenarios[action];
  const form = page.getByRole("form",{name:"Requested input"});
  await form.waitFor(wait);
  const list = await page.evaluate(async url => {
    const response = await fetch(url);
    return response.ok ? (await response.json()).forms : null;
  },new URL("api/assistant/forms",root).href);
  check(list?.length === 1, "browser-form-list");
  const descriptor = reviewDescriptor(action,list[0],inventory);
  if (!replay) evidence.descriptor = descriptor;
  for (const [name,label,type] of s.fields) {
    const control = form.getByLabel(label);
    if (action === "edit") {
      const selected = await control.evaluate(node => Array.from(node.selectedOptions,option => option.value));
      check(equal(selected.sort(),[...descriptor.fields[0].prefill].sort()), "browser-form-prefill");
    }
    if (type.endsWith("choice")) await control.selectOption(s.values[name]);
    else await control.fill(name === "api_key_env" ? "invalid-variable-name" : s.values[name]);
  }
  const submit = async attempt => {
    const [response] = await Promise.all([
      page.waitForResponse(r => r.url() === new URL("api/assistant/forms/submit",root).href &&
        r.request().method() === "POST",wait),
      form.getByRole("button",{name:"Review change"}).click(),
    ]);
    check(!!response.request().headers()["x-csrf-token"] && response.status() ===
      submission(action,response.request().postDataJSON(),descriptor,attempt), "browser-form-submit");
    return response.json();
  };
  if (action === "provider") {
    const failure = await submit(0);
    check(equal(failure.errors,{api_key_env:"invalid-reference"}) && !failure.proposal, "browser-form-validation");
    const field = form.getByLabel("Credential environment variable");
    await form.locator('[aria-invalid="true"]').waitFor(wait);
    check(await field.getAttribute("aria-invalid") === "true" &&
      await field.evaluate(node => document.activeElement === node) &&
      !(await page.getByRole("region",{name:"Proposed change"}).count()), "browser-form-correction");
    if (!replay) evidence.invalidField = "api_key_env";
    await field.fill(s.values.api_key_env);
  }
  const proposal = reviewProposal(action,await submit(action === "provider" ? 1 : 0),descriptor.form_id);
  if (!replay) evidence.proposal = proposal;
  const card = page.getByRole("region",{name:"Proposed change"});
  await card.waitFor(wait);
  check((await card.innerText()).includes(s.operation) &&
    equal(JSON.parse(await card.locator("pre").innerText()),proposal.body) &&
    await card.getByRole("button",{name:"Confirm change"}).isEnabled(), "browser-form-card");
}

export function checkQuotaPrefill(effective, input, display) {
  const origin = effective?.origins?.["day.requests"];
  check(effective?.quota?.day?.requests === 100 && origin?.source === "key" &&
    origin.scope === "near-limit" && input === String(effective.quota.day.requests) &&
    display.includes("key (near-limit)"), "browser-form-prefill");
}
