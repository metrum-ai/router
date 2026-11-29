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
  for (const {id,owner,effective} of owners) {
    const u = byKey.get(id);
    if (!u || !id || !owner || !effective?.quota || !effective.source || !effective.scope) return false;
    const q = effective.quota;
    const limit = q.day?.requests ?? 0;
    const unlimited = q.unlimited === true;
    if (u.limit !== limit || (unlimited && limit !== 0)) return false;
    const src = positive(limit) ? effective.origins["day.requests"] : effective;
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
  if (!results.length || !results.every(r => equal(sorted(r.value.rows), sorted(rows)))) return false;
  const tables = turn.dom.tables.filter(t => t.source === "Caller quotas by user");
  const visible = sorted(rows).map(r => {
    const noLimit = r.unlimited ? "Unlimited (explicit)" : "No daily request limit";
    const show = n => n === null ? noLimit : n.toLocaleString("en-US");
    return [r.user,r.callerKey,show(r.dailyRequestLimit),show(r.remainingRequests),r.source,r.scope];
  });
  return tables.length > 0 && tables.every(t => equal(t.headers,c.columns) &&
    equal([...t.rows].sort((a,b)=>a[1].localeCompare(b[1])), visible));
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
