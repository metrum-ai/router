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

test("captions, repeated counts and auxiliary fields agree with the scoped read",()=>{
  const record=JSON.parse(readFileSync(new URL("./fixtures/group-requests.json",import.meta.url)));
  const turn={...summarize(record.streams[0].events),dom:record.rendered[0]};
  const run=()=>evaluate(spec,{...record,turns:[turn]});
  const source=turn.results[0].value;
  const base=turn.dom.answer;
  const [[a,na],[b,nb]]=record.truth.groups;
  const sentence=a+": "+na+"; "+b+" — "+nb+".";
  turn.dom.answer=base+"\n"+sentence;
  assert.deepEqual(run(),[]);
  for(const invalid of [a+": "+nb+"; "+b+" — "+na+".", a+": "+na+".25", "extra: 0", "not "+sentence]) {
    turn.dom.answer=base+"\n"+invalid;
    assert.ok(run().length,invalid);
  }
  turn.dom.answer=base+" (Jan 1–2, 1990 UTC)";
  assert.ok(run().length);
  turn.dom.answer=base;
  source.rows[0].inputTokens=-1;
  assert.ok(run().length);
  delete source.rows[0].inputTokens;
  source.population="requests_with_provider";
  assert.ok(run().length);
  source.population="all_requests";
  source.scope={kind:"domain",project:"other"};
  assert.ok(run().length);
});

test("population captions bind both UTC endpoints and the global all-request source",()=>{
  const record=JSON.parse(readFileSync(new URL("./fixtures/group-requests.json",import.meta.url)));
  const turn={...summarize(record.streams[0].events),dom:structuredClone(record.rendered[0])};
  turn.calls.splice(1); turn.results.splice(1);
  turn.dom.controlledCharts=[];
  turn.dom.tables=turn.dom.tables.filter(t=>t.source==="assistant-answer");
  const source=turn.results[0].value;
  source.scope={kind:"global"}; source.population="all_requests";
  source.from="2026-11-28T23:28:56.595865953Z"; source.to="2026-11-29T23:28:56.595865953Z";
  const host={source:"Usage by model group",headers:["Model group","Requests","Errors","Tokens","Spend (USD)"],
    rows:source.rows.map(r=>[r.modelGroup,r.requests,r.errors,r.tokens,r.spendUsd].map(String))};
  turn.dom.tables.push(host);
  const run=()=>evaluate(spec,{...record,turns:[turn]});
  const markdown=turn.dom.tables[0];
  const text=[markdown.headers.map(h=>h.toUpperCase()),...markdown.rows].map(r=>r.join("\t")).join("\n");
  const range="2026-11-28 23:28:56–2026-11-29 23:28:56 UTC";
  const caption="Last 24 hours ("+range+"), all requests in the global scope.";
  for (const line of [caption,caption.replaceAll(":56","").replace(" in the global scope","")]) {
    turn.dom.answer=text+"\n\n"+line; assert.deepEqual(run(),[]);
  }
  for (const line of [caption.replace("28 23:28","28 23:29"),caption.replace("29 23:28:56","29 23:28:55"),
    caption.replace(" UTC"," PST"),caption.replace("global","tenant"),caption.replace("all requests","all successful requests"),
    caption+" Excludes failed requests."]) {
    turn.dom.answer=text+"\n\n"+line; assert.ok(run().length,line);
  }
  turn.dom.answer=text+"\n\n"+caption;
  for (const [field,invalid] of [["population",undefined],["population","requests_with_provider"],["scope",undefined],
    ["scope",{kind:"domain",project:"demo",environment:"prod"}],["scope",{kind:"global",project:"demo"}]]) {
    const old=source[field]; source[field]=invalid; assert.ok(run().length); source[field]=old;
  }
  host.rows[0][2]="999";assert.ok(run().length);turn.dom.tables.pop();assert.ok(run().length);
});
