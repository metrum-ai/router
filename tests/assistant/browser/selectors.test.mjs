// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import test from "node:test";

function assertion(id, index, truth, result, table, charts = []) {
  const spec = JSON.parse(readFileSync(new URL("../cases/" + id + ".yaml", import.meta.url)));
  const turn = {results: [result], dom: {tables: [table], charts}};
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
