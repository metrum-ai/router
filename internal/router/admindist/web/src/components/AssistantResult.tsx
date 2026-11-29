// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useState } from "react";
import { DataTable } from "./DataTable";
import { MetricGrid } from "./MetricGrid";
import { ReportCharts } from "./ReportCharts";
import type { ReportChart, ReportChartSeries, ReportRow, ReportSummary } from "@/lib/reports";
import { pageURL } from "@/lib/consoleRoutes";

function record(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === "object" && !Array.isArray(v);
}

function shortText(v: unknown): v is string {
  return typeof v === "string" && v.length <= 512;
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
const quotaColumns = [...metadataColumns, { key: "quota", label: "Configured quota" }];
const metadataKeys = new Set(metadataColumns.map(column => column.key));

const metrics = ["requests", "errors", "totalTokens", "totalCostUsd", "avgLatencyMs", "fallbacks"];

export type ReadResult =
  | { kind: "metadata"; title: string; columns: typeof metadataColumns; rows: ReportRow[] }
  | { kind: "chart"; chart: Chart; href: string }
  | { kind: "summary"; summary: ReportSummary; rows: ReportRow[]; href: string };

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
  const title = metadataTitles.get(name);
  if (title) {
    if (Object.keys(value).length !== 1 || !Array.isArray(value.rows) || value.rows.length > 250) return;
    const rows: ReportRow[] = [];
    for (const row of value.rows) {
      if (!record(row) || !shortText(row.id) || !row.id.trim()) return;
      for (const [key, cell] of Object.entries(row)) {
        if (key === "honeytoken" && name === "listCallers") {
          if (typeof cell !== "boolean") return;
        } else if (!(metadataKeys.has(key) || (name === "getCallerQuota" && key === "quota")) || !shortText(cell)) return;
      }
      rows.push(row);
    }
    let columns = metadataColumns;
    if (name === "getCallerQuota") columns = quotaColumns;
    if (name === "listCallers" && rows.some(row => typeof row.honeytoken === "boolean")) columns = callerSecurityColumns;
    return { kind: "metadata", title, rows, columns };
  }
  if (name === "chart_metrics") {
    const chart = readChart(value);
    if (chart) return { kind: "chart", chart, href: reportLink(value) };
  }
  if (name !== "getAdminReportSummary" || !record(value.summary)) return;
  const summary: ReportSummary = {};
  for (const key of metrics) {
    const n = value.summary[key];
    if (typeof n === "number" && Number.isFinite(n)) summary[key] = n;
  }
  if (!Object.keys(summary).length) return;
  const rows: ReportRow[] = [];
  if (Array.isArray(value.byGroup)) {
    for (const group of value.byGroup.slice(0, 25)) {
      if (!record(group) || !shortText(group.key)) continue;
      const row: ReportRow = { key: group.key };
      for (const { key } of groupColumns.slice(1)) if (Number.isFinite(group[key])) row[key] = group[key];
      rows.push(row);
    }
  }
  return { kind: "summary", summary, rows, href: reportLink(value.period) };
}

export function AssistantResult({ result }: { result: ReadResult }) {
  const [showData, setShowData] = useState(false);
  if (result.kind === "metadata") return <section aria-label={result.title} className="my-3 min-w-0 space-y-3 rounded-xl border border-white/15 bg-black/30 p-3 sm:p-4">
    <h3 className="font-display text-lg">{result.title}</h3>
    <DataTable rows={result.rows} columns={result.columns} allowLocalCsv={false} />
  </section>;
  return <section aria-label={result.kind === "chart" ? "Chart result" : "Report summary"} className="my-3 min-w-0 space-y-3 rounded-xl border border-white/15 bg-black/30 p-3 sm:p-4">
    {result.kind === "summary" ? <>
      <h3 className="font-display text-lg">Usage summary</h3>
      <MetricGrid summary={result.summary} />
      {result.rows.length > 0 && <DataTable rows={result.rows} columns={groupColumns} allowLocalCsv={false} />}
    </> : <>
      <ReportCharts charts={[result.chart]} />
      <button type="button" aria-expanded={showData} className="block text-sm underline" onClick={() => setShowData(open => !open)}>{showData ? "Hide chart data" : "View chart data"}</button>
      {showData &&
        <DataTable rows={result.chart.series.flatMap(s => (s.points ?? []).map(p => ({ series: s.name, bucket: p.x, value: p.y })))} columns={pointColumns} allowLocalCsv={false} />}
    </>}
    <a className="inline-block text-sm text-white underline underline-offset-4" href={result.href}>Open full report</a>
  </section>;
}
