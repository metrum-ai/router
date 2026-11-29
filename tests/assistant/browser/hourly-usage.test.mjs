// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { evaluate } from "./assertions.mjs";

for (const [id,metric,field,title,unit,name] of [
  ["hourly-cost","cost","spendUsd","Hourly spend (USD) — past 24 hours","usd","Cost"],
  ["requests-hourly","requests","requests","Hourly requests — last day","count","Requests"],
]) {
  test(id+" reconciles source, render and visible series with the independent oracle",()=>{
    const spec = JSON.parse(readFileSync(new URL("../cases/"+id+".yaml",import.meta.url)));
    const from = "2026-01-01T00:00:00Z", to = "2026-01-02T00:00:00Z";
    const points = Array.from({length:24},(_,i)=>({
      x:new Date(Date.parse(from)+3600000*i).toISOString(), y:metric==="cost" ? (i+1)*0.000125 : i+1}));
    const rows = points.map(({x,y})=>({bucket:x,[field]:y}));
    const source = {group_by:"time",step:"1h",from,to,rows};
    const chart = {kind:"line",title,x:"bucket",y:field,columns:["bucket",field].map(key=>({key,label:key})),rows:structuredClone(rows)};
    const table = {source:title,headers:["bucket",field],rows:points.map(({x,y})=>[x,String(y)])};
    const plot = {title,kind:"line",plotted:true,summaries:[],notes:[],tables:[table]};
    const calls = [{name:"getUsageBreakdown",id:"src",args:{since:"24h",group_by:"time",step:"1h"}},
      {name:"render_chart",id:"plot",args:{kind:"line",title,x:"bucket",y:field,source_tool_call_id:"src"}}]
      .map(call=>({...call,ended:true,result:"OK"}));
    const baseline = {access:{},truth:{chart:{chart_id:metric,unit,series:[{name,unit,points}]}},
      turns:[{text:"",started:true,terminal:"RUN_FINISHED",activityCount:0,calls,
        results:[{name:calls[0].name,value:source},{name:calls[1].name,value:chart}],
        dom:{text:"",answer:"",cards:[],forms:[],downloads:[],charts:[],controlledCharts:[plot],otherVisuals:0,tables:[table]}}]};
    assert.deepEqual(evaluate(spec,baseline),[]);
    const identity = structuredClone(baseline);
    const [turn] = identity.turns;
    const caption = metric==="cost" ? "Hourly spend (USD), past 24 hours" : "Requests by hour (last 24h, UTC)";
    Object.assign(turn.calls[1].args,{title:caption,aggregate:"sum",sort:"asc"});
    turn.results[1].value.title = turn.dom.controlledCharts[0].title = turn.dom.tables[0].source = caption;
    assert.deepEqual(evaluate(spec,identity),[]);
    if (metric==="requests") {
      const fullOracle = structuredClone(identity);
      for (const name of ["Successes","Errors"]) {
        fullOracle.truth.chart.series.push({name,unit,points:points.map(({x})=>({x,y:0}))});
      }
      assert.ok(evaluate(spec,fullOracle).includes("assertion-1"));
    }
    const sparse = structuredClone(identity);
    const sparseTurn = sparse.turns[0];
    sparse.truth.chart.series[0].points.shift();
    sparseTurn.results[0].value.rows.shift();
    sparseTurn.results[1].value.rows.shift();
    sparseTurn.dom.tables[0].rows.shift();
    assert.deepEqual(evaluate(spec,sparse),[]);
    sparseTurn.dom.tables[0].rows.shift();
    assert.ok(evaluate(spec,sparse).length);
    const reordered = structuredClone(identity);
    reordered.turns[0].results[1].value.rows.reverse();
    reordered.turns[0].dom.tables[0].rows.reverse();
    assert.ok(evaluate(spec,reordered).length);
    turn.results[0].value.rows.push(turn.results[0].value.rows[0]);
    assert.ok(evaluate(spec,identity).length);
    for (const mutate of [
      t=>t.calls[1].args.aggregate="count", t=>t.calls[1].args.filters=[],

      t=>t.calls[0].args.since="7d",t=>t.calls[0].args.provider="subset",t=>t.calls[0].result="error",
      t=>t.calls[1].args.source_tool_call_id="older",t=>t.calls.reverse(),t=>t.results[0].value.to=from,
      t=>t.calls[1].args.y="errors",t=>t.results[1].value.x="provider",t=>t.results[1].value.series="provider",
      t=>t.results[1].value.columns[1].label="EUR",t=>t.results[0].value.rows[0][field]+=0.000001,
      t=>t.results[1].value.rows.pop(),t=>t.dom.controlledCharts.push(plot),t=>t.dom.otherVisuals++,
      t=>t.dom.controlledCharts[0].plotted=false,t=>t.dom.controlledCharts[0].tables=[],
      t=>t.dom.tables[0].headers.reverse(),t=>t.dom.tables[0].rows.reverse(),
      t=>t.dom.tables[0].rows[1]=t.dom.tables[0].rows[0],t=>t.dom.tables[0].rows[1][1]="0",
      t=>t.dom.tables[0].rows[0][1]+="1",t=>t.dom.tables[0].rows.push(["extra","7"]),
      t=>{const wrong="Hourly spend (EUR) — past 7 days";t.calls[1].args.title=wrong;
        t.results[1].value.title=wrong;t.dom.controlledCharts[0].title=wrong;t.dom.tables[0].source=wrong;},
    ]) {
      const changed=structuredClone(baseline);
      mutate(changed.turns[0]);
      assert.ok(evaluate(spec,changed).length,String(mutate));
    }
  });
}
