// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import test from "node:test";
import {evaluate} from "./assertions.mjs";
import {summarize} from "./evidence.mjs";

const load=path=>JSON.parse(readFileSync(path));
const spec=load(new URL("../cases/provider-tokens.yaml",import.meta.url));
const paths=process.env.PROVIDER_TOKEN_RECORDINGS?.split("\n") ??
  [new URL("./fixtures/provider-token-bars.json",import.meta.url)];
for(const [index,path] of paths.entries()) test("provider token recording "+index+" and counterexamples",()=>{
  const d=load(path);
  const evidence={...d,turns:d.streams.map((s,i)=>({...summarize(s.events),dom:d.rendered[i]}))};
  const run=e=>evaluate(spec,e);
  if (evidence.turns[0].calls[0].args.step==="1h") {
    assert.deepEqual(run(evidence),["assertion-1"]);
    // Swapping the timestamps of two unequal points within one provider keeps its total.
    const modified=structuredClone(evidence), t=modified.turns[0];
    const rows=t.results[0].value.rows;
    const a=rows[0], b=rows.find(r=>r.provider===a.provider && r.tokens!==a.tokens);
    const x=a.bucket,y=b.bucket;
    for(const row of [...rows,...t.results[1].value.rows]) {
      if(row.provider===a.provider) row.bucket=row.bucket===x?y:row.bucket===y?x:row.bucket;
    }
    for(const table of [...t.dom.tables,...t.dom.controlledCharts[0].tables])
      for(const row of table.rows) if(row[1]===a.provider) row[0]=row[0]===x?y:row[0]===y?x:row[0];
    assert.deepEqual(run(modified),["assertion-1"]);
    return;
  }
  assert.deepEqual(run(evidence),[]);
  for(const mutate of [
    (t,w)=>{w.series[2].points[0].y++;}, (t,w)=>{w.series[2].points.at(-1).y=12;},
    t=>{t.calls[0].args.since="7d";}, t=>{t.calls[1].args.source_tool_call_id="other";},
    t=>{t.calls[0].result={error:"forbidden"};}, t=>{t.results[0].value.rows.pop();},
    t=>{t.results[1].value.rows[0].tokens++;}, t=>{t.dom.controlledCharts[0].plotted=false;},
    t=>{t.dom.controlledCharts[0].tables[0].rows[0][1]="8,000";},
    t=>{t.dom.controlledCharts[0].tables[0].headers[1]="Output Tokens";},
    t=>{t.dom.answer+=" mock: 20,000 tokens";}, t=>{t.dom.answer+=" Input tokens only.";},
  ]) {
    const bad=structuredClone(evidence);
    mutate(bad.turns[0],bad.truth.chart);
    assert.ok(run(bad).length,mutate.toString());
  }
});
