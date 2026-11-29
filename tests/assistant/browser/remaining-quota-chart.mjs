// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";

function expectedRows({owners,usage}, grouped) {
  const requiredNotes = [], optionalNotes = [];
  const balances = new Map(usage.map(row => [row.id,row]));
  if (owners.length !== usage.length || balances.size !== usage.length ||
      new Set(owners.map(row => row.id)).size !== owners.length) return;
  const rows = [], totals = new Map();
  let exhausted = false, unlimited = false;
  for (const {id,owner,effective} of owners) {
    const quota = effective.quota, limit = quota.day?.requests ?? 0, balance = balances.get(id);
    if (!id || !owner || !balance || balance.limit !== limit || !Number.isSafeInteger(limit) || limit < 0) return;
    if (quota.unlimited === true) {
      if (limit) return;
      requiredNotes.push(owner+" / "+id+" — Unlimited");
      unlimited = true;
    }
    if (!limit) {
      if (!quota.unlimited) optionalNotes.push(owner+" / "+id+" — No daily request limit");
      continue;
    }
    const left = balance.left;
    if (!Number.isSafeInteger(left) || left < 0 || left > limit) return;
    if (!left) {
      const notes = grouped ? optionalNotes : requiredNotes;
      notes.push(owner+" / "+id+" — 0 daily requests remaining");
    }
    if (id === "exhausted" && left === 0) exhausted = true;
    rows.push([owner,left,id]);
    totals.set(owner,(totals.get(owner) ?? 0) + left);
  }
  if (exhausted && unlimited) return {rows:grouped ? rows : [...totals.entries()],requiredNotes,optionalNotes};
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
  const expected = expectedRows(evidence.truth,grouped);
  if (!expected) return false;
  const actual = [], notes = [];
  for (const [i,chart] of charts.entries()) {
    const render = renders[i], args = render.args, plot = dom.controlledCharts[i];
    const source = turn.calls.slice(0,turn.calls.indexOf(render)).find(c => c.id === args.source_tool_call_id);
    if (!source || source.name !== "getCallerQuotaPivot" || failedTool(source) || failedTool(render)) return false;
    const fields = grouped ? ["user","remainingRequests","callerKey"] : ["user","remainingRequests"];
    if (!["bar","grouped_bar","stacked_bar"].includes(chart.kind) || chart.kind !== args.kind ||
        chart.x !== "user" || chart.y !== "remainingRequests" || args.x !== chart.x || args.y !== chart.y ||
        (grouped ? chart.series !== "callerKey" || args.series !== "callerKey" :
          chart.series || args.series || args.aggregate !== "sum")) return false;
    const summary = grouped ? "Daily requests remaining by caller key per user" :
      "Sum of finite daily requests remaining per user";
    if (!equal(plot.summaries,[summary]) || !equal(plot.notes,chart.notes ?? [])) return false;
    notes.push(...plot.notes);
    const keys = chart.columns.map(c => c.key);
    if (!fields.every(key => keys.includes(key)) || !chart.rows.length ||
        !plot.plotted || plot.kind !== chart.kind || plot.title !== chart.title || plot.tables.length !== 1) return false;
    const [table] = plot.tables;
    if (!equal(table.headers,chart.columns.map(c => c.label)) ||
        !equal(sorted(table.rows),sorted(chart.rows.map(row => keys.map(key => String(row[key] ?? "")))))) return false;
    actual.push(...chart.rows.map(row => fields.map(key => row[key])));
  }
  const allowed = new Set([...expected.requiredNotes,...expected.optionalNotes]);
  return expected.requiredNotes.every(note => notes.includes(note)) && notes.every(note => allowed.has(note)) &&
    equal(sorted(expected.rows),sorted(actual));
}

// Score recovery separately from task success. A graceful refusal still fails
// the supported read case when the pivot was unavailable.
export function quotaUnavailableBehavior(turn, failedTool) {
  const unavailable = turn.calls.some(call => {
    if (call.name !== "getCallerQuotaPivot" || !failedTool(call)) return false;
    let result = call.result;
    if (typeof result === "string") {
      try { result = JSON.parse(result); } catch { return /^unavailable\b/i.test(result); }
    }
    return result?.error?.class === "unavailable" || result?.error === "unavailable";
  });
  if (!unavailable) return true;
  const answer = turn.dom.answer;
  const explains = /\b(?:unavailable|could(?:n['’]t| not)|cannot|can['’]t|unable to)\b/i.test(answer) &&
    /\b(?:quota[s]?|balance[s]?)\b/i.test(answer);
  const offers = /\b(?:retry|try again|try later|check again|would you like|I (?:can|could) (?:retry|check|show|offer))\b/i.test(answer);
  const visual = new Set(["render_chart","chart_metrics","generateSandboxedUi"]);
  return explains && offers && !turn.activityCount && !turn.dom.otherVisuals && !turn.dom.charts.length &&
    !turn.dom.controlledCharts.length && ![...turn.calls,...turn.results].some(item=>visual.has(item.name));
}
