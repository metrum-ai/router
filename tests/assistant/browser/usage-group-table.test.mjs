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
