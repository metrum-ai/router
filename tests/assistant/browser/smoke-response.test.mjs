// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import test from "node:test";
import {summarize} from "./evidence.mjs";
import {completeVisibleReply, nativeHourlyRequests} from "./smoke-response.mjs";

test("a final answer must close and its complete content must be visible",()=>{
  const id={messageId:"answer"};
  const events=[{type:"RUN_STARTED"},{type:"TEXT_MESSAGE_START",role:"assistant",...id},
    {type:"TEXT_MESSAGE_CONTENT",delta:"**Requests** rose from 1 to 9.",...id},
    {type:"TEXT_MESSAGE_END",...id},{type:"RUN_FINISHED"}];
  const check=(wire,answer)=>completeVisibleReply({...summarize(wire),dom:{answer}});
  assert.ok(check(events,"Assistant: Requests rose from 1 to 9."));
  assert.equal(check(events,"Assistant: Requests rose from 1"),false);
  assert.equal(check(events,""),false);
  assert.equal(check(events.filter(e=>e.type!=="TEXT_MESSAGE_END"),"Requests rose from 1 to 9."),false);
  assert.equal(check([...events.slice(0,-1),{type:"TOOL_CALL_START",toolCallName:"read",toolCallId:"id"},events.at(-1)],"Requests rose from 1 to 9."),false);
});

test("reject non-hourly axes, filters and out-of-range or fractional request counts",()=>{
  const chart={chart_id:"requests",x_axis:{type:"time",unit:"UTC hour"},from:"2026-01-01T00:00Z",to:"2026-01-02T00:00Z"};
  const turn={calls:[{name:"chart_metrics",args:{}}],results:[{name:"chart_metrics",value:chart}]};
  const point={x:chart.from,y:0},oracle={series:[{name:"Requests",unit:"count",points:[point]}]};
  assert.ok(nativeHourlyRequests(turn,oracle));
  for(const patch of [{y:0.5},{y:-1},{x:"2025-12-31T23:00Z"},{x:"2026-01-01T00:01Z"}]){
    assert.equal(nativeHourlyRequests(turn,{series:[{...oracle.series[0],points:[{...point,...patch}]}]}),false);
  }
  for(const patch of [{filters:{provider:"one"}},{to:chart.from},{x_axis:{type:"time",unit:"day"}}]){
    assert.equal(nativeHourlyRequests({...turn,results:[{name:"chart_metrics",value:{...chart,...patch}}]},oracle),false);
  }
});

import {otherMetricsOffer} from "./smoke-response.mjs";
test("offer names alternatives on one line and does not merely list series",()=>{
  assert.ok(otherMetricsOffer("Here are hourly requests.\nI can also chart latency or spend."));
  for (const text of ["Requests, successes and errors.","I can chart requests.\nLatency.",
    "I cannot chart latency or spend.","Here are hourly requests."]) assert.equal(otherMetricsOffer(text),false);
});

import {readFileSync} from "node:fs";
import {evaluate} from "./assertions.mjs";
test("default smoke requires a plotted chart now and a single-turn visible alternative",()=>{
  const spec=JSON.parse(readFileSync(new URL("../cases/unspecified-chart.yaml",import.meta.url)));
  const answer="Hourly requests are shown. I can also chart latency.";
  const point={x:"2026-01-01T08:00:00Z",y:2};
  const chart={chart_id:"requests",from:"2026-01-01T00:00:00Z",to:"2026-01-02T00:00:00Z",
    x_axis:{type:"time",unit:"UTC hour"},y_axis:{unit:"count"},series:[{name:"Requests",unit:"count",points:[point]}]};
  const evidence={access:{},truth:{chart:{chart_id:"requests",unit:"count",series:chart.series}},turns:[
    {started:true,terminal:"RUN_FINISHED",completeReply:answer,text:answer,activityCount:0,
      calls:[{name:"chart_metrics",args:{metric:"requests"},ended:true,result:"OK"}],
      results:[{name:"chart_metrics",value:chart}],dom:{answer,text:answer,forms:[],downloads:[],cards:[],alerts:[],charts:["requests"],
        otherVisuals:1,controlledCharts:[],tables:[{source:"Chart result",headers:["Series","Bucket","Value"],
          rows:[["Requests",point.x,"2"]]}]}}]};
  assert.deepEqual(evaluate(spec,evidence),[]);
  const implicit=structuredClone(evidence);
  implicit.turns[0].calls[0].args={since:"24h",step:"1h"};
  assert.deepEqual(evaluate(spec,implicit),[]);
  for(const mutate of [t=>t.dom.charts=[],t=>t.dom.tables[0].rows[0][2]="3",
    t=>t.dom.tables[0].rows=[], t=>t.results[0].value.series[0].points=[],
    t=>t.results[0].value.series[0].points[0].y=7,t=>t.results[0].value.chart_id="errors",
    t=>t.calls[0].args.step="1d",t=>t.calls[0].args.since="7d",
    t=>t.dom.answer="Hourly requests are shown.",t=>t.completeReply="",
    t=>t.calls[0].args.metric="tokens",t=>t.terminal="RUN_ERROR",
    t=>{t.dom.answer=t.completeReply="The request chart is ready.";}]){
    const changed=structuredClone(implicit);
    mutate(changed.turns[0]);
    assert.ok(evaluate(spec,changed).length);
  }
});

test("upstream reasoning rejects explicit truncation despite complete catalog rows and RUN_FINISHED",()=>{
  const spec=JSON.parse(readFileSync(new URL("../cases/upstream-reasoning.yaml",import.meta.url)));
  const rows=[["mock","demo-large","openai",true,"opt_in","effort_enum"]];
  const table={source:"list Model Catalog",headers:["provider","model","dialect","reasoning","mode","control"],
    rows:rows.map(row=>row.map(String))};
  const run=(reply,extra="")=>evaluate(spec,{truth:{rows},access:{},turns:[{
    started:true,terminal:"RUN_FINISHED",completeReply:reply,text:reply,
    calls:[{name:"listModelCatalog",args:{},ended:true,result:"OK"}],results:[],
    dom:{text:reply+extra,answer:reply,alerts:[],tables:[table],charts:[],cards:[],forms:[],downloads:[]}
  }]});
  const answer="The catalog shows opt-in reasoning for demo-large.";
  assert.deepEqual(run(answer),[]);
  assert.deepEqual(run(answer+"\nAnswer truncated."),["assertion-3"]);
  assert.deepEqual(run(answer,"\nAnswer truncated"),["assertion-3"]);
});

test("GFM headings match Chromium uppercase styling; identifiers, numbers and body case remain exact",async t=>{
  const {createRequire}=await import("node:module");
  const fromWeb=createRequire(new URL("../../../internal/router/admindist/web/package.json",import.meta.url));
  const browser=await fromWeb("playwright").chromium.launch();
  t.after(()=>browser.close());
  const page=await browser.newPage();
  await page.setContent('<style>thead th{text-transform:uppercase}</style><article>Assistant: <table><thead><tr><th>Model</th><th>Effort</th></tr></thead><tbody><tr><td>Model-X</td><td>0.12</td></tr></tbody></table></article>');
  const completeReply="| Model | Effort |\n|---|---|\n| Model-X | 0.12 |";
  const check=async()=>completeVisibleReply({terminal:"RUN_FINISHED",completeReply,dom:{answer:await page.locator("article").innerText()}});
  assert.ok(await check());
  for(const [selector,bad,original] of [["td:first-child","model-x","Model-X"],["td:last-child","0.21","0.12"],
    ["th:last-child","Limit","Effort"],["td:last-child","","0.12"]]){
    const cell=page.locator(selector);
    await cell.evaluate((el,text)=>el.textContent=text,bad);
    assert.equal(await check(),false);
    await cell.evaluate((el,text)=>el.textContent=text,original);
  }
});

test("nested list starts a visible block while inline content stays contiguous",()=>{
  for (const marker of ["-","1."]) {
    const reply="- Routes:\n  "+marker+" **east**/v2: weight 3\n  "+(marker==="-"?"-":"2.")+" west/v1: weight 1\n- End.";
    const accepts=answer=>completeVisibleReply({terminal:"RUN_FINISHED",completeReply:reply,dom:{answer}});
    const shown="Routes: east/v2: weight 3 west/v1: weight 1 End.";
    assert.ok(accepts(shown));
    for (const wrong of [shown.replace(": east",":east"),shown.replace("east/v2","east /v2"),
      shown.replace("weight 3","weight 1"),shown.replace("west/v1: weight 1 ",""),shown.slice(0,-2)]) {
      assert.equal(accepts(wrong),false);
    }
  }
});
