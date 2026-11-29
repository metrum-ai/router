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
  ["bars","hourly"].map(kind=>new URL("./fixtures/provider-token-"+kind+".json",import.meta.url));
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

test("native provider preset binds the read, interval, axes and visible points",()=>{
  const d=load(new URL("./fixtures/provider-token-native.json",import.meta.url));
  const turn={...summarize(d.streams[0].events),dom:d.rendered[0]};
  const run=t=>evaluate(spec,{...d,turns:[t]});
  assert.deepEqual(run(turn),[]);
  const explicit=structuredClone(turn);
  explicit.calls[0].args.group_by="provider";
  assert.deepEqual(run(explicit),[]);
  for(const [reason,mutate] of Object.entries({
    "time axis":(_,c)=>{c.x_axis.type="time";},
    "wrong categories":(_,c)=>{c.x_axis.label="Caller";},
    "logarithmic scale":(_,c)=>{c.y_axis.type="logarithmic";},
    "wrong unit":(_,c)=>{c.y_axis.unit="requests";},
    "invalid date":(_,c)=>{c.from="invalid";},
    "short interval":(_,c)=>{c.from=c.to;},
    "future interval":(_,c)=>{c.generated_at=c.from;},
    "stale interval":(_,c)=>{c.generated_at="2027-01-01T00:00:00Z";},
    "time grouping":t=>{t.calls[0].args.group_by="time";},
    "overridden end":t=>{t.calls[0].args.to="2020-01-01T00:00:00Z";},
    "filtered population":(_,c)=>{c.filters={provider:"one"};},
    "missing filter evidence":(_,c)=>{delete c.filters;},
    "changed point":(_,c)=>{c.series[0].points[0].y++;},
    "missing plot":t=>{t.dom.charts=[];},
    "changed visible point":t=>{t.dom.tables[0].rows[0][2]="999";},
    "failed read":t=>{t.calls[0].result={error:"forbidden"};},
    "unfinished read":t=>{t.calls[0].ended=false;},
  })) {
    const t=structuredClone(turn);
    mutate(t,t.results[0].value);
    assert.ok(run(t).length,reason);
  }
});
