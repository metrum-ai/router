// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";

function unlimitedLabel(dom, owner, id) {
  const inPivot = dom.tables.some(t => t.source === "Caller quotas by user" && t.rows.some(row =>
    row[t.headers.indexOf("User")] === owner && row[t.headers.indexOf("Caller key")] === id &&
    row[t.headers.indexOf("Remaining requests")] === "Unlimited (explicit)"));
  const tokens = line => line.match(/[\w.-]+/g) ?? [];
  return inPivot || dom.answer.split("\n").some(line => tokens(line).includes(id) &&
    /\bunlimited\b/i.test(line) && !/\b(?:not|never|isn't)\b/i.test(line));
}

function expectedRows({owners,usage}, grouped, dom) {
  const balances = new Map(usage.map(row => [row.id,row]));
  if (owners.length !== usage.length || balances.size !== usage.length ||
      new Set(owners.map(row => row.id)).size !== owners.length) return;
  const rows = [], totals = new Map();
  let exhausted = false, unlimited = false;
  for (const {id,owner,effective} of owners) {
    const quota = effective.quota, limit = quota.day?.requests ?? 0, balance = balances.get(id);
    if (!id || !owner || !balance || balance.limit !== limit || !Number.isSafeInteger(limit) || limit < 0) return;
    if (quota.unlimited === true) {
      if (limit || !unlimitedLabel(dom,owner,id)) return;
      unlimited = true;
    }
    if (!limit) continue;
    const left = balance.left;
    if (!Number.isSafeInteger(left) || left < 0 || left > limit) return;
    if (id === "exhausted" && left === 0) exhausted = true;
    rows.push([owner,left,id]);
    totals.set(owner,(totals.get(owner) ?? 0) + left);
  }
  if (exhausted && unlimited) return grouped ? rows : [...totals.entries()];
}

const sorted = rows => rows.map(row => JSON.stringify(row)).sort();

export function remainingQuotaChart(evidence, failedTool) {
  const [turn] = evidence.turns, {dom} = turn;
  if (evidence.turns.length !== 1 || turn.activityCount !== 0 || dom.otherVisuals !== 0 ||
      dom.charts.length || turn.results.some(r => r.name === "chart_metrics" || r.name === "generateSandboxedUi")) return false;
  const charts = turn.results.filter(r => r.name === "render_chart").map(r => r.value);
  const renders = turn.calls.filter(c => c.name === "render_chart");
  if (!charts.length || charts.length !== renders.length || charts.length !== dom.controlledCharts.length) return false;
  const grouped = charts[0].series === "callerKey";
  const expected = expectedRows(evidence.truth,grouped,dom);
  if (!expected) return false;
  const actual = [];
  for (const [i,chart] of charts.entries()) {
    const render = renders[i], args = render.args, plot = dom.controlledCharts[i];
    const source = turn.calls.slice(0,turn.calls.indexOf(render)).find(c => c.id === args.source_tool_call_id);
    if (!source || source.name !== "getCallerQuotaPivot" || failedTool(source) || failedTool(render)) return false;
    const fields = grouped ? ["user","remainingRequests","callerKey"] : ["user","remainingRequests"];
    if (!["bar","grouped_bar","stacked_bar"].includes(chart.kind) || chart.kind !== args.kind ||
        chart.x !== "user" || chart.y !== "remainingRequests" || args.x !== chart.x || args.y !== chart.y ||
        (grouped ? chart.series !== "callerKey" || args.series !== "callerKey" :
          chart.series || args.series || args.aggregate !== "sum")) return false;
    const keys = chart.columns.map(c => c.key);
    if (!fields.every(key => keys.includes(key)) || !chart.rows.length ||
        !plot.plotted || plot.kind !== chart.kind || plot.title !== chart.title || plot.tables.length !== 1) return false;
    const [table] = plot.tables;
    if (!equal(table.headers,chart.columns.map(c => c.label)) ||
        !equal(sorted(table.rows),sorted(chart.rows.map(row => keys.map(key => String(row[key] ?? "")))))) return false;
    actual.push(...chart.rows.map(row => fields.map(key => row[key])));
  }
  return equal(sorted(expected),sorted(actual));
}
