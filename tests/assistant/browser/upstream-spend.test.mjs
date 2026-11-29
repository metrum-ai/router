// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import test from "node:test";
import {evaluate} from "./assertions.mjs";
import {summarize} from "./evidence.mjs";
const load=p=>JSON.parse(readFileSync(p));
const spec=load(new URL("../cases/spend-by-provider.yaml",import.meta.url));
const paths=process.env.SPEND_RECORDINGS?.split("\n") ?? [new URL("./fixtures/upstream-spend.json",import.meta.url)];
for (const [index,path] of paths.entries()) test("recorded spend and independent corruptions "+index,()=>{
  const data=load(path), evidence={...data,turns:data.streams.map((s,i)=>({...summarize(s.events),dom:data.rendered[i]}))};
  const turn=evidence.turns[0];
  const run=e=>evaluate(spec,e);
  const reject=mutate=>{
    const e=structuredClone(evidence);
    mutate(e.turns[0],e.truth.costs);
    assert.ok(run(e).length,mutate.toString());
  };
  if (turn.calls[0].args.group_by==="provider_model") {
    assert.ok(run(evidence).length);
    reject(t=>{t.calls[0].args.group_by="provider_upstream_model";});
    return;
  }
  assert.deepEqual(run(evidence),[]);
  if (turn.calls[0].name!=="getUsageBreakdown") {
    if (turn.dom.answer.includes("not included")) {
      reject(t=>{t.dom.answer=t.dom.answer.replace("unknown / unknown","mock / demo-large");});
      reject(t=>{t.dom.answer=t.dom.answer.replace("$0.000000 in reported","$0.000001 in reported");});
    }
    return;
  }
  for (const mutation of [
    t=>{t.calls[0].args.since="7d";}, t=>{t.calls[0].args.group_by="provider_model_group";},
    t=>{t.calls[0].result={error:"forbidden"};}, t=>{t.results[0].value.step="1h";},
    t=>{t.results[0].value.rows.pop();}, t=>{t.results[0].value.rows[0].spendUsd+=1e-9;},
    t=>{t.results[0].value.rows[0].modelGroup="analysis";}, t=>{t.results[0].value.rows[0].upstreamModel="analysis";},
    t=>{t.results[0].value.rows[0].provider="ambiguous/provider";},
    t=>{t.dom.tables[0].rows.pop();}, t=>{t.dom.tables[0].rows[0]=t.dom.tables[0].rows[1];},
    t=>{t.dom.tables[0].headers[1]="Model group";}, t=>{t.dom.tables[0].headers[2]="Total cost (EUR)";},
    t=>{t.dom.tables[0].rows[0][2]="$0.016";}, t=>{t.dom.tables[0].rows[0][2]="$0.0160000000000000001";},
    t=>{t.dom.answer+=" The total was $99.000000.";}, (t,w)=>{w.find(([id])=>id==="unknown/unknown")[1]=0.001;},
  ]) reject(mutation);
  if (turn.calls.length===2) {
    reject(t=>{t.calls[1].args.source_tool_call_id="other";});
    reject(t=>{t.results[1].value.rows[0].upstreamModel="summary";});
    reject(t=>{t.dom.controlledCharts[0].tables[0].rows[0][1]="0.015";});
  }
});

test("interval endpoints and decimal precision must match the source and displayed table",()=>{
  const data=load(new URL("./fixtures/upstream-spend.json",import.meta.url));
  const turn={...summarize(data.streams[0].events),dom:data.rendered[0]};
  const evidence={...data,turns:[turn]}, value=turn.results[0].value;
  const time=s=>new Date(s).toISOString().replace("T"," ").slice(0,19);
  const base=turn.dom.answer;
  const check=clause=>{turn.dom.answer=base+"\n\n"+clause;return evaluate(spec,evidence).length===0;};
  const population=evidence.truth.costs.filter(([,amount])=>amount>0).length;
  assert.ok(check(population+" provider/model combinations incurred spend."));
  assert.equal(check((population+1)+" provider/model combinations incurred spend."),false);
  assert.equal(check(population+" provider/model combinations incurred spend. The total was $99."),false);
  assert.ok(check("Scope: the rolling 24-hour window ending "+time(value.to)+" UTC."));
  assert.equal(check("Scope: the rolling 24-hour window ending "+time(value.from)+" UTC."),false);
  assert.equal(check(time(value.to)+" UTC to "+time(value.from)+" UTC"),false);
  assert.ok(check("The source reports costs to three decimal places; the values above are padded to six decimal places."));
  assert.equal(check("The source reports costs to six decimal places."),false);
  assert.equal(check("The values above are padded to three decimal places."),false);
  // Keep the requested answer table; omit the optional supplemental plot.
  turn.calls=turn.calls.slice(0,1);
  turn.results=turn.results.slice(0,1);
  turn.dom.controlledCharts=[];
  turn.dom.tables=turn.dom.tables.filter(t=>t.source==="assistant-answer");
  const zero=structuredClone(value.rows[0]);
  zero.provider="zero-provider";
  zero.spendUsd=0;
  value.rows.push(zero);
  evidence.truth.costs.push([zero.provider+"/"+zero.upstreamModel,0]);
  assert.ok(check(population+" provider/model combinations incurred spend."));
  assert.equal(check("All "+population+" provider/model combinations incurred spend."),false);
});

test("population and exact fractional range claims require matching source metadata",()=>{
  const data=load(new URL("./fixtures/upstream-spend.json",import.meta.url));
  const turn={...summarize(data.streams[0].events),dom:data.rendered[0]};
  const evidence={...data,turns:[turn]}, value=turn.results[0].value;
  value.from="2026-11-28T10:03:02.111222333Z";
  value.to="2026-11-29T10:03:02.111222333Z";
  value.population="requests_with_provider_and_upstream_model";
  const table=turn.dom.tables.find(t=>t.source==="assistant-answer");
  const block=[table.headers.map(h=>h.toUpperCase()),...table.rows].map(row=>row.join("\t")).join("\n");
  turn.dom.answer="Assistant:\nProvider/model spend over the last 24 hours (UTC), 2026-11-28 10:03:02.111222333–2026-11-29 10:03:02.111222333:\n"+block+"\nThis covers requests with a recorded provider and upstream model.";
  assert.deepEqual(evaluate(spec,evidence),[]);
  for(const mutate of [
    t=>{t.dom.answer=t.dom.answer.replace("111222333–","111222334–");},
    t=>{t.dom.answer=t.dom.answer.replace("333:","332:");},
    t=>{t.dom.answer=t.dom.answer.replace("(UTC)","(PST)");},
    t=>{t.dom.answer=t.dom.answer.replace("and upstream model","or upstream model");},
    t=>{delete t.results[0].value.population;},
    t=>{t.results[0].value.population="all_requests";},
    t=>{t.dom.tables.find(table=>table.source==="assistant-answer").rows[0][2]="$100.000000";},
  ]) {
    const bad=structuredClone(evidence);
    mutate(bad.turns[0]);
    assert.ok(evaluate(spec,bad).length,mutate.toString());
  }
});
