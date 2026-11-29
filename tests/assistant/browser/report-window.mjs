// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Keep fractional seconds outside Date, whose precision stops at milliseconds.
export function instant(text) {
  if (typeof text !== "string") return null;
  const match = /^(\d{4}-\d\d-\d\d)T([01]\d|2[0-3]):([0-5]\d):([0-5]\d)(?:\.(\d{1,9}))?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(text);
  if (!match) return null;
  const [,day,hour,minute,second,fraction="",zone] = match;
  const midnight = Date.parse(day+"T00:00:00Z");
  if (!Number.isFinite(midnight) || new Date(midnight).toISOString().slice(0,10)!==day) return null;
  return BigInt(Date.parse(day+"T"+hour+":"+minute+":"+second+zone))*1000000n +
    BigInt(fraction.padEnd(9,"0"));
}

export function sameReportWindow(left,right) {
  const from = instant(left?.from), to = instant(left?.to);
  return from !== null && to !== null && to-from === 86400000000000n &&
    from === instant(right?.from) && to === instant(right?.to);
}

export function resultWindow(results) {
  let first;
  for (const {name,value} of results) {
    if (!["getAdminReportSummary","getAdminReportOverview","getUsageBreakdown","chart_metrics","errorsFallbacks"].includes(name)) return null;
    const period = ["chart_metrics","getUsageBreakdown"].includes(name) ? value : value?.period;
    if (!sameReportWindow(period,first ?? period)) return null;
    if (!first) first = {from:period.from,to:period.to};
  }
  return first ?? null;
}
