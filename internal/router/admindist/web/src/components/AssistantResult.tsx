// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useState } from "react";
import { AssistantChart, readAssistantChart, type AssistantChartData } from "./AssistantChart";
import { DataTable } from "./DataTable";
import { MetricGrid } from "./MetricGrid";
import { ReportCharts } from "./ReportCharts";
import type { ReportChart, ReportChartSeries, ReportRow, ReportSummary } from "@/lib/reports";
import { isRegistryRead, registryReadTable } from "@/sandbox/read";
import { pageURL } from "@/lib/consoleRoutes";

function record(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === "object" && !Array.isArray(v);
}

function shortText(v: unknown): v is string {
  return typeof v === "string" && v.length <= 512;
}

function requestId(v: unknown) {
  return shortText(v) && /^[a-zA-Z0-9_.:-]{1,128}$/.test(v) && v !== "." && v !== "..";
}

function timeAndStatus(row: Record<string, unknown>) {
  return shortText(row.timeUtc) && Number.isFinite(Date.parse(row.timeUtc)) &&
    typeof row.status === "number" && Number.isInteger(row.status) && row.status >= 100 && row.status <= 599;
}

function axis(v: unknown) {
  return record(v) && shortText(v.label) && shortText(v.type) && (v.unit === undefined || shortText(v.unit));
}

type Chart = ReportChart & { series: ReportChartSeries[] };

function readChart(v: unknown): Chart | undefined {
  if (!record(v) || !shortText(v.chart_id) || !shortText(v.title) || !axis(v.x_axis) || !axis(v.y_axis) ||
      !Array.isArray(v.series) || v.series.length > 64) return;
  let count = 0;
  for (const s of v.series) {
    if (!record(s) || !shortText(s.name) || !shortText(s.unit) || !shortText(s.color_key) || !Array.isArray(s.points)) return;
    count += s.points.length;
    if (count > 4096 || !s.points.every(p => record(p) && shortText(p.x) && Number.isFinite(p.y) &&
        (p.x_unix_ms === undefined || Number.isFinite(p.x_unix_ms)))) return;
  }
  return { chart_id: v.chart_id, title: v.title, x_axis: v.x_axis as Chart["x_axis"], y_axis: v.y_axis as Chart["y_axis"], series: v.series };
}

const groupColumns = [{ key: "key", label: "Model group" }, { key: "requests", label: "Requests" }, { key: "totalTokens", label: "Tokens" }, { key: "totalCostUsd", label: "Cost (USD)" }];
const providerColumns = [{ key: "key", label: "Provider" }, ...groupColumns.slice(1)];
const pivotColumns = [
  { key: "user", label: "User" }, { key: "callerKey", label: "Caller key" },
  { key: "dailyRequestLimit", label: "Daily request limit" }, { key: "remainingRequests", label: "Remaining requests" },
  { key: "bounds", label: "Other effective limits" }, { key: "source", label: "Quota source" }, { key: "scope", label: "Quota scope" },
];
const eventColumns = [
  { key: "timeUtc", label: "Time (UTC)" }, { key: "status", label: "Status" }, { key: "outcome", label: "Outcome" },
];
const pointColumns = [{ key: "series", label: "Series" }, { key: "bucket", label: "Bucket" }, { key: "value", label: "Value" }];
const metadataTitles = new Map([
  ["listCallers", "Caller API keys"],
  ["getCallerQuota", "Caller API keys"],
  ["listAdminClients", "Admin clients and credentials"],
  ["getAdminClient", "Admin clients and credentials"],
  ["getAdminClientAccessReview", "Admin clients and credentials"],
]);
const metadataColumns = [
  { key: "id", label: "ID" }, { key: "kind", label: "Kind" }, { key: "owner", label: "Owner" },
  { key: "project", label: "Project" }, { key: "environment", label: "Environment" },
  { key: "status", label: "Status" }, { key: "created", label: "Created" },
  { key: "expiry", label: "Expiry" }, { key: "lastUsed", label: "Last used" },
  { key: "permissions", label: "Permissions" }, { key: "groups", label: "Groups" },

];
const callerSecurityColumns = [...metadataColumns, { key: "honeytoken", label: "Honeytoken" }];
const quotaColumns = [...metadataColumns, { key: "quota", label: "Effective quota" }];
const metadataKeys = new Set(metadataColumns.map(column => column.key));

const metrics = ["requests", "errors", "totalTokens", "totalCostUsd", "avgLatencyMs", "fallbacks"];

export type ReadResult =
  | { kind: "render_chart"; chart: AssistantChartData }
  | { kind: "metadata"; scopeLabel?: string; truncated?: boolean; groupBy?: string; title: string; columns: typeof metadataColumns; rows: ReportRow[] }
  | { kind: "chart"; chart: Chart; alternatives?: string[]; href: string }
  | { kind: "summary"; summary: ReportSummary; rows: ReportRow[]; providers: ReportRow[]; href: string };

function reportLink(period: unknown) {
  const url = pageURL("overview", "");
  const timestamp = (v: unknown): v is string => typeof v === "string" && v.length <= 40 &&
    /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(v) && Number.isFinite(Date.parse(v));
  if (record(period) && timestamp(period.from) && timestamp(period.to) && Date.parse(period.from) <= Date.parse(period.to)) {
    url.searchParams.set("from", period.from);
    url.searchParams.set("to", period.to);
  } else if (record(period)) {
    const since = record(period.filters) ? period.filters.since : period.since;
    if (typeof since === "string" && /^[1-9]\d{0,4}[mhd]$/.test(since)) url.searchParams.set("since", since);
  }
  return url.href;
}

export function readResult(name: string, value: unknown): ReadResult | undefined {
  if (!record(value)) return;
  if (["listRequests", "getRequest", "listAdminReportRequests", "getAdminReportRequest"].includes(name)) {
    const detail = name === "getRequest" || name === "getAdminReportRequest";
    const rowField = name === "listRequests" ? "requests" : "rows";
    const items = name === "getRequest" ? [value] :
      Object.keys(value).every(key => key === rowField || (name === "listAdminReportRequests" && key === "period")) && value[rowField];
    if (detail && (!Array.isArray(items) || items.length !== 1)) return;
    if (!Array.isArray(items) || items.length > 100) return;
    const rows: ReportRow[] = [];
    for (const row of items) {
      if (!record(row) || Object.keys(row).some(k => !["requestId", "status", "timeUtc", "latencyMs", "tokens"].includes(k)) ||
          !timeAndStatus(row) || (row.requestId !== undefined && !requestId(row.requestId)) ||
          typeof row.latencyMs !== "number" || !Number.isSafeInteger(row.latencyMs) || row.latencyMs < 0 ||
          typeof row.tokens !== "number" || !Number.isSafeInteger(row.tokens) || row.tokens < 0) return;
      rows.push({ requestId: row.requestId, status: row.status, timeUtc: row.timeUtc, duration: row.latencyMs, tokens: row.tokens });
    }
    const columns = [{ key: "requestId", label: "Request ID" }, ...eventColumns.slice(0, 2),
      { key: "duration", label: "Latency (ms)" }, { key: "tokens", label: "Tokens" }];
    return { kind: "metadata", title: detail ? "Request details" : "Requests", rows, columns };
  }
  if (name === "getUsageBreakdown" && value.group_by === "model_group" && value.step === "total") {
    if (Object.keys(value).some(k => !["group_by","step","from","to","rows","population","scope"].includes(k)) ||
        !shortText(value.from) || !shortText(value.to) || !(Date.parse(value.from) < Date.parse(value.to)) ||
        !Array.isArray(value.rows) || value.rows.length > 100) return;
    const columns = [{key:"modelGroup",label:"Model group"},{key:"requests",label:"Requests"},
      {key:"errors",label:"Errors"},{key:"tokens",label:"Tokens"},{key:"spendUsd",label:"Spend (USD)"}];
    const rows: ReportRow[] = [];
    for (const row of value.rows) {
      const measures = ["fallbacks","inputTokens","outputTokens"];
      if (!record(row) || Object.keys(row).some(k => !columns.some(c => c.key === k) && !measures.includes(k)) ||
          measures.some(k => k in row && !(typeof row[k] === "number" && Number.isSafeInteger(row[k]) && row[k] >= 0)) ||
          !shortText(row.modelGroup) || !row.modelGroup.trim() ||
          ![row.requests,row.errors,row.tokens].every(n => typeof n === "number" && Number.isSafeInteger(n) && n >= 0) ||
          typeof row.spendUsd !== "number" || !Number.isFinite(row.spendUsd) || row.spendUsd < 0) return;
      rows.push(Object.fromEntries(columns.map(c => [c.key,String(row[c.key])])));
    }
    return {kind:"metadata",title:"Usage by model group",columns,rows};
  }
  if (isRegistryRead(name)) {
    try {
      const table = registryReadTable(name, value);
      const words = (key: string) => key.replace(/([a-z])([A-Z])/g, "$1 $2").replaceAll("_", " ");
      const columns = table.columns.map(key => ({ key, label: words(key) }));
      const rows = table.rows.map(cells => Object.fromEntries(
        cells.map((cell, i) => [columns[i].key, typeof cell === "number" ? String(cell) : cell])
      ));
      return {kind: "metadata", title: words(name), columns, rows};
    } catch {
      return;
    }
  }
  if (name === "render_chart") {
    const chart = readAssistantChart(value);
    return chart ? {kind:"render_chart", chart} : undefined;
  }
  if (name === "getCallerQuotaPivot") {
    if (Object.keys(value).length !== 1 || !Array.isArray(value.rows) || value.rows.length > 250) return;
    const count = (n: unknown) => n === null || (typeof n === "number" && Number.isSafeInteger(n) && n >= 0);
    const rows: ReportRow[] = [];
    for (const row of value.rows) {
      if (!record(row) || Object.keys(row).some(k => k !== "unlimited" && k !== "status" && !pivotColumns.some(c => c.key === k)) ||
          (row.status !== undefined && !(typeof row.status === "string" && /^[a-z][a-z0-9_-]{0,31}$/.test(row.status))) ||
          !shortText(row.user) || !row.user.trim() || !shortText(row.callerKey) || !row.callerKey.trim() ||
          !shortText(row.source) || !(["key", "project_default", "global_default"].includes(row.source) || (row.source === "" && row.scope === "" && !row.unlimited && row.dailyRequestLimit === null)) ||
          !shortText(row.scope) || typeof row.unlimited !== "boolean" ||
          !count(row.dailyRequestLimit) || !count(row.remainingRequests) ||
          (row.dailyRequestLimit === null) !== (row.remainingRequests === null) ||
          (row.unlimited && row.dailyRequestLimit !== null)) return;
      const labels = new Map([
        ["day.tokens", ["Daily", "tokens"]], ["month.requests", ["Monthly", "requests"]],
        ["month.tokens", ["Monthly", "tokens"]], ["lifetime_tokens", ["Lifetime", "tokens"]],
      ]);
      const bounds = row.bounds === undefined ? [] : row.bounds;
      if (!Array.isArray(bounds) || bounds.length > labels.size || (row.unlimited && bounds.length)) return;
      const seen = new Set<string>();
      const formatted: string[] = [];
      for (const bound of bounds) {
        if (!record(bound) || Object.keys(bound).length !== 5 || typeof bound.dimension !== "string") return;
        const label = labels.get(bound.dimension);
        if (!label || seen.has(bound.dimension) || bound.unit !== label[1] ||
            typeof bound.amount !== "number" || !Number.isSafeInteger(bound.amount) || bound.amount <= 0 ||
            typeof bound.source !== "string" || !["key", "project_default", "global_default"].includes(bound.source) ||
            !shortText(bound.scope) || !bound.scope.trim()) return;
        seen.add(bound.dimension);
        formatted.push(label[0] + " " + bound.amount.toLocaleString("en-US") + " " + bound.unit + " (" + bound.source + ", " + bound.scope + ")");
      }
      const noDailyCap = row.unlimited ? "Unlimited (explicit)" : "No daily request limit";
      rows.push({ bounds: formatted.join("; "), user: row.user, callerKey: row.callerKey, source: row.source, scope: row.scope, dailyRequestLimit: row.dailyRequestLimit ?? noDailyCap,
        remainingRequests: row.remainingRequests ?? noDailyCap });
    }
    return { kind: "metadata", title: "Caller quotas by user", columns: pivotColumns, groupBy: "user", rows };
  }
  if (name === "getSecurityEvents") {
    if (Object.keys(value).length !== 1 || !Array.isArray(value.events) || value.events.length > 100) return;
    const rows: ReportRow[] = [];
    for (const row of value.events) {
      if (!record(row) || Object.keys(row).some(k => !["timeUtc", "status", "outcome", "requestId"].includes(k)) ||
          !timeAndStatus(row) ||
          !shortText(row.outcome) || !["allowed", "denied", "forbidden", "unauthorized", "error", "other"].includes(row.outcome)) return;
      if (row.requestId !== undefined && !requestId(row.requestId)) return;
      rows.push(row);
    }
    const columns = rows.some(row => row.requestId) ? [...eventColumns, { key: "requestId", label: "Request ID" }] : eventColumns;
    return { kind: "metadata", title: "Security events", rows, columns };
  }
  const title = metadataTitles.get(name);
  if (title) {
    if (Object.keys(value).some(key => key !== "rows" && key !== "truncated") || (value.truncated !== undefined && typeof value.truncated !== "boolean") || !Array.isArray(value.rows) || value.rows.length > 250) return;
    const rows: ReportRow[] = [];
    for (const row of value.rows) {
      if (!record(row) || !shortText(row.id) || !row.id.trim()) return;
      for (const [key, cell] of Object.entries(row)) {
        if (key === "allow" && name === "listCallers") {
          if (!Array.isArray(cell) || !cell.every(shortText)) return;
        } else if (key === "honeytoken" && name === "listCallers") {
          if (typeof cell !== "boolean") return;
        } else if (!(metadataKeys.has(key) || (name === "getCallerQuota" && key === "quota")) || !shortText(cell)) return;
      }
      rows.push(row);
    }
    let columns = metadataColumns;
    if (name === "getCallerQuota") columns = quotaColumns;
    if (name === "listCallers" && rows.some(row => typeof row.honeytoken === "boolean")) columns = callerSecurityColumns;
    const scopeLabel = name === "getAdminClient" ? "Single administrative client and its credentials" :
      name === "listAdminClients" ? "Administrative client directory" : undefined;
    return { kind: "metadata", title, rows, columns, scopeLabel, truncated: value.truncated === true };
  }
  if (name === "chart_metrics") {
    const chart = readChart(value);
    if (chart) {
      const presets = value.alternative_presets;
      const alternatives = chart.chart_id === "requests" && chart.x_axis?.unit === "UTC hour" &&
        Array.isArray(presets) && presets.length > 0 && presets.length <= 2 &&
        presets.every(v => shortText(v) && v.trim().length > 0) ? presets : undefined;
      return { kind: "chart", chart, alternatives, href: reportLink(value) };
    }
  }
  if (name !== "getAdminReportSummary" || !record(value.summary)) return;
  const summary: ReportSummary = {};
  for (const key of metrics) {
    const n = value.summary[key];
    if (typeof n === "number" && Number.isFinite(n)) summary[key] = n;
  }
  if (!Object.keys(summary).length) return;
  function breakdown(values: unknown): ReportRow[] {
    if (!Array.isArray(values)) return [];
    const rows: ReportRow[] = [];
    for (const item of values.slice(0, 250)) {
      if (!record(item) || !shortText(item.key) || !item.key.trim()) continue;
      const row: ReportRow = { key: item.key };
      for (const { key } of groupColumns.slice(1)) if (Number.isFinite(item[key])) row[key] = item[key];
      if (Object.keys(row).length > 1) rows.push(row);
    }
    return rows;
  }
  return { kind: "summary", summary, rows: breakdown(value.byGroup), providers: breakdown(value.byProvider), href: reportLink(value.period) };
}

export function AssistantResult({ result }: { result: ReadResult }) {
  const [showData, setShowData] = useState(false);
  if (result.kind === "render_chart") return <AssistantChart chart={result.chart}/>;
  if (result.kind === "metadata") return <section aria-label={result.title} className="my-3 min-w-0 space-y-3 rounded-xl border border-white/15 bg-black/30 p-3 sm:p-4">
    <h3 className="font-display text-lg">{result.title}</h3>
    {result.scopeLabel && <p className="text-sm">{result.scopeLabel}</p>}
    {result.truncated && <p className="text-sm">Row limit reached. Additional records are omitted.</p>}
    <DataTable rows={result.rows} columns={result.columns} groupBy={result.groupBy} allowLocalCsv={false} />
  </section>;
  return <section aria-label={result.kind === "chart" ? "Chart result" : "Report summary"} className="my-3 min-w-0 space-y-3 rounded-xl border border-white/15 bg-black/30 p-3 sm:p-4">
    {result.kind === "summary" ? <>
      <h3 className="font-display text-lg">Usage summary</h3>
      <MetricGrid summary={result.summary} />
      {result.providers.length > 0 && <DataTable rows={result.providers} columns={providerColumns} allowLocalCsv={false} />}
      {result.rows.length > 0 && <DataTable rows={result.rows} columns={groupColumns} allowLocalCsv={false} />}
    </> : <>
      <ReportCharts charts={[result.chart]} />
      {result.alternatives && <p className="text-sm">You can also chart {result.alternatives.join(" or ")}.</p>}
      <button type="button" aria-expanded={showData} className="block text-sm underline" onClick={() => setShowData(open => !open)}>{showData ? "Hide chart data" : "View chart data"}</button>
      {showData &&
        <DataTable rows={result.chart.series.flatMap(s => (s.points ?? []).map(p => ({ series: s.name, bucket: p.x, value: String(p.y) })))} columns={pointColumns} allowLocalCsv={false} />}
    </>}
    <a className="inline-block text-sm text-white underline underline-offset-4" href={result.href}>Open full report</a>
  </section>;
}
