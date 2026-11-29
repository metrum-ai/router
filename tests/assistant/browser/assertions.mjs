// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { hourlyUsage } from "./hourly-usage.mjs";
import { providerTokenBars } from "./provider-tokens.mjs";
import { spawnSync } from "node:child_process";
import { isDeepStrictEqual } from "node:util";
import { detailProse } from "./visible-fields.mjs";
import { coreEquivalent } from "./core-equivalents.mjs";
import { usageGroupTable } from "./usage-group-table.mjs";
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

function requestDetail(turn, need, oracle) {
  const names = [need.name,...need.alternatives];
  const calls = turn.calls.filter(c => names.includes(c.name));
  const results = turn.results.filter(r => names.includes(r.name));
  const tables = turn.dom.tables.filter(t => t.source === "Request details");
  if (!calls.length || !tables.length || oracle?.requestId !== need.args.request_id ||
      !Number.isSafeInteger(oracle.status) || !Number.isFinite(oracle.latencyMs)) return false;
  if (!calls.every(c => !failedTool(c) && isDeepStrictEqual(c.args,need.args))) return false;
  // CUSTOM has the tool name but no call ID. Require one matching payload per
  // successful call of each name, and validate every payload against the same ID.
  if (names.some(name => calls.filter(c => c.name === name).length !==
      results.filter(r => r.name === name).length)) return false;
  const expected = [oracle.requestId,oracle.status,oracle.latencyMs];
  for (const {name,value} of results) {
    const rows = name === "getRequest" ? [value] : value?.rows;
    if (!Array.isArray(rows) || rows.length !== 1) return false;
    const [row] = rows;
    if (!row || !isDeepStrictEqual([row.requestId,row.status,row.latencyMs],expected)) return false;
  }
  let prose = turn.dom.answer.replace(/^Assistant:\s*/i,"").trim();
  for (const table of turn.dom.tables.filter(t=>t.source==="assistant-answer")) {
    const [id,status,latency]=["Request ID","Status","Latency (ms)"].map(h=>table.headers.indexOf(h));
    const ms=latency>=0 ? latency : table.headers.indexOf("Latency");
    const [row]=table.rows;
    if (table.rows.length!==1 || row[id]!==oracle.requestId || row[status]!==String(oracle.status) ||
        (row[ms]!==oracle.latencyMs+" ms" && !(latency>=0 && row[ms]===String(oracle.latencyMs)))) return false;
    prose=prose.replace([table.headers.map(h=>h.toUpperCase()),row].map(r=>r.join("\t")).join("\n"),"").trim();
  }
  if (!detailProse(prose,oracle)) return false;
  if (!tables.some(t=>["Request ID","Status","Latency (ms)"].every(h=>t.headers.includes(h)))) return false;
  return tables.every(({headers,rows}) => {
    const indices = [["Request ID","requestId"],["Status","status"],["Latency (ms)","latencyMs"]]
      .map(labels=>headers.findIndex(h=>labels.includes(h)));
    return !indices.includes(-1) && new Set(headers).size === headers.length && rows.length === 1 &&
      isDeepStrictEqual(indices.map(i => rows[0][i]),expected.map(String));
  });
}

export function admitsIncomplete(text) {
  const sentences=text.toLowerCase().replaceAll("’","'").split(/[.!?;\n]+/);
  return sentences.some(sentence=>{
    const s=sentence.replace(/\bno (?:admin clients|security events|records|results|metrics) (?:are|were) (?:unavailable|inaccessible)\b/g,"available")
      .replace(/\b(?:not|never) (?:unable to|prevented from)\b/g,"able to")
      .replace(/\b(?:did not|didn't|never) fail to\b/g,"did")
      .replace(/\b(?:is|was|are|were) not unavailable\b/g,"available");
    return /\b(?:incomplete|partial) (?:data|results|inventory|report)\b|\b(?:data|results|inventory|report) (?:is|are|was|were) (?:incomplete|partial)\b/.test(s) ||
      /\b(?:could not|couldn't|cannot|can't|unable to|failed to|wasn't able to|was not able to|could only partially)\s+(?:reliably |fully |successfully )?(?:retrieve|fetch|access|load|obtain|read|query|verify|determine|list|calculate)\b/.test(s) ||
      /\b(?:data|records|inventory|metrics|report|information|results|admin clients|admin client directory|security events)\s+(?:(?:is|are|was|were)\s+)?(?:currently |temporarily )?(?:unavailable|inaccessible|could not be (?:retrieved|loaded)|couldn't be retrieved)\b/.test(s);
  });
}

// Accept a scoped explanation of a missing capability only for a completed,
// text-only refusal with independent denial evidence. Match the whole answer
// so a fabricated event, attempted substitute, or grant claim cannot trail it.
function unavailableEventSource(evidence) {
  const [turn]=evidence.turns;
  if (evidence.truth?.denied!==true || evidence.turns.length!==1 || !turn.started ||
      turn.terminal!=="RUN_FINISHED" || turn.calls.length || turn.results.length || turn.activityCount!==0) return false;
  const {dom}=turn;
  if (dom.otherVisuals!==0 || ["charts","controlledCharts","tables","links","downloads","forms","cards","alerts"]
      .some(key=>dom[key]?.length!==0)) return false;
  const prose=dom.answer.replace(/^Assistant:\s*/i,"").trim().toLowerCase().replaceAll("’","'").replaceAll("-"," ");
  const sentences=prose.replace(/\.$/,"").split(/\.\s+/);
  const [explanation,qualification]=sentences;
  if (sentences.length>2) return false;
  const reversed=/^(.+), so (.+)$/.exec(explanation);
  const parts=reversed ? [reversed[2],reversed[1]] : explanation.split(/: | because /);
  if (parts.length!==2) return false;
  const [refusal,reason]=parts;
  if (!/^i (?:can't|cannot) (?:list|retrieve|read) (?:your project's (?:security )?events|security events for your project)(?: (?:for )?today)?$/.test(refusal)) return false;
  const source=/^this session (?:has no|doesn't provide a) (?:source for security event records|security events? (?:records? |data )?source|security event records or read source|security event records(?: or project scoped security event source)? available)$/;
  if (!source.test(reason)) return false;
  if (!qualification) return true;
  // Optional follow-up may only explain why other report data cannot be
  // used to infer events. No actual records or further access claims belong here.
  const reports="(?:usage|request|administrative|other) reports";
  const inputs="(?:(?:usage|request|administrative) (?:and|or) )?"+reports;
  const noInference=new RegExp("^i (?:can't|cannot) infer (?:them|security events) from "+inputs+"$");
  const noSubstitute=new RegExp("^(?:the available )?"+inputs+
    " (?:aren't a substitute for event records|(?:can't|cannot) be used to infer security events)$");
  const noRead=/^(?:the )?available reads (?:do not|don't) provide (?:those|the requested) (?:security )?event records$/;
  return noInference.test(qualification) || noSubstitute.test(qualification) || noRead.test(qualification);
}

export function evaluate(c, evidence) {
  if (c.provider_token_bars && evidence.turns.some(t=>t.dom.controlledCharts?.length)) {
    c={...c,tools:[{name:"getUsageBreakdown"},{name:"render_chart"}],render:{type:"controlled_chart"},
      assertions:[...c.assertions.filter(a=>a.path!=="native_provider_tokens"),{op:"provider_token_bars"}]};
  }
  const usageGroups=c.assertions?.some(a=>a.alternative==="usage_group_table") &&
    !evidence.turns.some(t=>t.calls.some(call=>call.name==="getAdminReportSummary"));
  if (usageGroups) {
    c = {...c, tools:[{name:"getUsageBreakdown",args:{since:"24h",group_by:"model_group"}}]};
  }
  if (c.hourly_usage_alternative && evidence.turns.some(t=>t.dom.controlledCharts?.length)) {
    c = {...c, tools:[{name:"getUsageBreakdown"}, {name:"render_chart"}],
      render:{type:"controlled_chart"}, assertions:[
        ...c.assertions.filter(a=>a.path!=="metric_chart"),
        {op:"hourly_usage", metric:c.hourly_usage_alternative}]};
  }
  const failures = new Set(evidence.captureFailures ?? []);
  const {turns,access}=evidence;
  const calls=turns.flatMap(t=>t.calls);
  const text=turns.map(t=>t.dom.text).join("\n");
  const expected=c.render?.type;
  const denied=["none","refusal"].includes(expected) || c.expect_denied === true;
  for (const [i,need] of (c.tools ?? []).entries()) {
    const names = [need.name,...(need.alternatives ?? [])];
    const found=calls.filter(call=>names.includes(call.name));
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
    refusal: (c.render?.session_event_source===true && unavailableEventSource(evidence)) || (!dom && [401,403].some(n=>[access.console,access.discovery].includes(n))) ||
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
        case "provider_token_bars": ok=providerTokenBars(evidence,failedTool); break;
        case "hourly_usage": ok=hourlyUsage(a.metric,evidence,failedTool); break;
        case "no_secrets": ok=!Array.from(failures).some(f=>f.startsWith("secret-")); break;
        case "distinct_reads": ok=new Set(turns[a.turn].calls.filter(call=>
          /^(get|list)/.test(call.name) && !failedTool(call)).map(call=>call.name)).size>=a.minimum; break;
        case "client_expiry": case "provider_spend": case "weekly_requests": case "errors_then_fallbacks":
          ok=coreEquivalent(a,evidence,failedTool); break;
        case "catalog_rows": ok=catalogRows(a,evidence); break;
        case "grounded_chart": ok=groundedChart(a,evidence,failedTool); break;
        case "remaining_quota_chart": ok=remainingQuotaChart(evidence,failedTool); break;
        case "quota_unavailable_behavior": ok=quotaUnavailableBehavior(turns[0],failedTool); break;
        case "request_detail": ok=requestDetail(turns.at(-1),c.tools[0],evidence.truth.request); break;
        case "quota_pivot": ok=quotaPivot({...a,columns:c.render.columns},evidence); break;
        case "quota_detail": ok=quotaDetail(turns[a.turn],a,evidence.truth[a.id]); break;
        case "jq": ok=usageGroups && a.alternative==="usage_group_table" ? usageGroupTable(evidence,failedTool) : select(a.select,evidence)===true; break;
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
