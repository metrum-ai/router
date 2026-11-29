// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {isDeepStrictEqual as equal} from "node:util";
import {neutral} from "./visible-fields.mjs";

const positiveCount = n=>Number.isSafeInteger(n) && n>=0;
const sorted = rows=>rows.map(row=>JSON.stringify(row)).sort();

function providerTotals(chart) {
  if (chart.chart_id!=="provider_tokens" || chart.unit!=="tokens" ||
      !equal(chart.series.map(s=>s.name),["Input Tokens","Output Tokens","Total Tokens"])) return;
  const totals=new Map();
  for (const series of chart.series) {
    const seen=new Set();
    if (series.unit!=="tokens" || !series.points.length) return;
    for (const {x,y} of series.points) {
      if (typeof x!=="string" || seen.has(x) || !positiveCount(y)) return;
      seen.add(x);
      if (x==="unknown/unknown" && y===0) continue;
      // Fail closed on unassigned or ambiguous provider/model identities.
      const parts=x.split("/");
      if (parts.length!==2 || !parts.every(Boolean) || parts[0]==="unknown") return;
      if (series.name==="Total Tokens") totals.set(parts[0],(totals.get(parts[0])??0)+y);
    }
    if (!equal([...seen].sort(),chart.series[2].points.map(p=>p.x).sort())) return;
  }
  if (totals.size && [...totals.values()].every(positiveCount)) return [...totals];
}

export function providerTokenBars(evidence,failed) {
  const [turn]=evidence.turns;
  const want=providerTotals(evidence.truth.chart);
  if (!want || evidence.turns.length!==1 || turn.activityCount || turn.dom.otherVisuals || turn.dom.charts.length) return false;
  const [read,render]=turn.calls, [source,result]=turn.results;
  if (turn.calls.length!==2 || turn.results.length!==2 || failed(read) || failed(render) ||
      read.name!=="getUsageBreakdown" || render.name!=="render_chart" || source.name!==read.name || result.name!==render.name ||
      !equal({...read.args,step:read.args.step??"total"},{since:"24h",group_by:"provider",step:"total"})) return false;
  const v=source.value, chart=result.value, args=render.args;
  const matches=rows=>equal(sorted(rows),sorted(want));
  if (v.group_by!=="provider" || v.step!=="total" || Date.parse(v.to)-Date.parse(v.from)!==86400000 ||
      !matches(v.rows.map(r=>[r.provider,r.tokens])) || !read.id || args.source_tool_call_id!==read.id ||
      chart.kind!=="bar" || chart.x!=="provider" || chart.y!=="tokens" || chart.series || chart.value ||
      args.kind!==chart.kind || args.x!==chart.x || args.y!==chart.y || args.title!==chart.title ||
      Object.keys(args).some(k=>!["source_tool_call_id","kind","title","x","y","aggregate","sort"].includes(k)) ||
      ![undefined,"sum","none"].includes(args.aggregate) || !matches(chart.rows.map(r=>[r.provider,r.tokens])) ||
      !equal(chart.columns,[{key:"provider",label:"provider"},{key:"tokens",label:"tokens"}])) return false;
  const [plot]=turn.dom.controlledCharts;
  if (turn.dom.controlledCharts.length!==1 || plot.kind!=="bar" || !plot.plotted || plot.title!==chart.title ||
      plot.notes.length || plot.summaries.length || plot.tables.length!==1) return false;
  const [table]=plot.tables;
  if (table.source!==chart.title || !equal(table.headers,["provider","tokens"]) ||
      !equal(table.rows,chart.rows.map(r=>[r.provider,String(r.tokens)]))) return false;

  let prose=turn.dom.answer.replace(/^Assistant:\s*/i,"").replace("[Chart: "+chart.title+"]","")+" "+chart.title;
  for (const t of turn.dom.tables) {
    if (t.source!== "assistant-answer") {
      if (!equal(t,table)) return false;
      continue;
    }
    if (!equal(t.headers.map(h=>h.toLowerCase()),["provider","tokens"]) ||
        !matches(t.rows.map(([k,n])=>[k,/^(?:\d+|[1-9]\d{0,2}(?:,\d{3})+)$/.test(n)?Number(n.replaceAll(",","")):null]))) return false;
    prose=prose.replace([t.headers.map(h=>h.toUpperCase()),...t.rows].map(r=>r.join("\t")).join("\n"),"");
  }
  for (const [id,n] of want) {
    const escape=s=>s.replace(/[.*+?^${}()|[\]\\]/g,"\\$&");
    const counts=[String(n),n.toLocaleString("en-US")].map(escape).join("|");
    prose=prose.replace(new RegExp("(?<![\\w.-])"+escape(id)+"\\s*[:—]\\s*(?:"+counts+") tokens\\b","g")," ");
  }
  for (const stamp of [v.from,v.to]) {
    const iso=new Date(stamp).toISOString().replace("T"," ");
    prose=prose.replaceAll(iso.slice(0,19)," ").replaceAll(iso.slice(0,16)," ");
  }
  return neutral(prose.replace(/\blast 24 hours\b/gi," ").replaceAll(";"," "),
    "token tokens usage by provider over the utc chart shows total per for to full available breakdown interval".split(" "));
}
