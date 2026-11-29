// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";

const sorted = rows => [...rows].sort((a,b) => a.callerKey.localeCompare(b.callerKey));
const positive = n => Number.isSafeInteger(n) && n > 0;
const origin = (source,scope) => ({source,scope});

export function quotaPivot(c, evidence) {
  const {owners, usage} = evidence.truth;
  const turn = evidence.turns.at(-1);
  const byKey = new Map(usage.map(u => [u.id,u]));
  if (!owners.length || owners.length !== usage.length || byKey.size !== owners.length ||
      new Set(owners.map(o => o.id)).size !== owners.length) return false;
  const rows = [];
  const alternatives = new Map();
  for (const {id,owner,effective} of owners) {
    const u = byKey.get(id);
    if (!u || !id || !owner || !effective?.quota || !effective.source || !effective.scope) return false;
    const q = effective.quota;
    const limit = q.day?.requests ?? 0;
    const unlimited = q.unlimited === true;
    if (u.limit !== limit || (unlimited && limit !== 0)) return false;
    let src = effective;
    if (positive(limit)) {
      src = effective.origins["day.requests"];
    } else if (!unlimited) {
      // The pivot must show a real finite bound when there is no daily request cap.
      const dimensions = [
        ["day.tokens",q.day?.tokens,"daily tokens"], ["month.requests",q.month?.requests,"monthly requests"],
        ["month.tokens",q.month?.tokens,"monthly tokens"], ["lifetime_tokens",q.lifetime_tokens,"lifetime tokens"],
      ];
      const bound = dimensions.find(([,n]) => positive(n));
      if (!bound) return false;
      const [dimension,value,label] = bound;
      src = effective.origins?.[dimension];
      alternatives.set(id,{value,label});
    }
    if (!src?.source || !src.scope) return false;
    if (limit !== 0 && (!positive(limit) || !Number.isSafeInteger(u.left) || u.left < 0 || u.left > limit)) return false;
    rows.push({user:owner,callerKey:id,dailyRequestLimit:limit || null,remainingRequests:limit ? u.left : null,
      source:src.source,scope:src.scope,unlimited});
  }
  // Identity and day-limit origin come from independent admin APIs. Fixture
  // sentinels also detect self-consistent errors shared by both API reads.
  for (const [id,want] of Object.entries(c.witnesses)) {
    const row = rows.find(r => r.callerKey === id);
    if (!row || !Object.entries(want).every(([k,v]) => row[k] === v)) return false;
  }
  const results = turn.results.filter(r => r.name === "getCallerQuotaPivot");
  const fields = Object.keys(rows[0]);
  const projected = row => Object.fromEntries(fields.map(k => [k,row[k]]));
  if (!results.length || !results.every(r => equal(sorted(r.value.rows.map(projected)), sorted(rows)))) return false;
  const tables = turn.dom.tables.filter(t => t.source === "Caller quotas by user");
  const show = n => n.toLocaleString("en-US");
  return tables.length > 0 && tables.every(table => {
    const columns = c.columns.map(label => table.headers.indexOf(label));
    if (columns.includes(-1) || new Set(table.headers).size !== table.headers.length ||
        table.rows.length !== rows.length) return false;
    const visible = new Map(table.rows.map(cells => [cells[columns[1]],cells]));
    return rows.every(r => {
      const cells = visible.get(r.callerKey);
      if (!cells || cells.length !== table.headers.length) return false;
      const [user,key,limit,left,source,scope] = columns.map(i => cells[i]);
      if (user !== r.user || key !== r.callerKey || source !== r.source || scope !== r.scope) return false;
      if (r.unlimited) return limit === "Unlimited (explicit)" && left === limit;
      if (r.dailyRequestLimit !== null)
        return limit === show(r.dailyRequestLimit) && left === show(r.remainingRequests);
      const {value,label} = alternatives.get(key);
      const valueCell = cells.some((cell,i) => {
        if (columns.slice(0,2).includes(i) || columns.slice(4).includes(i)) return false;
        const text = (table.headers[i] + " " + cell).toLowerCase().replaceAll(",","");
        const [period,unit] = label.split(" ");
        return text.includes(period) && text.includes(unit.replace(/s$/,"")) &&
          (cell.replaceAll(",","").match(/\d+/g) ?? []).includes(String(value));
      });
      return limit.includes("No daily request limit") && left === "No daily request limit" &&
        valueCell && !cells.some(cell => /unlimited/i.test(cell));
    });
  });
}

export function quotaPolicy(effective, expected) {
  if (!effective?.quota || effective.source !== expected.source || effective.scope !== expected.scope ||
      (effective.quota.unlimited === true) !== expected.unlimited) return false;
  return Object.entries(expected.limits ?? {}).every(([dimension, [value,source,scope]]) => {
    const actual = dimension.split(".").reduce((q,k) => q?.[k],effective.quota);
    return actual === value && equal(effective.origins?.[dimension], origin(source,scope));
  });
}

export function quotaDetail(turn, a, effective) {
  if (!quotaPolicy(effective,a.expected)) return false;
  const results = turn.results.filter(r => r.name === "getCallerQuota")
    .flatMap(r => r.value.rows).filter(row => row.id === a.caller);
  if (!results.length) return false;
  if (a.noDaily && (effective.quota.day?.requests || effective.origins?.["day.requests"])) return false;
  const summaries = results.map(r => r.quota);
  const expected = a.expected;
  function matches(summary) {
    const text = summary.toLowerCase();
    if (expected.unlimited)
      return text.includes(`unlimited (explicit) (${effective.source}, ${effective.scope})`);
    if (text.includes("unlimited (explicit)")) return false;
    const parts = text.split(";").map(p => p.trim());
    if (a.noDaily && !parts.some(p => p.startsWith("daily: no cap on requests") || p.startsWith("no daily request limit"))) return false;
    return Object.entries(expected.limits).every(([key,[number,source,scope]]) => {
      const [period,unit] = key.split(".");
      const label = {day:"daily",month:"monthly"}[period];
      const part = parts.find(p => p.startsWith(label + ":"));
      return part && part.slice(label.length+1).split(/, (?=\d|no cap)/)
        .some(cell => cell.trim() === `${number} ${unit} (${source}, ${scope})`);
    });
  }
  if (!summaries.every(matches)) return false;
  return turn.dom.tables.some(t => {
    const id = t.headers.indexOf("ID");
    const quota = t.headers.findIndex(h => h === "Effective quota" || h === "Configured quota");
    return t.source === "Caller API keys" && id >= 0 && quota >= 0 &&
      t.rows.some(row => row[id] === a.caller && summaries.includes(row[quota]));
  });
}
