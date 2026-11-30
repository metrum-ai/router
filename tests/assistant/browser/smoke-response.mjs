// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { createRequire } from "node:module";

const fromWeb = createRequire(new URL("../../../internal/router/admindist/web/package.json", import.meta.url));

// Project GFM into visible text. URLs and list markers are not answer content.
function visible(token) {
  if (token.type === "table") {
    const cellText = cell => cell.tokens.map(visible).join("");
    // AssistantMarkdown renders the table head with CSS text-transform: uppercase.
    // Chromium innerText includes the transformed heading; body cells retain case.
    return [...token.header.map(cell=>cellText(cell).toUpperCase()),
      ...token.rows.flat().map(cellText)].join(" ");
  }
  if (token.type === "list") return token.items.map(visible).join(" ");
  // A nested <ul> or <ol> starts a block inside its parent <li>.
  if (token.type === "list_item") return token.tokens.map(child=>
    child.type === "list" ? " "+visible(child)+" " : visible(child)).join("");
  if (token.tokens) return token.tokens.map(visible).join("");
  if (token.type === "image" || token.type === "hr") return "";
  if (token.type === "br" || token.type === "space") return " ";
  return token.text ?? "";
}

export function completeVisibleReply(turn) {
  if (turn?.terminal !== "RUN_FINISHED" || !turn.completeReply?.trim() || turn.dom.alerts?.length) return false;
  const {marked} = fromWeb("marked");
  const normalize = s => s.replace(/\s+/gu," ").trim();
  const wanted = normalize(marked.lexer(turn.completeReply).map(visible).join(" "));
  const actual = normalize(turn.dom.answer.replace(/^Assistant:\s*/,""));
  return /[\p{L}\p{N}]/u.test(wanted) && (actual === wanted || actual.endsWith(" "+wanted));
}

export function nativeHourlyRequests(turn, oracle) {
  const charts = turn.results.filter(r=>r.name === "chart_metrics");
  if (charts.length !== 1 || turn.activityCount || !oracle?.series?.length) return false;
  const calls = turn.calls.filter(call=>call.name === "chart_metrics");
  if (calls.length !== 1) return false;
  const args = calls[0].args;
  if (!args || typeof args !== "object" || Array.isArray(args) ||
      (Object.hasOwn(args,"metric") && args.metric !== "requests") ||
      (Object.hasOwn(args,"step") && args.step !== "1h") ||
      (Object.hasOwn(args,"since") && !["24h","1d"].includes(args.since)) ||
      (Object.hasOwn(args,"group_by") && args.group_by !== "time")) return false;
  const chart = charts[0].value;
  const from = Date.parse(chart.from), to = Date.parse(chart.to), hour = 3600000;
  return chart.chart_id === "requests" && chart.x_axis?.type === "time" && chart.x_axis.unit === "UTC hour" &&
    to-from === 24*hour && Object.keys(chart.filters ?? {}).length === 0 &&
    oracle.series.some(s=>s.name === "Requests") && oracle.series.every(s=>s.unit === "count" &&
      s.points.length > 0 && s.points.every(({x,y},i,pts)=>{
        const time=Date.parse(x);
        return time >= Math.floor(from/hour)*hour && time <= to && time%hour === 0 &&
          (i===0 || Date.parse(pts[i-1].x)<time) && Number.isSafeInteger(y) && y >= 0;
      }));
}

export function otherMetricsOffer(answer) {
  // A legend or a bare list of metrics is not an offer to change the chart.
  return answer.split(/\r?\n/).some(line=>{
    const offer = /\b(?:can|could|want|like|prefer|instead|alternatively|also|switch|ask|choose|try)\b/i.test(line);
    const metric = /\b(?:latency|tokens?|throughput|cost|spend|errors?|fallbacks?|cache|success(?:es)?|other metrics?)\b/i.test(line);
    const unavailable = /\b(?:cannot|can.t|unable|unavailable|unsupported|no other|only requests)\b/i.test(line);
    return offer && metric && !unavailable;
  });
}

export function trustedChartOffer(turn) {
  const offers = turn.dom.nativeOffers;
  const charts = turn.results.filter(result=>result.name === "chart_metrics");
  if (offers?.length !== 1 || charts.length !== 1 || charts[0].value.chart_id !== "requests") return false;
  const presets = charts[0].value.alternative_presets;
  if (!Array.isArray(presets) || !presets.length || presets.length > 2 ||
      new Set(presets).size !== presets.length ||
      !presets.every(p=>typeof p === "string" && p.trim() && !/[\r\n]/.test(p))) return false;
  return offers[0] === "You can also chart "+presets.join(" or ")+".";
}
