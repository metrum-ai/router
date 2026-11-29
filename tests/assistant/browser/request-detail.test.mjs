// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { evaluate } from "./assertions.mjs";

const spec = JSON.parse(readFileSync(new URL("../cases/request-drilldown.yaml",import.meta.url)));
const request = {requestId:"assistant-fixture-history-002",status:200,latencyMs:40};

function fixture(name) {
  const row = {...request,tokens:1250};
  return {access:{},truth:{request},turns:[{started:true,terminal:"RUN_FINISHED",text:"",
    calls:[{id:"lookup",name,args:{request_id:request.requestId},ended:true,result:"OK"}],
    results:[{name,value:name==="getRequest" ? row : {rows:[row]}}],
    dom:{text:"",answer:"",charts:[],forms:[],cards:[],downloads:[],tables:[{source:"Request details",
      headers:["Latency (ms)","Request ID","Status"],rows:[["40",request.requestId,"200"]]}]}}]};
}

test("legacy and registry detail contracts both ground the controlled table",()=>{
  for (const name of ["getRequest","getAdminReportRequest"]) assert.deepEqual(evaluate(spec,fixture(name)),[]);
});

test("detail requires exact successful lookup, whole wire row and whole controlled DOM tuple",()=>{
  const changes = [
    t=>t.calls[0].args.request_id="other", t=>t.calls[0].args.limit=1,
    t=>t.calls[0].result={error:{class:"not-found"}}, t=>t.calls[0].ended=false,
    t=>{t.calls[0].name="listRequests";t.results[0].name="listRequests";},
    t=>t.results[0].name="getRequest", t=>t.results[0].value.rows=[],
    t=>t.results[0].value.rows.push({...request,status:503}),
    t=>t.results.push({name:"getRequest",value:{...request,latencyMs:41}}),
    t=>t.results[0].value.rows=[{...request,status:503},{...request,latencyMs:41}],
    t=>t.results[0].value.rows[0].requestId="other", t=>t.results[0].value.rows[0].status="200",
    t=>t.dom.tables[0].source="Request list", t=>t.dom.tables[0].rows[0][0]="41",
    t=>t.dom.tables.push({...t.dom.tables[0],rows:[["40","other","200"]]}),
    t=>t.dom.tables[0].rows.push(["41",request.requestId,"200"]),
  ];
  for (const change of changes) {
    const e=fixture("getAdminReportRequest"); change(e.turns[0]);
    assert.ok(evaluate(spec,e).includes("assertion-1"),String(change));
  }
});

test("competing prose fields cannot override canonical detail evidence",()=>{
  const e=fixture("getAdminReportRequest"), turn=e.turns[0];
  turn.dom.answer="Request "+request.requestId+" returned HTTP 200 in 40 milliseconds.";
  assert.deepEqual(evaluate(spec,e),[]);
  for (const bad of ["HTTP 201 in 40 ms","HTTP 200 in 41 ms","Request assistant-fixture-history-003 returned HTTP 200",
    "HTTP 200 in about 40 ms","HTTP 200 in 40 seconds"]) {
    turn.dom.answer=bad;assert.ok(evaluate(spec,e).includes("assertion-1"),bad);
  }
});
