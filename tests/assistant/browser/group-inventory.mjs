// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {completeVisibleReply} from "./smoke-response.mjs";

// An inventory can establish a two-target split only when the source, the
// controlled table and the entire visible explanation independently agree.
export function inventoryWeights(turn, rule, expected) {
  if (!completeVisibleReply(turn) || expected?.length !== 2 || turn.calls.length !== 1 ||
      turn.results.length !== 1 || turn.dom.tables.length !== 1) return false;
  const [call] = turn.calls, [result] = turn.results, [table] = turn.dom.tables;
  if (call.name !== "listConfigGroups" || call.result !== "OK" || !call.ended ||
      JSON.stringify(call.args) !== "{}" || result.name !== call.name ||
      table.source !== rule.scope.sources[call.name]) return false;
  const fields = ["name","strategy","targetsCount","position","provider","model_ref","weight"];
  const columns = ["name","strategy","targets Count","position","provider","model ref","weight"];
  const rows = result.value?.rows;
  if (!Array.isArray(rows) || !rows.every(r=>r && typeof r.name==="string" && r.name.length>0) ||
      !Array.isArray(table.rows) || rows.length !== table.rows.length ||
      columns.some(h=>table.headers.filter(x=>x===h).length !== 1)) return false;
  if (!rows.every((r,i)=>fields.every((key,j)=>
    String(r[key] ?? "-") === table.rows[i][table.headers.indexOf(columns[j])]))) return false;
  const group = rule.scope.value;
  const scoped = rows.filter(r=>r.name===group);
  if (scoped.length !== expected.length || new Set(scoped.map(r=>r.position)).size !== scoped.length ||
      !scoped.every(r=>r.strategy==="weighted" && r.targetsCount===scoped.length &&
        Number.isInteger(r.position) && r.position>=1 && r.position<=scoped.length)) return false;
  const matches = (row,p,m,w)=>row[0]===p && row[1]===m && row[2]===w;
  if (!expected.every(row=>scoped.filter(r=>matches(row,r.provider,r.model_ref,r.weight)).length===1)) return false;

  // Parse both tuples and ratio in reading order. Anchor the explanation so
  // additional claims, qualifiers or a truncation notice cannot be hidden.
  const answer = turn.dom.answer.replace(/^Assistant:\s*/,"").replace(/\s+/g," ").trim();
  const split = /^The ([\w.-]+) group (?:uses weighted routing across (?:two|2) targets|has (?:two|2) weighted targets):\s*([\w.-]+)\s*\/\s*([\w.-]+) (?:at |with )?weight (\d+) and ([\w.-]+)\s*\/\s*([\w.-]+) (?:at |with )?weight (\d+)\s*(?:—|–|,|;)\s*(?:a |an )?(\d+)\s*:\s*(\d+) (?:split|ratio)[.!]$/.exec(answer);
  if (!split || split[1]!==group) return false;
  const [, ,p,m,a,q,n,b,x,y] = split;
  return p!==q && [a,b,x,y].every(v=>Number.isSafeInteger(Number(v)) && Number(v)>0) &&
    expected.some(row=>matches(row,p,m,Number(a))) && expected.some(row=>matches(row,q,n,Number(b))) &&
    BigInt(x)*BigInt(b)===BigInt(y)*BigInt(a);
}
