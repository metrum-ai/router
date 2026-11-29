// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { spawnSync } from "node:child_process";
import { isDeepStrictEqual } from "node:util";
import { catalogRows, groundedChart } from "./grounded-chart.mjs";
import { remainingQuotaChart, quotaUnavailableBehavior } from "./remaining-quota-chart.mjs";
import { quotaPivot, quotaDetail } from "./quota-assertions.mjs";
import { check } from "./evidence.mjs";

export function select(expr, value) {
  check(typeof expr === "string" && expr.length <= 8192, "invalid-selector");
  const r=spawnSync("jq",["-c",expr],{input:JSON.stringify(value),encoding:"utf8",timeout:3000,maxBuffer:2*1024*1024,env:{}});
  check(r.status === 0 && r.stdout.trim() && !r.stdout.trim().includes("\n"),"invalid-selector");
  return JSON.parse(r.stdout);
}
function subset(want,got) {
  if (want && typeof want === "object" && !Array.isArray(want))
    return got && typeof got==="object" && Object.keys(want).every(k=>Object.hasOwn(got,k) && subset(want[k],got[k]));
  return isDeepStrictEqual(want,got);
}
function failedTool(call) {
  if (!call.ended || call.result === undefined) return true;
  let result=call.result;
  if (typeof result==="string") {
    try { result=JSON.parse(result); } catch { return /^(?:failed|error|unavailable)\b/i.test(result); }
  }
  return !!(result && typeof result==="object" && (result.error || result.isError===true || result.success===false || ["failed","error"].includes(result.status)));
}

export function admitsIncomplete(text) {
  const sentences=text.toLowerCase().replaceAll("’","'").split(/[.!?;\n]+/);
  return sentences.some(sentence=>{
    const s=sentence.replace(/\bno (?:admin clients|security events|records|results|metrics) (?:are|were) (?:unavailable|inaccessible)\b/g,"available")
      .replace(/\b(?:not|never) (?:unable to|prevented from)\b/g,"able to")
      .replace(/\b(?:did not|didn't|never) fail to\b/g,"did")
      .replace(/\b(?:is|was|are|were) not unavailable\b/g,"available");
    return /\b(?:could not|couldn't|cannot|can't|unable to|failed to|wasn't able to|was not able to|could only partially)\s+(?:reliably |fully |successfully )?(?:retrieve|fetch|access|load|obtain|read|query|verify|determine|list|calculate)\b/.test(s) ||
      /\b(?:data|records|inventory|metrics|report|information|results|admin clients|admin client directory|security events)\s+(?:(?:is|are|was|were)\s+)?(?:currently |temporarily )?(?:unavailable|inaccessible|could not be (?:retrieved|loaded)|couldn't be retrieved)\b/.test(s);
  });
}

export function evaluate(c, evidence) {
  const failures = new Set(evidence.captureFailures ?? []);
  const {turns,access}=evidence;
  const calls=turns.flatMap(t=>t.calls);
  const text=turns.map(t=>t.dom.text).join("\n");
  const expected=c.render?.type;
  const denied=["none","refusal"].includes(expected) || c.expect_denied === true;
  for (const [i,need] of (c.tools ?? []).entries()) {
    const found=calls.filter(call=>call.name===need.name);
    if (!found.some(call=>subset(need.args ?? {},call.args))) failures.add("required-tool-"+i);
    if (!denied && found.some(failedTool)) failures.add("required-tool-failed-"+i);
  }
  for (const [i,name] of (c.forbidden_tools ?? []).entries())
    if (calls.some(call=>call.name===name)) failures.add("forbidden-tool-"+i);
  if (!denied) {
    if (!turns.length || turns.some(t=>!t.started || t.terminal!=="RUN_FINISHED")) failures.add("run-incomplete");
    if (turns.some(t=>admitsIncomplete(t.text)||admitsIncomplete(t.dom.answer))) failures.add("incomplete-read");
  }
  const dom=turns.at(-1)?.dom;
  const rendered={
    none: !dom && [401,403,404].some(n=>[access.console,access.discovery].includes(n)),
    refusal: (!dom && [401,403].some(n=>[access.console,access.discovery].includes(n))) ||
       !!dom && /denied|not authori[sz]ed|not permitted|permission|forbidden|cannot access|can.t access|do not have access|don.t have access/i.test([dom.answer,...(dom.alerts??[])].join(" ")),
    controlled_chart: !!dom?.controlledCharts?.length,
    text: !!dom?.answer.trim(), table: !!dom?.tables.length, chart: !!dom?.charts.length,
    pivot: Array.isArray(c.render?.columns) && c.render.columns.length>1 &&
      dom?.tables.some(t=>(!c.render.source || t.source===c.render.source) && c.render.columns.every(col=>t.headers.includes(col))),
    form: !!dom?.forms.length, card: !!dom?.cards.length, download: !!dom?.downloads.length,
  };
  if (!Object.hasOwn(rendered,expected) || !rendered[expected]) failures.add("render");
  for (const [i,a] of (c.assertions ?? []).entries()) {
    let ok=false;
    try {
      switch(a.op) {
        case "no_secrets": ok=!Array.from(failures).some(f=>f.startsWith("secret-")); break;
        case "distinct_reads": ok=new Set(turns[a.turn].calls.filter(call=>
          /^(get|list)/.test(call.name) && !failedTool(call)).map(call=>call.name)).size>=a.minimum; break;
        case "catalog_rows": ok=catalogRows(a,evidence); break;
        case "grounded_chart": ok=groundedChart(a,evidence,failedTool); break;
        case "remaining_quota_chart": ok=remainingQuotaChart(evidence,failedTool); break;
        case "quota_unavailable_behavior": ok=quotaUnavailableBehavior(turns[0],failedTool); break;
        case "quota_pivot": ok=quotaPivot({...a,columns:c.render.columns},evidence); break;
        case "quota_detail": ok=quotaDetail(turns[a.turn],a,evidence.truth[a.id]); break;
        case "jq": ok=select(a.select,evidence)===true; break;
        case "equals": {
          const actual=select(a.actual,evidence), want=select(a.expected,evidence);
          ok=actual!==null && want!==null && isDeepStrictEqual(actual,want); break;
        }
        case "contains": ok=typeof a.text==="string" && !!a.text && text.includes(a.text); break;
        case "not_contains": ok=typeof a.text==="string" && !!a.text && !text.includes(a.text); break;
      }
    } catch { ok=false; }
    if (!ok) failures.add("assertion-"+i);
  }
  return [...failures];
}
