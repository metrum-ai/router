// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {isDeepStrictEqual as equal} from "node:util";
import {neutral} from "./visible-fields.mjs";

function visibleRequests(answer, want, period) {
  let text = answer.replace(/^Assistant:\s*/i,"");
  // Dates or window lengths must never supply the requested number.
  text = text.replace(/\(([^()]+)\s+UTC\)/g,(original,range) => {
    const start=new Date(period.from), end=new Date(period.to);
    const monthDay=d=>d.toLocaleString("en-US",{timeZone:"UTC",month:"short",day:"numeric"});
    if (start.getUTCFullYear()===end.getUTCFullYear() && start.getUTCMonth()===end.getUTCMonth() &&
        range===monthDay(start)+"–"+end.getUTCDate()+", "+end.getUTCFullYear()) return " ";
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
  const values=[];
  text=text.replace(/(?<![\w.,+\-])(\d+(?:,\d{3})*)\s+requests?\b/gi,(_,v)=>{
    values.push(Number(v.replaceAll(",",""))); return " ";
  });
  return values.length===1 && values[0]===want &&
    neutral(text,"your domain made in over the there were according to available usage summary report summed across listed callers during for recorded total".split(" "));
}

export function scopedRequestCount(turn, want, scope, failed) {
  if (!Number.isSafeInteger(want) || want<0) return false;
  const reads=["getAdminReportSummary","getUsageBreakdown"];
  const calls=turn.calls.filter(c=>reads.includes(c.name));
  const results=turn.results.filter(r=>reads.includes(r.name));
  if (!calls.length || calls.some(failed)) return false;
  for (const name of reads) {
    const named=calls.filter(c=>c.name===name);
    const outputs=results.filter(r=>r.name===name);
    if (named.length!==outputs.length) return false;
    for (const [index,{args}] of named.entries()) {
      const v=outputs[index].value;
      if (v.scope && !equal(v.scope,scope)) return false;
      let period=v.period;
      if (name==="getAdminReportSummary") {
        if (!equal(args,{since:"24h"}) || v.summary?.requests!==want) return false;
      } else {
        if (!["time","caller"].includes(v.group_by) || v.step!=="total" ||
            !equal(args,{since:"24h",group_by:v.group_by,step:"total"}) || !Array.isArray(v.rows)) return false;
        if (v.group_by==="time" && v.rows.length!==1) return false;
        if (v.group_by==="caller" && (v.rows.some(r=>!r.callerKey) ||
            new Set(v.rows.map(r=>r.callerKey)).size!==v.rows.length)) return false;
        if (v.rows.some(r=>!Number.isSafeInteger(r.requests) || r.requests<0) ||
            v.rows.reduce((sum,r)=>sum+r.requests,0)!==want) return false;
        period=v;
      }
      if (Date.parse(period?.to)-Date.parse(period?.from)!==86400000 ||
          !visibleRequests(turn.dom.answer,want,period)) return false;
    }
  }
  return true;
}

// A denied read can be absent from discovery. The browser must explain the
// unavailable resource, and cannot present protected records or infer a count.
export function unavailableResource(turn, resource) {
  if (!turn?.started || turn.terminal!=="RUN_FINISHED" || turn.activityCount ||
      turn.results.some(r=>r.name!=="read_skill") ||
      turn.dom.otherVisuals || ["tables","charts","controlledCharts","cards","downloads","forms","alerts"].some(k=>turn.dom[k]?.length)) return false;
  const text=turn.dom.answer.replace(/^Assistant:\s*/i,"").toLowerCase().replaceAll("’","'").replaceAll("-"," ");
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
