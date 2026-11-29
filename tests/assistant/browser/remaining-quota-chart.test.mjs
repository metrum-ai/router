// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { evaluate } from "./assertions.mjs";
import { summarize } from "./evidence.mjs";

const spec = JSON.parse(readFileSync(new URL("../cases/remaining-quotas-by-user.yaml",import.meta.url)));
function fixture(grouped = true) {
  const keys = [["exhausted","Alice",5,0],["active","Alice",20,7],["free","Bob",0,null]];
  const fields = grouped ? ["user","remainingRequests","callerKey"] : ["user","remainingRequests"];
  const binding = {kind:"bar",x:"user",y:"remainingRequests",...(grouped ? {series:"callerKey"} : {})};
  const rows = grouped ? keys.slice(0,2).map(([callerKey,user,,remainingRequests]) =>
    ({user,remainingRequests,callerKey})) : [{user:"Alice",remainingRequests:7}];
  const notes = ["Bob / free — Unlimited","Alice / exhausted — 0 daily requests remaining"];
  const summary = grouped ? "Daily requests remaining by caller key per user" : "Sum of finite daily requests remaining per user";
  const chart = {notes,...binding,title:"Remaining",rows,columns:fields.map(key=>({key,label:key}))};
  const table = {headers:fields,rows:rows.map(r=>fields.map(k=>String(r[k])))};
  const turn = {started:true,terminal:"RUN_FINISHED",text:"",activityCount:0,
    calls:[{name:"getCallerQuotaPivot",id:"p",args:{},ended:true,result:"OK"},
      {name:"render_chart",id:"r",args:{...binding,source_tool_call_id:"p",aggregate:grouped?"none":"sum"},ended:true,result:"OK"}],
    results:[{name:"render_chart",value:chart}],
    dom:{charts:[],otherVisuals:0,tables:[],forms:[],downloads:[],cards:[],answer:"free: Unlimited (explicit)",text:"",
      controlledCharts:[{notes:[...notes],summaries:[summary],title:"Remaining",kind:"bar",plotted:true,tables:[table]}]}};
  return {turns:[turn],access:{},truth:{
    owners:keys.map(([id,owner,limit])=>({id,owner,effective:{quota:{day:{requests:limit},unlimited:!limit}}})),
    usage:keys.map(([id,,limit,left])=>({id,limit,left}))}};
}
test("remaining chart accepts keyed balances and explicit user sums",()=>{
  for (const grouped of [true,false]) assert.deepEqual(evaluate(spec,fixture(grouped)),[]);
});
test("remaining chart rejects substitutions, surplus plots and inaccurate evidence",()=>{
  const mutations = [
    t=>t.calls[1].args.source_tool_call_id="other", t=>t.calls[0].name="getUsageBreakdown",
    t=>t.results[0].value.y="dailyRequestLimit", t=>t.calls[1].args.x="callerKey",
    t=>t.results[0].value.rows.shift(), t=>t.dom.controlledCharts[0].tables[0].rows[0][1]="5",
    t=>t.results[0].value.rows.push({user:"Bob",remainingRequests:0,callerKey:"free"}),
    t=>t.dom.controlledCharts[0].notes=[], t=>t.results.push({name:"chart_metrics",value:{}}),
    t=>t.calls.push({...t.calls[0],name:"chart_metrics"}), t=>t.dom.charts.push("requests-by-time"),
    t=>t.dom.controlledCharts.push({...t.dom.controlledCharts[0],kind:"line"}),
    t=>t.calls.push({...t.calls[0],name:"generateSandboxedUi"}), t=>t.dom.otherVisuals++,
    t=>t.activityCount=summarize([{type:"ACTIVITY_SNAPSHOT"}]).activityCount,
  ];
  for (const mutate of mutations) {
    const e=fixture(); mutate(e.turns[0]); assert.ok(evaluate(spec,e).length,String(mutate));
  }
  const sum=fixture(false); delete sum.turns[0].calls[1].args.aggregate;
  assert.ok(evaluate(spec,sum).length);
});
test("unavailable pivot cannot be replaced by a requests time series even with RUN_FINISHED",()=>{
  const e=fixture(), t=e.turns[0];
  t.calls[0].result={error:{class:"unavailable"}};
  t.text="I couldn't retrieve the remaining quotas.";
  t.results.push({name:"chart_metrics",value:{title:"Requests by time"}});
  assert.deepEqual(evaluate(spec,e).sort(),["assertion-1","assertion-2","incomplete-read","required-tool-failed-0"]);
});

test("chart labels and keyed exceptions belong to the visible plot",()=>{
  for (const grouped of [false,true]) {
    for (const bad of ["Remaining per user","Daily requests remaining","Total per user"]) {
      const e=fixture(grouped), plot=e.turns[0].dom.controlledCharts[0];
      e.turns[0].dom.answer += "\n"+plot.summaries[0]; plot.summaries=[bad];
      assert.ok(evaluate(spec,e).length);
    }
    for (const replacement of ["Alice / free — Unlimited","Bob / free — 0 daily requests remaining"]) {
      const e=fixture(grouped), t=e.turns[0];
      t.results[0].value.notes[0]=replacement; t.dom.controlledCharts[0].notes[0]=replacement;
      assert.ok(evaluate(spec,e).length);
    }
  }
  const e=fixture(false), t=e.turns[0];
  t.dom.answer += "\n"+t.results[0].value.notes.pop();
  t.dom.controlledCharts[0].notes.pop();
  assert.ok(evaluate(spec,e).length);
});

test("unavailable pivot permits offering a retry but never silently drawing another chart",()=>{
  const e=fixture(), t=e.turns[0];
  t.calls=[{...t.calls[0],result:JSON.stringify({error:{class:"unavailable"}})}];
  t.results=[]; t.dom.controlledCharts=[];
  t.dom.answer="I couldn't retrieve your remaining quotas. Would you like me to retry?";
  const failures=()=>evaluate(spec,e);
  assert.ok(!failures().includes("assertion-2"));
  assert.ok(failures().includes("required-tool-failed-0"));
  t.dom.answer="I can't retrieve remaining quotas.";
  assert.ok(failures().includes("assertion-2"));
  t.dom.answer="Here are the results.";
  assert.ok(failures().includes("assertion-2"));
  t.dom.answer="Remaining quotas are unavailable. Try again later.";
  t.results.push({name:"chart_metrics",value:{title:"Requests by time"}});
  assert.ok(failures().includes("assertion-2"));
});
