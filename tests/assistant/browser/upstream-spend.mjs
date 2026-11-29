// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {isDeepStrictEqual as equal} from "node:util";
import {neutral, spendProse} from "./visible-fields.mjs";

const sorted=rows=>rows.map(r=>JSON.stringify(r)).sort();
const matches=(rows,want)=>equal(sorted(rows),sorted(want));
const pair=(p,m)=>[p,m].every(id=>typeof id==="string" && id.trim()===id && id && !id.includes("/")) ? p+"/"+m : null;
const tuples=rows=>rows.map(r=>[pair(r.provider,r.upstreamModel),r.spendUsd]);

export function upstreamSpend(turn,want,failed) {
  if (!want?.length || new Set(want.map(([k])=>k)).size!==want.length ||
      want.some(([k,v])=>k.split("/").length!==2 || !Number.isFinite(v) || v<0)) return false;
  // This projection omits requests without an identified upstream. Only a
  // verified zero-cost unassigned sentinel can be absent from the census.
  const identified=want.filter(([k,v])=>k!=="unknown/unknown" || v!==0);
  if (identified.some(([key])=>key.split("/").some(id=>!id.trim() || id==="unknown"))) return false;
  const positive=identified.filter(([,v])=>v>0);
  const [read,render]=turn.calls, [source,chart]=turn.results;
  if (!positive.length || !read?.id || read.name!=="getUsageBreakdown" || failed(read) ||
      !equal({...read.args,step:read.args.step??"total"},{group_by:"provider_upstream_model",step:"total",since:"24h"}) ||
      source?.name!==read.name || turn.calls.length!==(render?2:1) || turn.results.length!==turn.calls.length) return false;
  const v=source.value;
  if (v.group_by!=="provider_upstream_model" || v.step!=="total" || Date.parse(v.to)-Date.parse(v.from)!==86400000 ||
      v.rows.some(r=>"modelGroup" in r || "bucket" in r) || !matches(tuples(v.rows),identified)) return false;
  const dom=turn.dom, plots=dom.controlledCharts??[], supplemental=dom.tables.filter(t=>t.source!=="assistant-answer");
  if (dom.charts.length || dom.otherVisuals || turn.activityCount || plots.length!==(render?1:0) || supplemental.length!==plots.length) return false;
  if (render) {
    const c=chart.value, [plot]=plots;
    if (render.name!=="render_chart" || failed(render) || chart.name!==render.name || render.args.source_tool_call_id!==read.id ||
        render.args.kind!=="table" || c.kind!=="table" || render.args.x!==c.x || render.args.y!==c.y ||
        c.series || c.value || c.rows.some(r=>"modelGroup" in r) || c.x!=="provider" || c.y!=="spendUsd" || !matches(tuples(c.rows),identified) ||
        !equal(c.columns.map(col=>col.key).sort(),["provider","spendUsd","upstreamModel"]) ||
        c.columns.some(col=>col.label!==col.key) || !plot.plotted || plot.kind!==c.kind || plot.title!==c.title ||
        !neutral(c.title.replace(/\blast 24 hours\b/gi,""),"provider/model provider upstream model spend cost total usd by and for the".split(" ")) || render.args.title!==c.title || plot.tables.length!==1 || plot.notes.length || plot.summaries.length ||
        !equal(plot.tables[0],supplemental[0]) || !equal(supplemental[0].headers,c.columns.map(col=>col.label)) ||
        !equal(supplemental[0].rows,c.rows.map(row=>c.columns.map(col=>String(row[col.key]))))) return false;
  }
  const answers=dom.tables.filter(t=>t.source==="assistant-answer");
  if (!answers.length) return false;
  for (const t of answers) {
    const headers=t.headers.map(h=>h.toLowerCase());
    const p=headers.indexOf("provider"), m=headers.findIndex(h=>/^(upstream )?model$/.test(h)), cost=headers.findIndex(h=>/^(total )?cost \(usd\)$/.test(h));
    if (headers.length!==3 || [p,m,cost].includes(-1)) return false;
    const rows=t.rows.map(row=>{
      const key=pair(row[p],row[m]), value=row[cost]?.replace(/^\$/,"");
      const amount=positive.find(([k])=>k===key)?.[1];
      if (amount===undefined || !/^\d+\.\d{6,}$/.test(value) ||
          value.replace(".","").replace(/^0+/,"")!==decimalDigits(amount,value.split(".")[1].length)) return [key,null];
      return [key,amount];
    });
    if (!matches(rows,positive)) return false;
  }
  let prose=dom.answer;
  const stamp=s=>new Date(s).toISOString().replace("T"," ");
  for (const width of [19,16]) prose=prose.replace(stamp(v.from).slice(0,width)+"–"+stamp(v.to).slice(0,width)+" UTC","");
  if (/\d{4}-\d\d-\d\d/.test(prose)) return false;
  return spendProse(prose,answers,want);
}

// Scale the oracle's shortest decimal representation without rounding.
function decimalDigits(number, places) {
  const [coeff,exp="0"]=String(number).split("e");
  const [whole,frac=""]=coeff.split(".");
  const zeros=places+Number(exp)-frac.length;
  return zeros<0 ? null : (whole+frac+"0".repeat(zeros)).replace(/^0+/,"");
}
