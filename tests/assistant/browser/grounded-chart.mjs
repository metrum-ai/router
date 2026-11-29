// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";

function sameRows(a, b) {
  const sorted = rows => rows.map(row => JSON.stringify(row)).sort();
  return equal(sorted(a),sorted(b));
}

// The oracle supplies tuples from an authenticated independent GET, in encoding
// order. The visible table must additionally match every column of the wire DTO.
export function groundedChart(rule, evidence, failedTool) {
  const turn = evidence.turns[rule.turn];
  const expected = evidence.truth[rule.oracle];
  if (!turn || !Array.isArray(expected) || !expected.length) return false;
  const accepted = rule.alternatives ?? [{source:rule.source, encoding:rule.encoding}];
  const results = turn.results.filter(r => r.name === "render_chart");
  const renders = turn.calls.filter(c => c.name === "render_chart" && !failedTool(c));
  if (results.length !== 1 || renders.length !== 1) return false;
  const chart = results[0].value, render = renders[0];
  const source = turn.calls.slice(0,turn.calls.indexOf(render)).find(c =>
    c.id === render.args.source_tool_call_id && !failedTool(c));
  if (!source || !rule.kinds.includes(chart.kind) || chart.kind !== render.args.kind) return false;
  const binding = accepted.find(option => option.source === source.name &&
    Object.entries(option.encoding).every(([key,field])=>chart[key]===field && render.args[key]===field));
  if (!binding) return false;
  const fields = binding.fields ?? Object.values(binding.encoding);
  const tuples = chart.rows.map(row => fields.map(field => row[field]));
  const rounded = rows => rows.map(row=>row.map(v=>typeof v==="number" ? Number(v.toFixed(12)) : v));
  if (!sameRows(rounded(tuples),rounded(expected))) return false;
  if (rule.descending && (render.args.sort !== "desc" ||
      chart.rows.some((r,i)=>i && chart.rows[i-1][chart.y]<r[chart.y]))) return false;
  const [plot,...others] = turn.dom.controlledCharts;
  if (!plot || others.length || !plot.plotted || plot.title !== chart.title || plot.kind !== chart.kind ||
      plot.tables.length !== 1) return false;
  const table = plot.tables[0];
  if (rule.descending) {
    const y = chart.columns.findIndex(c=>c.key===chart.y);
    if (y<0 || table.rows.some((row,i)=>i && Number(table.rows[i-1][y]) < Number(row[y]))) return false;
  }
  return equal(table.headers,chart.columns.map(c=>c.label)) &&
    sameRows(table.rows,chart.rows.map(row=>chart.columns.map(c=>String(row[c.key] ?? ""))));
}

function normalized(value) {
  return String(value ?? "").toLowerCase().replace(/[^a-z0-9]/g,"");
}

function cell(value, expected) {
  if (typeof expected === "number") {
    const text = value.trim().replace(/^\$/, "").replaceAll(",", "");
    return text.length > 0 && Number.isFinite(Number(text)) && Number(text) === expected;
  }
  if (typeof expected === "boolean") return (expected ? ["yes","true","supported"] :
    ["no","false","unsupported","not configured"]).includes(value.trim().toLowerCase());
  if (expected === "") return ["","—","–","-","not configured","none"].includes(value.trim().toLowerCase());
  return value === expected;
}

export function catalogRows(rule, evidence) {
  const expected = evidence.truth[rule.oracle];
  if (!Array.isArray(expected) || !expected.length ||
      expected.some(row=>row.length!==rule.columns.length || row.some(v=>v==null))) return false;
  const actual = [];
  const turn = evidence.turns.at(-1);
  const scope = rule.scope;
  // Only a name returned by a host read can establish an unrelated scope.
  const knownScopes = new Set();
  if (scope) {
    for (const {name,value} of turn.results ?? []) {
      if (!Object.hasOwn(scope.sources,name)) continue;
      for (const row of value.rows ?? []) {
        const id = row[scope.field];
        if (typeof id === "string" && id.trim()) knownScopes.add(id);
      }
    }
  }
  for (const table of turn.dom.tables) {
    const headers = table.headers.map(normalized);
    const indices = rule.columns.map(aliases=>headers.findIndex(h=>aliases.some(a=>normalized(a)===h)));
    if (indices.includes(-1) || new Set(indices).size !== indices.length) continue;
    // A second matching column could otherwise conceal a contradictory value.
    if (rule.columns.some(aliases=>headers.filter(h=>aliases.some(a=>normalized(a)===h)).length !== 1)) return false;
    let scopeIndex = -1;
    if (scope) {
      const aliases = new Set(scope.headers.map(normalized));
      // A bare "name" is a group name only on the host's group tables.
      if (Object.values(scope.sources).includes(table.source)) aliases.add(normalized(scope.field));
      const matches = headers.flatMap((h,i)=>aliases.has(h) ? [i] : []);
      if (matches.length > 1) return false;
      scopeIndex = matches[0] ?? -1;
    }
    for (const row of table.rows) {
      if (scopeIndex >= 0) {
        const id = row[scopeIndex];
        if (typeof id !== "string" || !id.trim()) return false;
        const relevant = scope.project
          ? id === "*" || id === scope.project || id.startsWith(scope.project + "/")
          : id === scope.value;
        if (!relevant) {
          if (!knownScopes.has(id)) return false;
          continue;
        }
      }
      actual.push(indices.map(i=>row[i]));
    }
  }
  // A detail and an inventory can repeat the same row. Both must agree with the oracle.
  const matches = (row,want)=>row.every((v,i)=>typeof v==="string" && cell(v,want[i]));
  return expected.every(want=>actual.some(row=>matches(row,want))) &&
    actual.every(row=>expected.some(want=>matches(row,want)));
}
