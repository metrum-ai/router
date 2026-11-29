// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import test from "node:test";

function assertion(id, index, truth, result, table, charts = []) {
  const spec = JSON.parse(readFileSync(new URL("../cases/" + id + ".yaml", import.meta.url)));
  const source = {"admin-clients-disabled":"Admin clients and credentials","caller-groups":"Caller API keys",
    "hourly-cost":"Chart result","requests-by-model-group":"Report summary"}[id];
  const turn = {results: [result], dom: {tables: [{source,...table}], charts}};
  return JSON.parse(execFileSync("jq", ["-c", spec.assertions[index].select], {
    input: JSON.stringify({truth, turns: [turn]}), encoding: "utf8",
  }));
}

test("disabled status belongs to the matching client", () => {
  const truth = {rows: [["a", "disabled"]]};
  const result = {name: "listAdminClients", value: {rows: [{kind:"client", id:"a", status:"disabled"}]}};
  const check = rows => assertion("admin-clients-disabled", 1, truth, result, {headers:["Status","ID"], rows});
  assert.equal(check([["disabled","a"]]), true);
  assert.equal(check([["active","a"],["disabled","b"]]), false);
});

test("model group and request count come from their respective columns", () => {
  const groups = [["analysis",1234],["summary",2]];
  const result = {name:"getAdminReportSummary",value:{byGroup:groups.map(([key,requests])=>({key,requests}))}};
  const check = rows => assertion("requests-by-model-group", 1, {groups}, result,
    {headers:["Tokens","Requests","Model group"], rows});
  assert.equal(check([["0","1,234","analysis"],["9","2","summary"]]), true);
  assert.equal(check([["1,234","0","analysis"],["9","2","summary"]]), false);
});

test("chart values retain precision, bucket identity and multiplicity", () => {
  const chart = {chart_id:"cost",series:[{name:"Spend",points:[{x:"a",y:1234.0004},{x:"b",y:0.0004}]}]};
  const check = rows => assertion("hourly-cost", 2, {chart}, {}, {headers:["Series","Bucket","Value"],rows}, ["cost"]);
  const a = ["Spend","a","1,234.0004"], b = ["Spend","b","0.0004"];
  assert.equal(check([b,a]), true);
  for (const rows of [[a], [a,a], [a,["Spend","b","0"]], [a,["Spend","b","0.000401"]], [b,["Spend","a","12,34.0004"]]]) {
    assert.equal(check(rows), false);
  }
});

test("allowed groups retain caller identity and preserve the empty set", () => {
  const truth = {rows:[["a","x, y"],["b",""]]};
  const result = {name:"listCallers",value:{rows:[{id:"a",groups:"y, x"},{id:"b",groups:""}]}};
  const check = rows => assertion("caller-groups",1,truth,result,{headers:["Groups","ID"],rows});
  assert.equal(check([["-","b"],["y, x","a"]]),true);
  for (const rows of [[["y, x","a"]],[["x","a"],["-","b"]],[["-","a"],["y, x","b"]]]) {
    assert.equal(check(rows),false);
  }
});

test("cache rates require true zero, mixed measurements, gaps and exact visible points", () => {
  const id = "cache-hit-rate";
  const buckets = [{x:"a",hits:0,misses:2},{x:"b",hits:1,misses:3},{x:"c",hits:0,misses:0}];
  const points = [{x:"a",y:0},{x:"b",y:25}];
  const chart = {chart_id:"cache_hit_rate",unit:"percent",series:[{name:"Hit rate",unit:"percent",points}]};
  const table = {source:"Chart result",headers:["Series","Bucket","Value"],
    rows:[["Hit rate","a","0"],["Hit rate","b","25"]]};
  const check = (seriesPoints, counts=buckets) => assertion(id,3,{cache:{buckets:counts,
    chart:{...chart,series:[{...chart.series[0],points:seriesPoints}]}}}, {}, table);
  assert.equal(check(points),true);
  for (const bad of [[points[1]], [...points,{x:"c",y:0}], [...points,{x:"c",y:-1}],
    [points[0],{x:"b",y:101}], [points[0],{x:"b",y:20}], [points[0],points[0]]])
    assert.equal(check(bad),false);
  assert.equal(check(points,buckets.map(b => ({...b,hits:0}))),false);
  const render = rows => assertion(id,2,{cache:{chart}}, {}, {...table,rows},["cache_hit_rate"]);
  assert.equal(render(table.rows),true);
  assert.equal(render([["Hit rate","a","0"],["Hit rate","b","24.99"]]),false);
  assert.equal(render([["Hit rate","b","25"]]),false);
});

test("throughput matches all four independently measured series and their hourly bounds", () => {
  const rates = {"Upstream output":[25000,31250],"Upstream total":[125000,156250],
    "Downstream output":[50000,62500],"Downstream total":[250000,312500]};
  const buckets = ["a","b","c"].map((x,i) => Object.fromEntries([["x",x],
    ...Object.entries(rates).map(([name,values]) => [name,values[i] ?? -1])]));
  const series = Object.entries(rates).map(([name,values]) => ({name,unit:"tokens_per_sec",
    points:values.map((y,i)=>({x:buckets[i].x,y}))}));
  const chart = {chart_id:"throughput",unit:"tokens_per_sec",series};
  const check = series => assertion("hourly-throughput",3,{throughput:{chart:{...chart,series},buckets}},{},{});
  assert.equal(check(series),true);
  for (const corrupt of [
    s=>s.pop(), s=>s[1].points.reverse().forEach((p,i)=>p.x=buckets[i].x),
    s=>s[0].points.push({x:"c",y:-1}), s=>s[2].points[0].y=0,
    s=>s[0].points[0].y=31251, s=>s[0].points=s[2].points,
  ]) {
    const changed = structuredClone(series);
    corrupt(changed);
    assert.equal(check(changed),false);
  }
  const rows = series.flatMap(s=>s.points.map(p=>[s.name,p.x,p.y.toLocaleString("en-US")]));
  const render = rows => assertion("hourly-throughput",2,{throughput:{chart}},{},
    {source:"Chart result",headers:["Series","Bucket","Value"],rows},["throughput"]);
  assert.equal(render(rows),true);
  assert.equal(render(rows.slice(1)),false);
  rows[0][2]="25,000.01";
  assert.equal(render(rows),false);
});
