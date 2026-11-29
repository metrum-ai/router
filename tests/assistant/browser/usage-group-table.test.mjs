// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import test from "node:test";
import {evaluate} from "./assertions.mjs";
import {summarize} from "./evidence.mjs";

const spec=JSON.parse(readFileSync(new URL("../cases/requests-by-model-group.yaml",import.meta.url)));
const paths=process.env.GROUP_RECORDINGS?.split("\n") ?? [new URL("./fixtures/group-requests.json",import.meta.url)];
for(const [index,path] of paths.entries()) test("recorded group table and negative controls "+index,()=>{
  const record=JSON.parse(readFileSync(path));
  const make=()=>({...record,turns:record.streams.map((s,i)=>({...summarize(s.events),dom:structuredClone(record.rendered[i])}))});
  assert.deepEqual(evaluate(spec,make()),[]);
  for(const mutate of [
    t=>{t.calls[0].args.since="168h";}, t=>{t.calls[0].args.group_by="provider";},
    t=>{t.calls[1].args.source_tool_call_id="unrelated";}, t=>{t.calls[0].result={error:"denied"};},
    t=>{t.results[0].value.rows[0].requests++;}, t=>{t.results[1].value.rows[0].requests++;},
    t=>{t.dom.controlledCharts[0].tables[0].rows.pop();}, t=>{t.dom.controlledCharts=[];},
    t=>{t.dom.tables[0].rows[0][1]="10,000";}, t=>{t.dom.tables[0].rows.reverse();t.dom.tables[0].rows[0]=t.dom.tables[0].rows[1];},
    t=>{t.dom.tables[0].headers[1]="Tokens";}, t=>{t.dom.answer+=" There were 99 other requests.";},
  ]) {
    const e=structuredClone(make());
    mutate(e.turns[0]);
    assert.ok(evaluate(spec,e).length,mutate.toString());
  }
});

test("Markdown alone cannot substitute for a host table; every host measurement is bound",()=>{
  const record=JSON.parse(readFileSync(new URL("./fixtures/group-requests.json",import.meta.url)));
  const turn={...summarize(record.streams[0].events),dom:record.rendered[0]};
  turn.calls.splice(1); turn.results.splice(1);
  turn.dom.controlledCharts=[];
  turn.dom.tables=turn.dom.tables.filter(t=>t.source==="assistant-answer");
  const run=()=>evaluate(spec,{...record,turns:[turn]});
  assert.ok(run().length);
  const table={source:"Usage by model group",headers:["Model group","Requests","Errors","Tokens","Spend (USD)"],
    rows:turn.results[0].value.rows.map(r=>[r.modelGroup,r.requests,r.errors,r.tokens,r.spendUsd].map(String))};
  turn.dom.tables.push(table);
  assert.deepEqual(run(),[]);
  for (const col of [0,1,2,3,4]) {
    const old=table.rows[0][col];table.rows[0][col]="incorrect";
    assert.ok(run().length);table.rows[0][col]=old;
  }
  turn.dom.tables[0].rows[0][1]="0";assert.ok(run().length);
});

test("bind narrative counts to named groups and verify abbreviated UTC dates",()=>{
  const record=JSON.parse(readFileSync(new URL("./fixtures/group-requests.json",import.meta.url)));
  const turn={...summarize(record.streams[0].events),dom:record.rendered[0]};
  const v=turn.results[0].value;
  v.from="2026-11-28T12:03:04Z";v.to="2026-11-29T12:03:04Z";
  const [[key,count],[other,second]]=record.truth.groups;
  const caption=(a,b,date)=>"In the last 24 hours ("+date+" UTC), the "+key+" group had "+a+" requests and "+other+" had "+b+". The table shows all model groups returned.";
  const check=text=>{turn.dom.answer=text;return evaluate(spec,{...record,turns:[turn]}).length===0;};
  assert.ok(check(caption(count,second,"Nov 28–29, 2026")));
  assert.equal(check(caption(second,count,"Nov 28–29, 2026")),false);
  assert.equal(check(caption(count,second,"Nov 27–29, 2026")),false);
  assert.equal(check(caption(count,second+".9","Nov 28–29, 2026")),false);
});
