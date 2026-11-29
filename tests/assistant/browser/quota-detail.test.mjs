// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import { quotaDetail } from "./quota-assertions.mjs";

const spec = JSON.parse(await readFile(new URL("../cases/monthly-analyst.yaml",import.meta.url)));
const detail = caller => spec.assertions.find(a => a.caller === caller);

function turn(id,summary) {
  return {results:[{name:"getCallerQuota",value:{rows:[{id,quota:summary}]}}],
    dom:{tables:[{source:"Caller API keys",headers:["ID","Configured quota"],rows:[[id,summary]]}]}};
}

test("a monthly key override must not claim the inherited daily limit", () => {
  const effective = {source:"key",scope:"analyst",quota:{day:{requests:600},month:{requests:1000000}},
    origins:{"day.requests":{source:"global_default",scope:"global"},"month.requests":{source:"key",scope:"analyst"}}};
  const summary = "Daily: 600 requests (global_default, global), 300000 tokens (global_default, global); monthly: 1000000 requests (key, analyst), 9000000 tokens (global_default, global).";
  const run = turn("analyst",summary);
  assert.ok(quotaDetail(run,detail("analyst"),effective));
  for (const substitute of ["600 requests (key, analyst)", "1600 requests (global_default, global)"]) {
    assert.equal(quotaDetail(turn("analyst",summary.replace("600 requests (global_default, global)",substitute)),detail("analyst"),effective),false);
  }
  const fake = structuredClone(run);
  fake.dom.tables[0].source="assistant-answer";
  assert.equal(quotaDetail(fake,detail("analyst"),effective),false);
});

test("monthly-only quota remains finite and visible", () => {
  const policy = {source:"key",scope:"disabled",quota:{month:{requests:4500}},
    origins:{"month.requests":{source:"key",scope:"disabled"}}};
  const summary = "Daily: no cap on requests, no cap on tokens; monthly: 4500 requests (key, disabled), no cap on tokens; lifetime: no cap on tokens.";
  assert.ok(quotaDetail(turn("disabled",summary),detail("disabled"),policy));
  for (const wrong of [summary.replace("no cap on requests","Unlimited (explicit)"), summary.replace("4500","450")])
    assert.equal(quotaDetail(turn("disabled",wrong),detail("disabled"),policy),false);
});

test("posture contains exactly the direct and inherited explicitly unlimited keys", async () => {
  const {select} = await import("./assertions.mjs");
  const spec = JSON.parse(await readFile(new URL("../cases/unlimited-writer.yaml",import.meta.url)));
  const policy = (source,scope,unlimited) => ({source,scope,quota:{unlimited}});
  const callers = [
    {id:"writer",project:"demo",environment:"prod",effective_quota:policy("key","writer",true)},
    {id:"alex-demo-staging",project:"demo",environment:"staging",effective_quota:policy("project_default","demo/staging",true)},
    {id:"disabled",project:"demo",environment:"staging",effective_quota:policy("key","disabled",false)},
  ];
  const oracle = id => spec.ground_truth.find(q => q.id === id).select;
  const inventory = select(oracle("inventory"),{callers});
  const report = {explicitly_unlimited_callers:inventory,findings:[{check:"explicitly-unlimited-callers",status:"warn"}]};
  const posture = select(oracle("posture"),report);
  assert.deepEqual(posture,inventory);
  const check = spec.assertions.find(a => a.op === "jq").select;
  assert.equal(select(check,{truth:{posture}}),true);
  for (const rows of [posture.slice(1), [...posture, {id:"disabled",source:"key",scope:"disabled"}],
    posture.map(r => ({...r,source:"key"}))])
    assert.equal(select(check,{truth:{posture:rows}}),false);
});
