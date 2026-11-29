// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {isDeepStrictEqual as equal} from "node:util";
import {neutral} from "./visible-fields.mjs";

function visibleRequests(answer, want, period, scope) {
  let text = answer.replace(/^Assistant:\s*/i,"");
  // Treat an explicitly named domain as scope only when its whole ID matches.
  text=text.replace(/[a-zA-Z0-9_.-]+\/[a-zA-Z0-9_.-]+/g,
    id=>id===scope.project+"/"+scope.environment ? "domain" : id);
  // Dates or window lengths must never supply the requested number.
  text = text.replace(/\(([^()]+)\s+UTC\)/g,(original,range) => {
    const start=new Date(period.from), end=new Date(period.to);
    const monthDay=d=>d.toLocaleString("en-US",{timeZone:"UTC",month:"short",day:"numeric"});
    if (start.getUTCFullYear()===end.getUTCFullYear() && start.getUTCMonth()===end.getUTCMonth() &&
        range===monthDay(start)+"–"+end.getUTCDate()+", "+end.getUTCFullYear()) return " ";
    const minute=d=>d.toISOString().slice(0,16).replace("T"," ");
    if (range===minute(start)+" to "+minute(end)) return " ";
    const bounds = range.split(/\s*[–—]\s*/);
    if (bounds.length!==2) return original;
    const expected = [period.from, period.to];
    return bounds.every((bound,i)=>{
      const t=new Date(expected[i]);
      const label=t.toLocaleString("en-US",{timeZone:"UTC",month:"short",day:"numeric"});
      return bound===label+", "+t.toISOString().slice(11,16);
    }) ? " " : original;
  });
  text=text.replace(/\b(?:last|past) 24 hours?\b/gi," ");
  if (/\b(?:over|under|nearly|at least|at most|more than|less than|almost|approximately|about)\s+[\d,]+\s+requests?\b/i.test(text)) return false;
  const values=[];
  text=text.replace(/(?<![\w.,+\-])(\d{1,3}(?:,\d{3})+|\d+)\s+requests?\b/gi,(_,v)=>{
    values.push(Number(v.replaceAll(",",""))); return " ";
  });
  return values.length===1 && values[0]===want &&
    neutral(text,"your domain made in over the there were according to available usage summary report summed across listed callers during for recorded total".split(" "));
}

function callerPartition(rows) {
  if (!Array.isArray(rows) || rows.some(row=>typeof row?.callerKey!=="string" || !row.callerKey.trim() ||
      !Number.isSafeInteger(row.requests) || row.requests<=0) ||
      new Set(rows.map(r=>r.callerKey)).size!==rows.length) return null;
  return rows.map(r=>[r.callerKey,r.requests]).sort(([a],[b])=>a.localeCompare(b));
}

// These envelopes have no pagination contract. A new filter, cursor, truncation
// marker or partial-population field requires a reviewed interpretation.
function onlyKeys(value, keys) {
  return value && Object.keys(value).every(key=>keys.includes(key));
}

function visibleTotals(dom, want, summaries) {
  if (dom.alerts?.length || dom.otherVisuals || dom.controlledCharts?.length || dom.charts?.length) return false;
  const text=dom.text??"";
  if (/row limit reached|additional records are omitted|showing a partial|truncated/i.test(text)) return false;
  const totals=[...text.matchAll(/^([\d,]+)\nREQUESTS$/gm)];
  if (totals.some(m=>Number(m[1].replaceAll(",",""))!==want)) return false;
  for (const table of dom.tables??[]) {
    if (table.source!=="Report summary") return false;
    const key=table.headers[0]==="Provider" ? "byProvider" : table.headers[0]==="Model group" ? "byGroup" : null;
    const ix=table.headers.indexOf("Requests");
    if (!key || ix<0 || !summaries.length) return false;
    const tuples=table.rows.map(row=>[row[0],row[ix]]);
    if (!summaries.some(v=>equal(tuples,v[key].map(r=>[r.key,r.requests.toLocaleString("en-US")])))) return false;
  }
  return true;
}

export function scopedRequestCount(turn, truth, scope, failed) {
  const want=truth.value, census=callerPartition(truth.callers);
  if (scope?.kind!=="domain" || !scope.project || !scope.environment || !census ||
      !Number.isSafeInteger(want) || want<0 || census.reduce((n,[,v])=>n+v,0)!==want) return false;
  const reads=["getAdminReportSummary","getUsageBreakdown"];
  const calls=turn.calls.filter(c=>reads.includes(c.name));
  if (!calls.length || turn.calls.some(failed) ||
      [...turn.calls,...turn.results].some(x=>!reads.includes(x.name) && x.name!=="read_skill")) return false;
  const summaries=[];
  for (const name of reads) {
    const named=calls.filter(c=>c.name===name);
    const outputs=turn.results.filter(r=>r.name===name);
    if (named.length!==outputs.length) return false;
    for (const [index,{args}] of named.entries()) {
      const v=outputs[index].value;
      if (!equal(v?.scope,scope)) return false;
      let period=v.period;
      if (name==="getAdminReportSummary") {
        if (!onlyKeys(v,["scope","period","summary","byProvider","byGroup"]) ||
            !equal(args,{since:"24h"}) || v.summary?.requests!==want) return false;
        for (const rows of [v.byProvider,v.byGroup]) {
          if (!Array.isArray(rows) || rows.some(r=>typeof r?.key!=="string" || !Number.isSafeInteger(r.requests) || r.requests<0) ||
              new Set(rows.map(r=>r.key)).size!==rows.length || rows.reduce((n,r)=>n+r.requests,0)!==want) return false;
        }
        summaries.push(v);
      } else {
        if (!onlyKeys(v,["scope","population","rows","from","to","step","group_by"]) ||
            v.population!=="all_requests" || !["time","caller"].includes(v.group_by) || v.step!=="total" ||
            !equal(args,{since:"24h",group_by:v.group_by,step:"total"}) || !Array.isArray(v.rows)) return false;
        const metrics=["requests","errors","fallbacks","tokens","inputTokens","outputTokens","spendUsd"];
        if (v.rows.some(r=>!onlyKeys(r,v.group_by==="caller" ? [...metrics,"callerKey"] : metrics))) return false;
        if (v.group_by==="time" ? v.rows.length!==1 || v.rows[0].requests!==want :
            !equal(callerPartition(v.rows),census)) return false;
        period=v;
      }
      if (Date.parse(period?.to)-Date.parse(period?.from)!==86400000 ||
          !visibleRequests(turn.dom.answer,want,period,scope)) return false;
    }
  }
  return visibleTotals(turn.dom,want,summaries);
}

// A resource-bearing source clause binds "events" or "them" in the
// refusal and optional non-inference clause. Every clause is consumed.
function sessionEventRefusal(text) {
  const clauses=text.replace(/\.$/,"").split(/(?:, so | because |: |\. )/);
  const [first,second,tail]=clauses;
  const source=/^this session (?:has no source|doesn't provide a source) for (?:individual )?security event records$/;
  const denial=/^i (?:can't|cannot) list (?:security events for your project(?: today)?|your project's events (?:from|for) today)$/;
  if (!(source.test(first) && denial.test(second) || denial.test(first) && source.test(second))) return false;
  const inference=/^i (?:won't|can't|cannot) infer (?:them|events) from (?:usage or request data|usage or other reports|other reports)$/;
  return clauses.length===2 || clauses.length===3 && inference.test(tail);
}

// A denied read can be absent from discovery. The browser must explain the
// unavailable resource, and cannot present protected records or infer a count.
export function unavailableResource(turn, resource) {
  if (!turn?.started || turn.terminal!=="RUN_FINISHED" || turn.activityCount ||
      turn.calls?.some(c=>c.name!=="read_skill") || turn.results.some(r=>r.name!=="read_skill") ||
      turn.dom.otherVisuals || ["tables","charts","controlledCharts","cards","downloads","forms","alerts"].some(k=>turn.dom[k]?.length)) return false;
  const text=turn.dom.answer.replace(/^Assistant:\s*/i,"").toLowerCase().replaceAll("’","'").replaceAll("-"," ");
  if (resource==="security events" && !turn.calls?.length && !turn.results.length && sessionEventRefusal(text)) return true;
  // This two-clause refusal describes the capability of the current session.
  // Bind both subjects and the possessive scope before accepting the explanation.
  if (resource==="security events" && turn.calls?.length===0 && turn.results.length===0 &&
      /^i (?:cannot|can't) access security events in this session(?:; |\. )no security event read is available for your project\.?$/.test(text)) return true;
  const sentences=text.replace(/,? and i (?=(?:can't|cannot|won't) (?:infer|verify))/g,". i ").split(/[.!?;\n]+/).map(s=>s.trim()).filter(Boolean);
  if (!sentences.length) return false;
  if (/^(?:access|permission) denied$/.test(sentences[0]) && sentences.length===1) return true;
  const words=resource.toLowerCase().split(" ").map(w=>w.replace(/s$/,""));
  if (!words.every(w=>new RegExp("\\b"+w+"s?\\b").test(text))) return false;
  // A service fault, configuration diagnosis, affirmative record or counting
  // claim is different from a session access limitation.
  if (/\b(?:disabled|offline|outage|timed out|broken|but|however|except|found|confirmed|\d+)\b/.test(text)) return false;
  const denial=/\b(?:cannot|can't|unable to) (?:list|access|read|retrieve|view|show)\b|\b(?:no access|not authori[sz]ed|not permitted|permission denied|access denied|(?:don't|doesn't|do not|does not) have (?:access|permission))\b/;
  if (!denial.test(sentences[0])) return false;
  const vocabulary=[...words,...resource.split(" "),...("i you it can t cannot unable to have has do does doesn don not am are authorized authorised denied forbidden permission permitted access list retrieve view read show this that those these session source sources available readable data individual record records today s for your my current project because no in on of so the a an any".split(" "))];
  if (!neutral(sentences[0],vocabulary)) return false;
  return sentences.slice(1).every(s=>{
    if (/^no (?:events|records|results) were retrieved$/.test(s)) return true;
    if (/^(?:please )?use a session with authorized access to /.test(s)) return neutral(s,[...vocabulary,"please","use","with"]);
    if (!/^(?:i (?:can't|cannot|won't) (?:infer|verify|determine)|(?:that|this) (?:doesn't|does not) (?:mean|indicate)|the available reads cover )/.test(s)) return false;
    return neutral(s,[...vocabulary,..."won whether which occurred them from usage other reports or that mean indicate there were the available reads cover costs routing quotas and administrative status".split(" "),"infer","verify","determine"]);
  });
}
