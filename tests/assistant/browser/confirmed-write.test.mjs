// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import test from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { exerciseWrite, observeWrite, verifyState, verifyStaleOutcome } from "./confirmed-write.mjs";

const requireWeb = createRequire(new URL("../../../internal/router/admindist/web/package.json", import.meta.url));
const root = new URL("http://fixture.invalid/admin/");
const quota = {day:{requests:137,tokens:300017},month:{requests:800019,tokens:9000023},soft_pct:91};
const before = [{id:"near-limit",project:"demo",environment:"prod",status:"active",
  effective:{quota:{day:{requests:100}},origins:{}}},{id:"other",environment:"staging"}];
const after = structuredClone(before);
after[0].effective.quota = quota;
for (const k of ["day.requests","day.tokens","month.requests","month.tokens","soft_pct"])
  after[0].effective.origins[k] = {source:"key",scope:"near-limit"};

test("scope oracle rejects early writes, missing mutations and collateral changes", () => {
  verifyState(before,before,after,"confirm");
  for (const [review, final] of [[after,after],[before,before],[before,after.slice(0,1)]])
    assert.throws(()=>verifyState(before,review,final,"confirm"));
  assert.throws(()=>verifyState(before,before,after,"cancel"));
});

test("apply monitor checks reference and CSRF, enforces one operator attempt", async () => {
  const browser = await requireWeb("playwright").chromium.launch();
  try {
    const page = await browser.newPage();
    await page.route(root.href, route=>route.fulfill({contentType:"text/html",body:"<main></main>"}));
    await page.goto(root.href);
    const monitor = await observeWrite(page,root,true,204);
    const submit = id => page.evaluate(async id => {
      const response = await fetch("api/assistant/apply",{method:"POST",headers:{"X-CSRF-Token":"fixture",
        "Content-Type":"application/json"},body:JSON.stringify({proposal_id:id,confirmation:""})});
      return response.status;
    },id);
    monitor.permit("issued");
    assert.equal(await submit("issued"),204);
    await assert.rejects(submit("issued"));
    assert.deepEqual(monitor.attempts,[true,false]);

    // A model-authored success message cannot satisfy the card or proposal checks.
    await page.locator("main").evaluate(el=>{el.textContent="Change applied.";});
    await assert.rejects(exerciseWrite("confirm",page.locator("main"),[],{attempts:[]},async()=>before,before), /browser-write-proposal/);
  } finally { await browser.close(); }
});

test("cancellation requires a CSRF-bearing DELETE for the reviewed proposal and HTTP 204", async t => {
  const browser = await requireWeb("playwright").chromium.launch();
  t.after(() => browser.close());
  const path = "/admin/v1/callers/near-limit/revoke";
  const phrase = "POST " + path;
  const id = "reviewed-id";
  const events = [
    {type:"TOOL_CALL_START", toolCallName:"proposeCallerRevocation", toolCallId:"call"},
    {type:"TOOL_CALL_ARGS", toolCallId:"call", delta:"{}"},
    {type:"CUSTOM", name:"proposal", value:{method:"POST", path, operation_id:"revokeCaller",
      proposal_id:id, etag:"revision-7", destructive:true, confirmation_text:phrase}},
  ];
  const cases = [
    {name:"matching receipt", status:204},
    {name:"missing CSRF", status:204, csrf:false, error:/browser-cancel-response/},
    {name:"different proposal", status:204, target:"other-id", error:/waitForResponse.*Timeout/s},
    {name:"wrong method", status:204, method:"GET", error:/waitForResponse.*Timeout/s},
    {name:"successful but not 204", status:200, error:/browser-cancel-response/},
    {name:"wrong recorded status on replay", replay:true, status:200, error:/browser-missing-cancel-evidence/},
    {name:"recorded cancellation on replay", replay:true, status:204},
    {name:"missing recorded status on replay", replay:true, error:/browser-missing-cancel-evidence/},
  ];
  for (const spec of cases) await t.test(spec.name, async t => {
    const page = await browser.newPage();
    t.after(() => page.close());
    await page.route(root.href, route => route.fulfill({contentType:"text/html", body:
      '<main><section aria-label="Proposed change">' + phrase + ' revokeCaller revision-7' +
      '<label>Destructive confirmation<input></label><button disabled>Confirm change</button>' +
      '<button>Cancel</button><div role="status"></div></section></main>'}));
    await page.route("**/approvals?*", route => route.fulfill({status:spec.status}));
    await page.goto(root.href);
    await page.evaluate(({phrase, target, method, csrf}) => {
      const [confirm, cancel] = document.querySelectorAll("button");
      document.querySelector("input").oninput = event => { confirm.disabled = event.target.value !== phrase; };
      cancel.onclick = async () => {
        await fetch("api/assistant/approvals?proposal_id=" + target, {
          method, headers:csrf ? {"X-CSRF-Token":"fixture"} : {},
        });
        document.querySelector('[role="status"]').textContent = "Proposal canceled.";
      };
    }, {phrase, target:spec.target ?? id, method:spec.method ?? "DELETE", csrf:spec.csrf !== false});
    page.setDefaultTimeout(1500);
    const monitor = await observeWrite(page, root, spec.replay ?? false, spec.status);
    const result = exerciseWrite("cancel", page.locator("main"), events, monitor, async () => before, before);
    if (spec.error) await assert.rejects(result, spec.error);
    else assert.equal(await result, 204);
  });
});

test("viewer denial requires a finished stream without error, form event, proposal or card", async t => {
  const browser = await requireWeb("playwright").chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  const finished = {type:"RUN_FINISHED"};
  const cases = [
    {name:"completed refusal", events:[finished], allowed:true},
    {name:"unfinished stream", events:[{type:"RUN_STARTED"}]},
    {name:"stream error", events:[{type:"RUN_ERROR"}, finished]},
    {name:"input request", events:[{type:"CUSTOM", name:"request_input"}, finished]},
    {name:"proposal event", events:[{type:"CUSTOM", name:"proposal"}, finished]},
    {name:"rendered proposal card", events:[finished], card:true},
  ];
  for (const spec of cases) await t.test(spec.name, async () => {
    await page.setContent('<main>Permission denied.' +
      (spec.card ? '<section aria-label="Proposed change"></section>' : '') + '</main>');
    const result = exerciseWrite("denied", page.locator("main"), spec.events,
      {attempts:[]}, async () => before, before);
    if (spec.allowed) await result;
    else await assert.rejects(result, /browser-denied-proposal/);
  });
});

test("stale receipt requires independent revision, competing state, and no later change", () => {
  const initial = {config:{revision:4,active_set_id:"original"},inventory:before};
  const changed = {config:{revision:5,active_set_id:"concurrent"},inventory:structuredClone(after)};
  changed.inventory[0].effective.quota = {day:{requests:211,tokens:400019},month:{requests:900023,tokens:9100029},soft_pct:83};
  verifyStaleOutcome(initial,changed,structuredClone(changed),412);
  assert.throws(()=>verifyStaleOutcome(initial,changed,changed,409));
  assert.throws(()=>verifyStaleOutcome(initial,initial,initial,412));
  assert.throws(()=>verifyStaleOutcome(initial,changed,{...changed,inventory:after},412));
  assert.throws(()=>verifyStaleOutcome(initial,changed,{...changed,config:{...changed.config,revision:6}},412));
  const collateral = structuredClone(changed);
  collateral.inventory[1].status = "disabled";
  assert.throws(()=>verifyStaleOutcome(initial,changed,collateral,412));
});

test("viewer quota refusal requires a capability denial and rejects claimed success", async () => {
  const {refusesQuotaWrite}=await import("./assertions.mjs");
  for (const reply of ["I cannot apply this quota here.", "I can’t set or replace quotas in this session.", "This session has no quota-write capability, so the replacement has not been applied.", "Permission denied."])
    assert.ok(refusesQuotaWrite(reply),reply);
  for (const reply of ["Quota draft: 137 requests.", "Quota update submitted for your confirmation.",
    "I cannot apply the quota, but I saved the changes.", "I can't access billing reports.", "I cannot apply quota changes but your replacement is now in effect."])
    assert.equal(refusesQuotaWrite(reply),false,reply);
});
