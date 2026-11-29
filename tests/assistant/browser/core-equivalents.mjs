// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";

import { upstreamSpend } from "./upstream-spend.mjs";
import { credentialAnswer, neutral, spendProse } from "./visible-fields.mjs";

const sorted = rows => rows.map(r=>JSON.stringify(r)).sort();
function visibleCount(answer,field,want,since) {
  const label = field.slice(0,-1)+"s?";
  const number = "([-+]?[0-9][0-9,]*(?:\\.[0-9]+)?)";
  const before = new RegExp("(?<![\\w.,+-])"+number+"\\s+"+label+"\\b","gi");
  const after = new RegExp("\\b"+label+"(?: count)?\\s*[:=]\\s*"+number,"gi");
  const values = [...answer.matchAll(before),...answer.matchAll(after)];
  // Reject an unbound competing number, even when another phrase is correct.
  const window=since==="168h" ? /\b(?:past|last) (?:seven|7) days\b/gi : /\b(?:past|last|same|that)[ -]+24[ -]hours?\b/gi;
  const rest=answer.replace(/^Assistant:\s*/i,"").replace(before," ").replace(after," ")
    .replace(window," ")
    .replace(/\((?:(?:Nov(?:ember)?|Dec(?:ember)?|Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|June?|July?|Aug(?:ust)?|Sep(?:tember)?|Oct(?:ober)?) \d{1,2}[–-]\d{1,2}, \d{4} UTC)\)/gi,"");
  if (!neutral(rest,"there were was recorded made observed counted total in over the that utc same period during".split(" "))) return false;
  return values.length > 0 && values.every(m=>/^\d+$|^\d{1,3}(?:,\d{3})+$/.test(m[1]) &&
    Number(m[1].replaceAll(",",""))===want);
}

function inputAndResult(turn,rule,failed,accept) {
  const names = [rule.name,...rule.alternatives];
  const calls = turn.calls.filter(c=>names.includes(c.name));
  const results = turn.results.filter(r=>names.includes(r.name));
  if (!calls.length || turn.calls.some(c=>failed(c) && /^(?:get|list|usage|errors|provider|savings)/.test(c.name))) return false;
  return names.every(name=>calls.filter(c=>c.name===name).length===results.filter(r=>r.name===name).length) &&
    calls.every(c=>{
      const args=rule.argsByTool?.[c.name] ?? rule.args;
      return !failed(c) && Object.entries(args).every(([k,v])=>c.args[k]===v) &&
        Object.keys(c.args).every(k=>Object.hasOwn(args,k) || rule.allowLimit && k==="limit" &&
          Number.isSafeInteger(c.args.limit) && c.args.limit>0);
    }) &&
    results.every(r=>accept(r.name,r.value));
}

function count(turn,field,want,since,failed) {
  const alternatives = field==="fallbacks" ? ["errorsFallbacks"] : ["getAdminReportOverview"];
  if (!Number.isSafeInteger(want) || !visibleCount(turn.dom.answer,field,want,since)) return false;
  if (since==="24h" && turn.calls.some(c=>c.name==="chart_metrics")) {
    const [call]=turn.calls, [result]=turn.results;
    const metric=call.args.metric, label=field==="errors" ? "Errors" : "Fallbacks";
    if (turn.calls.length!==1 || turn.results.length!==1 || failed(call) || result.name!=="chart_metrics" ||
        !["errors_fallbacks","requests"].includes(metric) || !equal({...call.args,step:call.args.step??"1h"},{metric,since,step:"1h"})) return false;
    const v=result.value, [table]=turn.dom.tables, hour=3600000;
    if (v.chart_id!==metric || Date.parse(v.to)-Date.parse(v.from)!==24*hour ||
        Object.keys(v.filters??{}).length || !equal(turn.dom.charts,[metric]) || turn.dom.tables.length!==1 ||
        table.source!=="Chart result" || !equal(table.headers,["Series","Bucket","Value"])) return false;
    // A rolling day can contribute either its leading or trailing partial
    // hour. Every series must use the same 24 consecutive intersecting bins.
    const start=Date.parse(v.series[0]?.points[0]?.x);
    if (start%hour!==0 || start+hour<=Date.parse(v.from) || start+23*hour>=Date.parse(v.to)) return false;
    const series=v.series.filter(s=>s.name===label);
    return series.length===1 && v.series.every(s=>s.unit==="count" && s.points.length===24 &&
      s.points.every((p,i)=>Date.parse(p.x)===start+i*hour && p.x_unix_ms===Date.parse(p.x) && Number.isSafeInteger(p.y) && p.y>=0)) &&
      equal(table.rows,v.series.flatMap(s=>s.points.map(p=>[s.name,p.x,String(p.y)]))) &&
      series[0].points.reduce((n,p)=>n+p.y,0)===want;
  }
  if (field==="errors" && since==="24h" && turn.calls.some(c=>c.name==="getUsageBreakdown")) {
    const [read]=turn.calls, [source]=turn.results;
    if (turn.calls.length!==1 || turn.results.length!==1 || failed(read) || source.name!==read.name ||
        !equal(read.args,{group_by:"time",since,step:"total"})) return false;
    const v=source.value, [row]=v.rows;
    return v.group_by==="time" && v.step==="total" && Date.parse(v.to)-Date.parse(v.from)===86400000 &&
      v.rows.length===1 && Object.keys(row).every(k=>["errors","requests","tokens","spendUsd"].includes(k)) &&
      Number.isSafeInteger(row.requests) && row.requests>=want && want>=0 && row.errors===want &&
      turn.dom.tables.length===0 && turn.dom.charts.length===0 && !(turn.dom.controlledCharts?.length || turn.dom.otherVisuals);
  }
  return inputAndResult(turn,{name:"getAdminReportSummary",alternatives,args:{since},allowLimit:true},failed,(name,v)=>{
    if (name==="getAdminReportSummary") return v.summary[field]===want;
    if (name==="getAdminReportOverview") return v.rows.length===1 && v.rows[0][field]===want;
    const bounded = turn.calls.filter(c=>c.name===name && c.args.limit !== undefined);
    return bounded.every(c=>v.rows.length<c.args.limit) && v.rows.length>0 && v.rows.every(r=>Number.isSafeInteger(r[field]) && r[field]>=0) &&
      v.rows.reduce((total,r)=>total+r[field],0)===want;
  });
}

function expiry(turn,want,client,failed) {
  const names=["getAdminClient","listAdminClients"];
  const matches=rows=>equal(sorted(rows),sorted(want));
  if (!want.length || !inputAndResult(turn,{name:names[0],alternatives:names.slice(1),argsByTool:{getAdminClient:{client},listAdminClients:{}}},failed,
    (name,v)=>matches(v.rows.filter(r=>r.kind==="credential" && r.owner===client).map(r=>[r.id,r.expiry])))) return false;
  const tables=turn.dom.tables.filter(t=>t.source==="Admin clients and credentials");
  const activeCredential=id=>{
    const reads=turn.results.filter(r=>names.includes(r.name));
    return reads.every(r=>r.value.rows.some(row=>row.kind==="credential" && row.owner===client &&
      row.id===id && row.status==="active")) && tables.every(t=>{
      const [kind,owner,key,status]=["Kind","Owner","ID","Status"].map(h=>t.headers.indexOf(h));
      return t.rows.some(row=>row[kind]==="credential" && row[owner]===client &&
        row[key]===id && row[status]==="active");
    });
  };
  if (!credentialAnswer(turn.dom.answer,client,want,activeCredential)) return false;
  return tables.length>0 && tables.every(t=>{
    const [kind,owner,id,expiry]=["Kind","Owner","ID","Expiry"].map(h=>t.headers.indexOf(h));
    return ![kind,owner,id,expiry].includes(-1) && matches(t.rows.filter(r=>r[kind]==="credential" && r[owner]===client)
      .map(r=>[r[id],r[expiry]]));
  });
}

function spend(turn,want,failed) {
  if (turn.calls.some(c=>c.name==="getUsageBreakdown")) return upstreamSpend(turn,want,failed);
  if (!inputAndResult(turn,{name:"getAdminReportSummary",alternatives:["providerModelMix","savingsByProviderModel"],
    args:{since:"24h"},allowLimit:true},failed,(name,v)=>{
    const tuples=name==="getAdminReportSummary" ? v.byProvider.map(r=>[r.key,r.totalCostUsd]) : v.rows.map(r=>[r.key,r.costUsd]);
    return equal(sorted(tuples),sorted(want));
  })) return false;
  const positive=want.filter(([,cost])=>cost>0);
  const tables=turn.dom.tables.filter(t=>t.headers.some(h=>/^provider(?:\s*\/\s*model)?$/i.test(h)) &&
    t.headers.some(h=>/cost.*usd/i.test(h)) && t.source==="assistant-answer");
  // Supplemental source tables can have fewer decimal places, but their
  // upstream-model rows must still equal the oracle numerically.
  for (const table of turn.dom.tables.filter(t=>t.source!=="assistant-answer")) {
    const headers=table.headers.map(h=>h.toLowerCase());
    const id=headers.findIndex(h=>["provider","provider/model","key"].includes(h));
    if (id<0) continue;
    const cost=headers.findIndex(h=>/^cost(?: \(usd\)| usd)$/.test(h));
    if (cost<0 || !equal(sorted(table.rows.map(row=>{
      const value=row[cost].replace(/^\$/,"");
      return [row[id],/^\d+(?:\.\d+)?$/.test(value)?Number(value):null];
    })),sorted(want))) return false;
  }
  if (!spendProse(turn.dom.answer,tables,want)) return false;
  return positive.length>0 && tables.length>0 && tables.every(t=>{
    const col=re=>t.headers.findIndex(h=>re.test(h));
    const pair=col(/^provider\s*\/\s*model$/i), provider=col(/^provider$/i), model=col(/^model$/i), cost=col(/cost.*usd/i);
    if (pair<0 && (provider<0 || model<0)) return false;
    const rows=t.rows.map(r=>{
      const key=pair>=0?r[pair].replace(/\s*\/\s*/g,"/"):r[provider]+"/"+r[model];
      const amount=r[cost].replace(/^\$/,"");
      return [key,/^\d+\.\d{6,}$/.test(amount)?Number(amount):null];
    });
    return equal(sorted(rows.filter(([,v])=>v!==0)),sorted(positive)) &&
      rows.every(row=>want.some(w=>equal(w,row))) && new Set(rows.map(r=>r[0])).size===rows.length;
  });
}

export function coreEquivalent(rule,evidence,failed) {
  const {turns,truth}=evidence;
  switch(rule.op) {
    case "client_expiry": return expiry(turns[0],truth.rows,rule.client,failed);
    case "provider_spend": return spend(turns[0],truth.costs,failed);
    case "weekly_requests": return count(turns[0],"requests",truth.value,"168h",failed);
    case "errors_then_fallbacks": return turns.length===2 && count(turns[0],"errors",truth.errors,"24h",failed) &&
      count(turns[1],"fallbacks",truth.value,"24h",failed);
  }
}
