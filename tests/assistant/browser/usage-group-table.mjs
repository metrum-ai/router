// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";
import { neutral, stripUsageWindow } from "./visible-fields.mjs";
import { groundedChart } from "./grounded-chart.mjs";

export function usageGroupTable(evidence, failedTool) {
  const [turn] = evidence.turns;
  const want = evidence.truth.groups;
  if (evidence.turns.length !== 1 || !Array.isArray(want) || want.length < 2 ||
      !want.every(([k,v])=>typeof k==="string" && Number.isSafeInteger(v) && v>=0)) return false;
  const [read,render] = turn.calls;
  if (turn.calls.length!==(render ? 2 : 1) || !read || read.name!=="getUsageBreakdown" || (render && render.name!=="render_chart") ||
      failedTool(read) || (render && failedTool(render)) || read.args.since!=="24h" || read.args.group_by!=="model_group" ||
      (read.args.step ?? "total")!=="total" || Object.keys(read.args).some(k=>!["since","step","group_by"].includes(k))) return false;
  const [source,chart] = turn.results;
  if (turn.results.length!==turn.calls.length || source.name!==read.name || (render && chart.name!==render.name)) return false;
  const v=source.value;
  const ordered=rows=>rows.map(r=>JSON.stringify(r)).sort();
  const matches=rows=>equal(ordered(rows),ordered(want));
  if (v.group_by!=="model_group" || v.step!=="total" || Date.parse(v.to)-Date.parse(v.from)!==86400000 ||
      !Array.isArray(v.rows) || v.rows.some(r=>Object.keys(r).some(k=>!["modelGroup","requests","errors","tokens","spendUsd"].includes(k)) ||
        typeof r.modelGroup!=="string" || !r.modelGroup.trim() || ![r.requests,r.errors,r.tokens].every(n=>Number.isSafeInteger(n) && n>=0) ||
        !Number.isFinite(r.spendUsd) || r.spendUsd<0) ||
      !matches(v.rows.map(r=>[r.modelGroup,r.requests]))) return false;
  if (render && (!groundedChart({turn:0,oracle:"groups",kinds:["table"],source:read.name,encoding:{x:"modelGroup",y:"requests"}},evidence,failedTool) ||
      !matches(chart.value.rows.map(r=>[r.modelGroup,r.requests])))) return false;

  // Check semantic headers independently of the chart's own labels. Duplicates,
  // partial tables, and competing markdown values cannot hide a wrong count.
  const plots=turn.dom.controlledCharts ?? [];
  if (plots.length!==(render ? 1 : 0) || turn.dom.charts.length || turn.activityCount || turn.dom.otherVisuals) return false;
  const tables=[...turn.dom.tables,...plots.flatMap(p=>p.tables)];
  const host=tables.filter(t=>t.source==="Usage by model group");
  if (host.length>1 || (!render && host.length!==1)) return false;
  if (host.length) {
    const [table]=host;
    if (!equal(table.headers,["Model group","Requests","Errors","Tokens","Spend (USD)"]) ||
        !equal(ordered(table.rows),ordered(v.rows.map(r=>[r.modelGroup,r.requests,r.errors,r.tokens,r.spendUsd].map(String))))) return false;
  }
  const title=chart?.value.title ?? "";
  let prose=turn.dom.answer.replace(/^Assistant:\s*/i,"").replace("[Table: "+title+"]","")+" "+title;
  for (const t of tables.filter(t=>t.source==="assistant-answer")) {
    prose=prose.replace([t.headers.map(h=>h.toUpperCase()),...t.rows].map(r=>r.join("\t")).join("\n"),"");
  }
  prose=stripUsageWindow(prose,v.from,v.to);
  const total=want.reduce((n,row)=>n+row[1],0);
  prose=prose.replace(/\blast 24 hours\b/gi," ").replace(new RegExp("\\b"+total+" requests total\\b","gi")," ");
  // Narrative counts must retain the same group/value binding as the table.
  for (const [group,requests] of want) {
    const name=group.replace(/[.*+?^${}()|[\]\\]/g,"\\$&");
    const claim=new RegExp("(?<![\\w./-])"+name+"(?: group)? had "+requests+"(?: requests)?(?![\\w/-]|\\.\\d)","g");
    prose=prose.replace(claim," ");
  }
  prose=prose.replace(/\bthe table shows all model groups returned\b/gi," ");
  if (!neutral(prose,"requests by model group for the over covers scope total from interval utc time window through to view rendered table shows in were and".split(" "))) return false;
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
