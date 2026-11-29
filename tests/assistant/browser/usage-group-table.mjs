// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";
import { neutral } from "./visible-fields.mjs";
import { groundedChart } from "./grounded-chart.mjs";

export function usageGroupTable(evidence, failedTool) {
  const [turn] = evidence.turns;
  const want = evidence.truth.groups;
  if (evidence.turns.length !== 1 || !Array.isArray(want) || want.length < 2 ||
      !want.every(([k,v])=>typeof k==="string" && Number.isSafeInteger(v) && v>=0)) return false;
  const [read,render] = turn.calls;
  if (turn.calls.length!==2 || read.name!=="getUsageBreakdown" || render.name!=="render_chart" ||
      failedTool(read) || failedTool(render) || read.args.since!=="24h" || read.args.group_by!=="model_group" ||
      (read.args.step ?? "total")!=="total" || Object.keys(read.args).some(k=>!["since","step","group_by"].includes(k))) return false;
  const [source,chart] = turn.results;
  if (turn.results.length!==2 || source.name!==read.name || chart.name!==render.name) return false;
  const v=source.value;
  const ordered=rows=>rows.map(r=>JSON.stringify(r)).sort();
  const matches=rows=>equal(ordered(rows),ordered(want));
  if (v.group_by!=="model_group" || v.step!=="total" || Date.parse(v.to)-Date.parse(v.from)!==86400000 ||
      !matches(v.rows.map(r=>[r.modelGroup,r.requests]))) return false;
  if (!groundedChart({turn:0,oracle:"groups",kinds:["table"],source:read.name,encoding:{x:"modelGroup",y:"requests"}},evidence,failedTool) ||
      !matches(chart.value.rows.map(r=>[r.modelGroup,r.requests]))) return false;

  // Check semantic headers independently of the chart's own labels. Duplicates,
  // partial tables, and competing markdown values cannot hide a wrong count.
  const tables=[...turn.dom.tables,...turn.dom.controlledCharts[0].tables];
  let prose=turn.dom.answer.replace(/^Assistant:\s*/i,"").replace("[Table: "+chart.value.title+"]","")+" "+chart.value.title;
  for (const t of tables.filter(t=>t.source==="assistant-answer")) {
    prose=prose.replace([t.headers.map(h=>h.toUpperCase()),...t.rows].map(r=>r.join("\t")).join("\n"),"");
  }
  for (const timestamp of [v.from,v.to]) {
    const date=new Date(timestamp);
    const iso=date.toISOString().replace("T"," ");
    const month=date.toLocaleString("en-US",{month:"short",timeZone:"UTC"});
    for (const stamp of [iso.slice(0,19),iso.slice(0,16),month+" "+date.getUTCDate()+", "+iso.slice(11,16)]) {
      prose=prose.replaceAll(stamp," ");
    }
  }
  const total=want.reduce((n,row)=>n+row[1],0);
  prose=prose.replace(/\blast 24 hours\b/gi," ").replace(new RegExp("\\b"+total+" requests total\\b","gi")," ");
  if (!neutral(prose,"requests by model group for the over interval utc time window through to view rendered table".split(" "))) return false;
  return tables.every(table=>{
    const headers=table.headers.map(h=>h.toLowerCase().replace(/^requests \(last 24 hours\)$/,"requests").replaceAll(" ",""));
    const key=headers.indexOf("modelgroup"), count=headers.indexOf("requests");
    if (key<0 || count<0 || new Set(headers).size!==headers.length) return false;
    return matches(table.rows.map(row=>{
      const value=row[count];
      return [row[key],/^(?:0|[1-9]\d*|[1-9]\d{0,2}(?:,\d{3})+)$/.test(value) ? Number(value.replaceAll(",","")) : null];
    }));
  });
}
