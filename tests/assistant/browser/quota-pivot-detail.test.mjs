// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import test from "node:test";
import {quotaPivotDetail} from "./quota-pivot-detail.mjs";

const policy={source:"key",scope:"reader",quota:{day:{requests:40},month:{requests:7000},lifetime_tokens:100000},
  origins:{"day.requests":{source:"key",scope:"reader"},"month.requests":{source:"project_default",scope:"ops"},
    lifetime_tokens:{source:"global_default",scope:"global"}}};
const spec={caller:"reader",expected:{source:"key",scope:"reader",unlimited:false,
  limits:{"day.requests":[40,"key","reader"],"month.requests":[7000,"project_default","ops"]}}};
const sample={calls:[{name:"getCallerQuotaPivot",ended:true,result:"OK",args:{}}],results:[{name:"getCallerQuotaPivot",value:{rows:[
  {callerKey:"reader",user:"user",unlimited:false,dailyRequestLimit:40,remainingRequests:2,source:"key",scope:"reader",
    bounds:[{dimension:"month.requests",amount:7000,unit:"requests",source:"project_default",scope:"ops"},
      {dimension:"lifetime_tokens",amount:100000,unit:"tokens",source:"global_default",scope:"global"}]}]}}],
  dom:{answer:"For reader: the daily request limit is 40, from the key. The monthly request limit is 7,000, from the ops project default.",
    tables:[{source:"Caller quotas by user",headers:["User","Caller key","Daily request limit","Remaining requests","Other effective limits","Quota source","Quota scope"],
      rows:[["user","reader","40","2","Monthly 7,000 requests (project_default, ops); Lifetime 100,000 tokens (global_default, global)","key","reader"]]}]}};

test("quota pivot detail binds the caller, each finite cap, its origin and the visible answer",()=>{
  assert.ok(quotaPivotDetail(sample,spec,policy));
  for (const mutate of [
    (row)=>{row.bounds[0].source="key";},
    (row)=>{row.bounds[1].scope="ops";},
    (row)=>{row.bounds=row.bounds.slice(1);}, // lifetime-only substitute for monthly requests
    (row)=>{row.bounds=row.bounds.slice(0,1);},
    (row)=>{row.unlimited=true;},
    (row,t)=>{t.results[0].value.rows.push(row);},
    (row,t)=>{t.dom.tables[0].rows[0][4]="Lifetime 100,000 tokens (global_default, global)";},
    (row,t)=>{t.dom.tables[0].rows[0][4]=t.dom.tables[0].rows[0][4].replace("ops","reader");},
    (row,t)=>{t.dom.answer=t.dom.answer.replace("ops project default","key");},
    (row,t)=>{t.dom.answer+=" Monthly request limit: 8,000.";},
    (row,t)=>{t.calls[0].result="forbidden";},
    (row,t)=>{t.calls[0].args={scope:"other"};},
    (row,t)=>{t.dom.tables[0].rows[0][1]="other";},
  ]) {
    const t=structuredClone(sample); mutate(t.results[0].value.rows[0],t);
    assert.equal(quotaPivotDetail(t,spec,policy),false,String(mutate));
  }
  const lifetimeOnly=structuredClone(policy);
  delete lifetimeOnly.quota.month;
  delete lifetimeOnly.origins["month.requests"];
  assert.equal(quotaPivotDetail(sample,spec,lifetimeOnly),false);
});
