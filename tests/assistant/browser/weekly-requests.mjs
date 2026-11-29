// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {isDeepStrictEqual as equal} from "node:util";
import {instant} from "./report-window.mjs";

function weeklyAnswer(answer, total, period, raw, visibleCount) {
  const dates=[period.from,period.to].map(v=>new Date(v));
  const stamp=(d,full)=>d.toLocaleString("en-US",{month:full?"long":"short",timeZone:"UTC"})+" "+d.getUTCDate();
  const [a,b]=dates, sameYear=a.getUTCFullYear()===b.getUTCFullYear();
  const ranges=new Set();
  for (const full of [false,true]) {
    const left=stamp(a,full), right=stamp(b,full);
    const span=sameYear && a.getUTCMonth()===b.getUTCMonth() ? left+"–"+b.getUTCDate() : left+"–"+right;
    if (sameYear) {
      ranges.add(span+" UTC");
      ranges.add(span+", "+b.getUTCFullYear()+" UTC");
      ranges.add(span+", "+b.getUTCFullYear()+", UTC");
    } else ranges.add(left+", "+a.getUTCFullYear()+"–"+right+", "+b.getUTCFullYear()+" UTC");
  }
  let text=answer.replace(/^Assistant:\s*/i,"").trim().replace(/\.$/,"");
  const annotation=/\s+\(([^()]*)\)$/.exec(text);
  if (annotation) {
    let date=annotation[1].replace(/-/g,"–");
    if (raw) date=date.replace(/^raw usage, /,"");
    if (!ranges.has(date)) return false;
    text=text.slice(0,annotation.index);
  }
  return !/[()]/.test(text) && visibleCount(text,"requests",total,"168h");
}

export function weeklyRequests(turn,want,failed,visibleCount) {
  if (!Number.isSafeInteger(want) || want<0 || turn.calls.length!==1 || turn.results.length!==1 ||
      turn.dom.charts?.length || turn.dom.controlledCharts?.length || turn.dom.otherVisuals?.length || turn.dom.forms?.length || turn.dom.downloads?.length) return false;
  const [call]=turn.calls,[result]=turn.results,v=result.value;
  const breakdown=call.name==="getUsageBreakdown";
  if (failed(call) || call.name!==result.name || !equal(call.args,breakdown ?
    {since:"168h",group_by:"time",step:"total"} : {since:"168h"})) return false;
  const period=breakdown ? v : v.period;
  const from=instant(period?.from),to=instant(period?.to);
  if (from===null || to===null || to-from!==168n*3600n*1000000000n ||
      Object.keys(v.filters??{}).length || v.truncated || v.has_more || v.next_cursor || v.pagination?.has_more) return false;
  if (breakdown) {
    // Before scope/population metadata, this exact DTO came from a single
    // scoped SQL aggregate with no dimension, predicate or pre-aggregate limit.
    const legacy=equal(Object.keys(v).sort(),["from","group_by","rows","step","to"]);
    if (!legacy && (!equal(Object.keys(v).sort(),["from","group_by","population","rows","scope","step","to"]) || !equal(v.scope,{kind:"global"}) || v.population!=="all_requests")) return false;
    if (v.group_by!=="time" || v.step!=="total" || v.rows?.length!==1 ||
        Object.keys(v.rows[0]).some(k=>!["requests","errors","fallbacks","inputTokens","outputTokens","tokens","spendUsd"].includes(k)) ||
        v.rows[0].requests!==want || turn.dom.tables.length) return false;
  } else if (call.name==="getAdminReportSummary") {
    if (v.summary?.requests!==want || v.summary.historySource!=="raw") return false;
    for (const table of turn.dom.tables) {
      const data=table.headers[0]==="Provider" ? v.byProvider : table.headers[0]==="Model group" ? v.byGroup : null;
      if (!data || table.source!=="Report summary" || !equal(table.headers, [table.headers[0],"Requests","Tokens","Cost (USD)"]) ||
          !equal(table.rows.map(r=>r.slice(0,2)),data.map(r=>[r.key,r.requests.toLocaleString("en-US")]))) return false;
    }
  } else {
    if (call.name!=="getAdminReportOverview" || v.rows?.length!==1 || v.rows[0].requests!==want) return false;
    for (const table of turn.dom.tables) {
      const col=table.headers.findIndex(h=>h.toLowerCase()==="requests");
      if (col<0 || table.rows.length!==1 || ![String(want),want.toLocaleString("en-US")].includes(table.rows[0][col])) return false;
    }
  }
  return weeklyAnswer(turn.dom.answer,want,period,breakdown || v.summary?.historySource==="raw",visibleCount);
}
