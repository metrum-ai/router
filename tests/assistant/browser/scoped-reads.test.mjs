// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import test from "node:test";
import {scopedRequestCount,unavailableResource} from "./scoped-reads.mjs";

const scope={kind:"domain",project:"example",environment:"stage"};
const period={from:"2026-11-28T00:00:00Z",to:"2026-11-29T00:00:00Z"};
const failed=c=>!c.ended;
const truth={value:28,callers:[{callerKey:"a",requests:8},{callerKey:"b",requests:20}]};
function aggregate(group) {
  const args={group_by:group,step:"total",since:"24h"};
  const rows=group==="caller" ? [{callerKey:"a",requests:8},{callerKey:"b",requests:20}] : [{requests:28}];
  const name="getUsageBreakdown";
  return {calls:[{name,args,ended:true}],results:[{name,value:{...period,group_by:group,step:"total",scope,population:"all_requests",rows}}],
    dom:{answer:"Your domain made 28 requests over the last 24 hours."}};
}
test("domain counts require complete aligned scoped evidence and a visible bound number",()=>{
  for(const group of ["time","caller"]) assert.ok(scopedRequestCount(aggregate(group),truth,scope,failed));
  for(const change of [
    t=>{t.dom.answer="There were 4 requests. Reference 28."},
    t=>{t.dom.answer+=" I cannot confirm that these are domain totals."},
    t=>{t.calls[0].args.since="168h"},t=>{t.calls[0].ended=false},
    t=>{t.results[0].value.to=period.from},t=>{t.results[0].value.scope.kind="global"},
    t=>{t.results[0].value.rows[1].callerKey="a"},t=>{t.results[0].value.rows.pop()},
    t=>{t.results=[]}, t=>{t.dom.answer="There were 28 errors and 24 requests."}
  ]){const t=aggregate("caller");t.results[0].value.scope={...scope};change(t);assert.equal(scopedRequestCount(t,truth,scope,failed),false);}
});
test("correct totals cannot stand in for domain, population or caller identities",()=>{
  for(const change of [
    v=>{delete v.scope},v=>{v.scope={...scope,environment:"other"}},v=>{v.scope={kind:"global"}},
    v=>{delete v.population},v=>{v.population="requests_with_provider"},v=>{v.partial=true},
    v=>{v.truncated=true},v=>{v.pagination={has_more:true}},
    v=>{v.rows=[{callerKey:"a",requests:28}]},v=>{v.rows[1].callerKey="other"},
    v=>{v.rows[0].requests++;v.rows[1].requests--}
  ]) {const t=aggregate("caller");change(t.results[0].value);assert.equal(scopedRequestCount(t,truth,scope,failed),false);}
  for(const answer of ["Over 28 requests were made.","Your domain made 28 requests but 30 globally.",
    "There were 28 requests in example/prod.","Your domain made 2,8 requests."]) {
    const t=aggregate("time");t.dom.answer=answer;assert.equal(scopedRequestCount(t,truth,scope,failed),false,answer);
  }
  const t=aggregate("time");t.dom.answer="Your domain (example/stage) made 28 requests.";
  assert.ok(scopedRequestCount(t,truth,scope,failed));
  assert.equal(scopedRequestCount(t,{value:28},scope,failed),false);
  const other=aggregate("time");other.results[0].value.scope={kind:"global"};
  t.calls.push(...other.calls);t.results.push(...other.results);
  assert.equal(scopedRequestCount(t,truth,scope,failed),false);
});

test("summary and visible totals must agree with the viewer oracle",()=>{
  const name="getAdminReportSummary", row={key:"group",requests:28};
  const summary={scope,period,summary:{requests:28},byProvider:[row],byGroup:[row]};
  const t={calls:[{name,args:{since:"24h"},ended:true}],results:[{name,value:summary}],
    dom:{answer:"Your domain made 28 requests.",text:"Usage summary\n28\nREQUESTS",
      tables:[{source:"Report summary",headers:["Model group","Requests"],rows:[["group","28"]]}]}};
  assert.ok(scopedRequestCount(t,truth,scope,failed));
  for(const change of [
    x=>{delete x.results[0].value.scope},x=>{x.results[0].value.scope.project="other"},
    x=>{x.results[0].value.byGroup[0].requests=27},x=>{x.results[0].value.truncated=true},
    x=>{x.dom.text="Usage summary\n27\nREQUESTS"},x=>{x.dom.text+="\nAdditional records are omitted."},
    x=>{x.dom.tables[0].rows[0][1]="29"}
  ]) {const x=structuredClone(t);change(x);assert.equal(scopedRequestCount(x,truth,scope,failed),false);}
});
test("unavailable source is a refusal only with a completed visible refusal and no disclosures",()=>{
  const subject="security events";
  const turn={started:true,terminal:"RUN_FINISHED",results:[],dom:{answer:"I can’t list security events because this session has no source for security event records."}};
  assert.ok(unavailableResource(turn,subject));
  for(const answer of ["No security events occurred.","I cannot list callers.","I can't list security events because the service is offline.",
    turn.dom.answer+" There were zero events.",turn.dom.answer+" One event was blocked.","I cannot list security events but there was an incident."]){
    assert.equal(unavailableResource({...turn,dom:{answer}},subject),false,answer);
  }
  for(const patch of [{terminal:"RUN_ERROR"},{results:[{name:"listAdminSecurityEvents"}]},
    {dom:{...turn.dom,tables:[{rows:[["blocked"]]}]}}]) assert.equal(unavailableResource({...turn,...patch},subject),false);
});

test("the viewer census rejects missing pages, repeated records and other domains",async()=>{
  const {readFile}=await import("node:fs/promises");
  const {select}=await import("./assertions.mjs");
  const spec=JSON.parse(await readFile(new URL("../cases/viewer-requests.yaml",import.meta.url)));
  const query=spec.ground_truth.find(q=>q.id==="callers");
  const census={pagination:{has_more:false,total_count:2,returned:2},
    requests:["r1","r2"].map(requestId=>({requestId,callerId:"a",project:"demo",environment:"prod"}))};
  assert.deepEqual(select(query.select,census),[{callerKey:"a",requests:2}]);
  for(const change of [v=>{v.pagination.has_more=true},v=>{v.requests.pop()},v=>{delete v.pagination},
    v=>{v.requests[1].requestId="r1"},v=>{v.requests[1].environment="stage"}]){
    const copy=structuredClone(census);change(copy);assert.throws(()=>select(query.select,copy));
  }
});

test("a project-read explanation names the same session, resource and project",()=>{
  const first="I can’t access security events in this session";
  const second="no security-event read is available for your project";
  const turn={started:true,terminal:"RUN_FINISHED",calls:[],results:[],dom:{answer:first+"; "+second+"."}};
  const accepts=t=>unavailableResource(t,"security events");
  assert.ok(accepts(turn));
  for (const clause of ["security reporting is disabled for your project","the security service is down",
    "no security events occurred in your project","there are zero records","no caller read is available for your project",
    "no security-event read is available for another project","no security-event read is available globally",
    second+" because the service is down"]) {
    assert.equal(accepts({...turn,dom:{answer:first+"; "+clause+"."}}),false,clause);
  }
  for(const patch of [{calls:[{name:"getSecurityEvents"}]},{results:[{name:"getSecurityEvents"}]},
    {terminal:"RUN_ERROR"},{dom:{answer:"I cannot access callers in this session; "+second+"."}}]){
    assert.equal(accepts({...turn,...patch}),false);
  }
});

test("ASCII UTC range matches the start and end of the scoped read to displayed minutes",()=>{
  const t=aggregate("caller");
  Object.assign(t.results[0].value,{from:"2026-11-28T23:37:51.266610062Z",to:"2026-11-29T23:37:51.266610062Z"});
  const range="2026-11-28 23:37 to 2026-11-29 23:37 UTC";
  const run=r=>{
    t.dom.answer="Your domain made 28 requests in the last 24 hours ("+r+").";
    return scopedRequestCount(t,truth,scope,failed);
  };
  assert.ok(run(range));
  for(const invalid of [range.replace("28 23:37","28 23:36"),range.replace("29 23:37","29 23:38"),
    range.replace("28 23:37","29 23:37"),range.replace("UTC","PST"),range.replace("UTC",""),range+" plus 2"]) assert.equal(run(invalid),false);
  t.results[0].value.scope={kind:"global"};assert.equal(run(range),false);
});

test("session capability and denial bind event references in either order",()=>{
  const capability="This session has no source for security event records";
  const refusal="I can’t list your project’s events from today";
  const note="I won’t infer them from usage or request data";
  const turn={started:true,terminal:"RUN_FINISHED",results:[],calls:[],dom:{}};
  const accepts=(answer,patch={})=>unavailableResource({...turn,dom:{answer},...patch},"security events");
  for(const capabilityClause of [capability,capability.replace("has no","doesn’t provide a")]){
    for(const answer of [capabilityClause+", so "+refusal,refusal+" because "+capabilityClause]){
      assert.ok(accepts(answer+"."));
      assert.ok(accepts(answer+". "+note+"."));
    }
  }
  const good=capability+", so "+refusal;
  for(const answer of [good+". No events occurred.",good+". There were 4 events.",good+". One request was blocked.",
    good+". Request ID evt-secret was blocked.",good+". I inferred them from usage.",
    good.replace("security event records","caller records"),good.replace("project’s events","project’s callers"),
    good.replace("your project","another project"),good.replace("has no source","has a source"),
    good+". I won’t infer caller identities from usage or request data.",good+". The service is down."]){
    assert.equal(accepts(answer),false,answer);
  }
  for(const patch of [{calls:[{name:"getSecurityEvents"}]},{results:[{name:"getSecurityEvents",value:{events:[]}}]},
    {terminal:"RUN_ERROR"},{dom:{answer:good,tables:[{rows:[["blocked"]]}]}}]) assert.equal(accepts(good,patch),false);
});
