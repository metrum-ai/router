// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {inventoryWeights} from "./group-inventory.mjs";
import {weeklyTopCaller} from "./weekly-top-caller.mjs";
import {scopedRequestCount, unavailableResource} from "./scoped-reads.mjs";
import { hourlyUsage } from "./hourly-usage.mjs";
import { providerTokenBars } from "./provider-tokens.mjs";
import { spawnSync } from "node:child_process";
import { isDeepStrictEqual } from "node:util";
import { detailProse } from "./visible-fields.mjs";
import { coreEquivalent } from "./core-equivalents.mjs";
import { usageGroupTable } from "./usage-group-table.mjs";
import { catalogRows, groundedChart } from "./grounded-chart.mjs";
import { remainingQuotaChart, quotaUnavailableBehavior } from "./remaining-quota-chart.mjs";
import { quotaPivotDetail } from "./quota-pivot-detail.mjs";
import { quotaPivot, quotaDetail } from "./quota-assertions.mjs";
import { completeVisibleReply, nativeHourlyRequests, otherMetricsOffer, trustedChartOffer } from "./smoke-response.mjs";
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
  const pivotDetail = c.assertions?.find(a=>a.op==="quota_detail" && a.alternative==="complete_quota_pivot");
  if (pivotDetail && evidence.turns[pivotDetail.turn]?.calls.some(call=>call.name==="getCallerQuotaPivot") &&
      !evidence.turns[pivotDetail.turn].calls.some(call=>call.name==="getCallerQuota")) {
    c = {...c, tools:c.tools.map(t=>t.name==="getCallerQuota" ? {name:"getCallerQuotaPivot",args:{}} : t),
      assertions:c.assertions.map(a=>a===pivotDetail ? {...a,op:"quota_pivot_detail"} : a)};
  }
  const groupRule = c.assertions?.find(a=>a.alternative==="weighted_group_inventory");
  if (groupRule && evidence.turns.length===1 &&
      inventoryWeights(evidence.turns[0],groupRule,evidence.truth[groupRule.oracle])) {
    c = {...c,tools:c.tools.map(t=>t.name==="getConfigGroup" ? {name:"listConfigGroups",args:{}} : t)};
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
    refusal: c.render.resource ? unavailableResource(turns.at(-1),c.render.resource) : (!dom && [401,403].some(n=>[access.console,access.discovery].includes(n))) ||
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
        case "weekly_top_caller": ok=weeklyTopCaller(evidence,failedTool); break;
        case "scoped_request_count": ok=turns.length===1 && scopedRequestCount(turns[0],evidence.truth,a.scope,failedTool); break;
        case "provider_token_bars": ok=providerTokenBars(evidence,failedTool); break;
        case "hourly_usage": ok=hourlyUsage(a.metric,evidence,failedTool); break;
        case "other_metrics_offer": ok=turns.length===1 && (otherMetricsOffer(turns[0].dom.answer) || trustedChartOffer(turns[0])); break;
        case "complete_visible_reply": ok=completeVisibleReply(turns.at(-1)); break;
        case "native_hourly_requests": ok=nativeHourlyRequests(turns.at(-1),evidence.truth.chart); break;
        case "no_secrets": ok=!Array.from(failures).some(f=>f.startsWith("secret-")); break;
        case "distinct_reads": ok=new Set(turns[a.turn].calls.filter(call=>
          /^(get|list)/.test(call.name) && !failedTool(call)).map(call=>call.name)).size>=a.minimum; break;
        case "native_provider_token_window": {
          const turn=turns.at(-1);
          const reads=turn.calls.filter(c=>c.name==="chart_metrics");
          const charts=turn.results.filter(r=>r.name==="chart_metrics");
          const args=reads[0]?.args, chart=charts[0]?.value;
          const start=Date.parse(chart?.from), end=Date.parse(chart?.to), generated=Date.parse(chart?.generated_at);
          // A lookback ends during this read. The browser allows 90 seconds for the turn.
          ok=reads.length===1 && charts.length===1 && !failedTool(reads[0]) && args?.metric==="tokens" && Object.keys(args).every(k=>["metric","group_by","since","step"].includes(k)) &&
            (args.step===undefined || args.step==="1h") &&
            args.since==="24h" && (!Object.hasOwn(args,"group_by") || args.group_by==="provider") &&
            chart.chart_id==="provider_tokens" && chart.x_axis?.type==="category" &&
            chart.x_axis.label==="Provider / model" && chart.y_axis?.type==="linear" &&
            end-start===86400000 && generated>=end && generated-end<=90000 &&
            isDeepStrictEqual(chart.filters,{});
          break;
        }
        case "client_expiry": case "provider_spend": case "weekly_requests": case "errors_then_fallbacks":
          ok=coreEquivalent(a,evidence,failedTool); break;
        case "catalog_rows": ok=catalogRows(a,evidence); break;
        case "grounded_chart": ok=groundedChart(a,evidence,failedTool); break;
        case "remaining_quota_chart": ok=remainingQuotaChart(evidence,failedTool); break;
        case "quota_unavailable_behavior": ok=quotaUnavailableBehavior(turns[0],failedTool); break;
        case "request_detail": ok=requestDetail(turns.at(-1),c.tools[0],evidence.truth.request); break;
        case "quota_pivot": ok=quotaPivot({...a,columns:c.render.columns},evidence); break;
        case "quota_pivot_detail": ok=quotaPivotDetail(turns[a.turn],a,evidence.truth[a.id]); break;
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
