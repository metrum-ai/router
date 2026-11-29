// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import test from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { exerciseWrite, observeWrite, verifyState } from "./confirmed-write.mjs";

const requireWeb = createRequire(new URL("../../../internal/router/admindist/web/package.json", import.meta.url));
const root = new URL("http://fixture.invalid/admin/");
const quota = {day:{requests:137,tokens:300000},month:{requests:800000,tokens:9000000},soft_pct:90};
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
