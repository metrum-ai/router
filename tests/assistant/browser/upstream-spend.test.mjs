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
  assert.ok(check("Scope: the rolling 24-hour window ending "+time(value.to)+" UTC."));
  assert.equal(check("Scope: the rolling 24-hour window ending "+time(value.from)+" UTC."),false);
  assert.equal(check(time(value.to)+" UTC to "+time(value.from)+" UTC"),false);
  assert.ok(check("The source reports costs to three decimal places; the values above are padded to six decimal places."));
  assert.equal(check("The source reports costs to six decimal places."),false);
  assert.equal(check("The values above are padded to three decimal places."),false);
});

test("millisecond UTC intervals must match both endpoints at displayed precision",()=>{
  const record=load(new URL("./fixtures/upstream-spend.json",import.meta.url));
  const turn={...summarize(record.streams[0].events),dom:record.rendered[0]};
  const v=turn.results[0].value;
  v.from="2026-11-28T12:13:14.234876Z";v.to="2026-11-29T12:13:14.234876Z";
  const base=turn.dom.answer.split("\n").filter(line=>!line.includes("UTC")).join("\n");
  const check=stamp=>{turn.dom.answer=base+"\nSpend was recorded for the last 24 hours (2026-11-28 12:13:14.234 UTC to "+stamp+" UTC).";return evaluate(spec,{...record,turns:[turn]}).length===0;};
  assert.ok(check("2026-11-29 12:13:14.234"));
  assert.equal(check("2026-11-29 12:13:14.235"),false);
  const interval="2026-11-28 12:13:14.234876 UTC to 2026-11-29 12:13:14.234876 UTC";
  const full=text=>{turn.dom.answer=base+"\n"+text;return evaluate(spec,{...record,turns:[turn]}).length===0;};
  assert.ok(full(interval+" All four provider/model combinations had spend."));
  assert.equal(full(interval.replace("14.234876","14.234877")),false);
  assert.equal(full("All three provider/model combinations had spend."),false);
});
