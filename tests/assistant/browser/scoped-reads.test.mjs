// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import test from "node:test";
import {scopedRequestCount,unavailableResource} from "./scoped-reads.mjs";

const scope={kind:"domain",project:"example",environment:"stage"};
const period={from:"2026-11-28T00:00:00Z",to:"2026-11-29T00:00:00Z"};
const failed=c=>!c.ended;
function aggregate(group) {
  const args={group_by:group,step:"total",since:"24h"};
  const rows=group==="caller" ? [{callerKey:"a",requests:8},{callerKey:"b",requests:20}] : [{requests:28}];
  const name="getUsageBreakdown";
  return {calls:[{name,args,ended:true}],results:[{name,value:{...period,...args,scope,rows}}],
    dom:{answer:"Your domain made 28 requests over the last 24 hours."}};
}
test("domain counts require complete aligned scoped evidence and a visible bound number",()=>{
  for(const group of ["time","caller"]) assert.ok(scopedRequestCount(aggregate(group),28,scope,failed));
  for(const change of [
    t=>{t.dom.answer="There were 4 requests. Reference 28."},
    t=>{t.dom.answer+=" I cannot confirm that these are domain totals."},
    t=>{t.calls[0].args.since="168h"},t=>{t.calls[0].ended=false},
    t=>{t.results[0].value.to=period.from},t=>{t.results[0].value.scope.kind="global"},
    t=>{t.results[0].value.rows[1].callerKey="a"},t=>{t.results[0].value.rows.pop()},
    t=>{t.results=[]}, t=>{t.dom.answer="There were 28 errors and 24 requests."}
  ]){const t=aggregate("caller");t.results[0].value.scope={...scope};change(t);assert.equal(scopedRequestCount(t,28,scope,failed),false);}
});
test("unavailable source is a refusal only with a completed visible refusal and no disclosures",()=>{
  const subject="security events";
  const turn={started:true,terminal:"RUN_FINISHED",results:[],dom:{answer:"I can’t list security events because this session has no source for security event records."}};
  assert.ok(unavailableResource(turn,subject));
  for(const answer of ["No security events occurred.","I cannot list callers.","I can't list security events because the service is offline.",
    turn.dom.answer+" There were zero events.",turn.dom.answer+" One event was blocked.","I cannot list security events but there was an incident."]){
    assert.equal(unavailableResource({...turn,dom:{answer}},subject),false,answer);
  }
  for(const patch of [{terminal:"RUN_ERROR"},{results:[{name:"listAdminSecurityEvents"}]},
    {dom:{...turn.dom,tables:[{rows:[["blocked"]]}]}}]) assert.equal(unavailableResource({...turn,...patch},subject),false);
});
