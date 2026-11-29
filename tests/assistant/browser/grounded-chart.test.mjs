// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import test from "node:test";
import { groundedChart } from "./grounded-chart.mjs";

const rule={turn:1,source:"getCallerQuotaPivot",oracle:"active",kinds:["bar"],
  encoding:{x:"callerKey",y:"dailyRequestLimit"}};
const value={kind:"bar",title:"Daily requests",...rule.encoding,columns:[
  {key:"callerKey",label:"Key"},{key:"dailyRequestLimit",label:"Limit"}],
  rows:[{callerKey:"near-limit",dailyRequestLimit:100}]};
const read={name:rule.source,id:"fresh",result:"OK"};
const render={name:"render_chart",result:"OK",args:{source_tool_call_id:"fresh",kind:"bar",...rule.encoding}};
const plot={title:value.title,kind:"bar",plotted:true,tables:[{headers:["Key","Limit"],rows:[["near-limit","100"]]}]};
const turn={calls:[read,render],results:[{name:"render_chart",value}],dom:{controlledCharts:[plot]}};
const baseline={turns:[{calls:[{...read,id:"previous"}]},turn],truth:{active:[["near-limit",100]]}};
const passes=e=>groundedChart(rule,e,c=>c.result!=="OK");
test("refinement binds a fresh successful read, independent values and exact visible data",()=>{
  assert.ok(passes(baseline));
  for (const mutate of [
    t=>t.calls[1].args.source_tool_call_id="previous", t=>t.calls.reverse(),
    t=>t.calls[0].result="forbidden", t=>t.results[0].value.rows[0].dailyRequestLimit=101,
    t=>t.dom.controlledCharts[0].tables[0].rows.push(["disabled","100"]),
    t=>t.dom.controlledCharts[0].plotted=false, t=>t.dom.controlledCharts[0].kind="line",
  ]) {
    const e=structuredClone(baseline);
    mutate(e.turns[1]);
    assert.equal(passes(e),false);
  }
});

test("catalog tuples distinguish swapped prices and same-named models on different providers", async()=>{
  const {catalogRows}=await import("./grounded-chart.mjs");
  const rows=[["primary","demo",2,8],["backup","demo",1,4]];
  const rule={oracle:"rows",columns:[["provider"],["model"],["input"],["output"]]};
  const table={headers:["Provider","Model","Input","Output"],rows:rows.map(row=>row.map(String))};
  const e={truth:{rows},turns:[{dom:{tables:[table]}}]};
  assert.ok(catalogRows(rule,e));
  table.rows[0].splice(2,2,"8","2");
  assert.equal(catalogRows(rule,e),false);
});

test("refined chart order must be descending on screen and in the tool result",()=>{
  const e=structuredClone(baseline), t=e.turns[1];
  const ruleDesc={...rule,descending:true};
  t.calls[1].args.sort="desc";
  t.results[0].value.rows.push({callerKey:"exhausted",dailyRequestLimit:50});
  e.truth.active.push(["exhausted",50]);
  const table=t.dom.controlledCharts[0].tables[0];
  table.rows.push(["exhausted","50"]);
  assert.ok(groundedChart(ruleDesc,e,()=>false));
  table.rows.reverse();
  assert.equal(groundedChart(ruleDesc,e,()=>false),false);
});
