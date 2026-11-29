// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {isDeepStrictEqual as equal} from "node:util";
import {neutral, spendProse, stripUsageWindow} from "./visible-fields.mjs";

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
  if ((v.population!==undefined && v.population!=="requests_with_provider_and_upstream_model") ||
      v.group_by!=="provider_upstream_model" || v.step!=="total" || Date.parse(v.to)-Date.parse(v.from)!==86400000 ||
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
  let answer=dom.answer;
  if (v.population==="requests_with_provider_and_upstream_model") {
    // The handler excludes missing provider/model pairs before grouping.
    // Consume a standalone population statement only for this exact projection.
    answer=answer.replace(/^(?:These totals cover requests with both a provider and an upstream model recorded|This covers requests with a recorded provider and upstream model)\.[ \t]*$/gim,"");
  }
  // Keep all reported fractional digits. Date.parse would discard sub-millisecond differences.
  if ([v.from,v.to].every(bound=>/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{1,9}Z$/.test(bound))) {
    const utc=bound=>bound.replace("T"," ").slice(0,-1);
    answer=answer.replace("(UTC), "+utc(v.from)+"–"+utc(v.to)+":"," ");
  }
  let prose=stripUsageWindow(answer,v.from,v.to)
    .replace(/\bgrouped by (provider|upstream model) (?:and|then) (provider|upstream model)\b/gi,
      (claim,a,b)=>a.toLowerCase()!==b.toLowerCase() ? " " : claim)
    .replace(/\bscope:\s*|\bwindow\b/gi," ");
  // Bind population claims to the same identified pairs and positive spend
  // predicate that the user sees in the validated table.
  const smallCounts = ["zero","one","two","three","four","five","six","seven","eight","nine","ten"];
  prose=prose.replace(/\b(all )?(\d+|zero|one|two|three|four|five|six|seven|eight|nine|ten) provider\/model combinations (?:had|incurred) spend\b/gi,
    (claim,all,word)=>{
      const n=/^\d+$/.test(word) ? Number(word) : smallCounts.indexOf(word.toLowerCase());
      return n===positive.length && (!all || identified.length===n) ? " " : claim;
    });
  // A formatting explanation can describe the observed amounts, but cannot
  // establish a billing precision beyond the values in the source.
  const decimals = value => (String(value).split(".")[1] ?? "").length;
  // Bind each precision claim separately to its subject and to observed values.
  prose=prose.replace(/\b(source|displayed|values)\s+((?:reports?|reported|costs?|above|are|shown|padded|formatted|to|with|at)\s+)+(three|six|\d+) decimal places\b/gi,
    (claim,subject,_words,places)=>{
      const n=({three:3,six:6})[places.toLowerCase()] ?? Number(places);
      const correct=subject.toLowerCase()==="source" ? positive.every(([,v])=>decimals(v)===n) :
        answers.every(t=>t.rows.every(r=>decimals(r[t.headers.findIndex(h=>/cost \(usd\)$/i.test(h))])===n));
      return correct ? " " : claim;
    });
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
