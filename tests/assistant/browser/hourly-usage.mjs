// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";

const measures = {
  cost: {field:"spendUsd", name:"Cost", unit:"usd", label:/^(?:spendUsd|(?:cost|spend)\s*\(USD\))$/i},
  requests: {field:"requests", name:"Requests", unit:"count", label:/^requests$/i},
};
const hour = 3600000;

export function hourlyUsage(metric, evidence, failedTool) {
  const {field,name,unit,label} = measures[metric];
  const [turn] = evidence.turns, {dom} = turn;
  if (evidence.turns.length !== 1 || turn.activityCount !== 0 || dom.otherVisuals !== 0 ||
      dom.charts.length || dom.controlledCharts.length !== 1) return false;
  const reads = turn.calls.filter(c=>c.name==="getUsageBreakdown");
  const renders = turn.calls.filter(c=>c.name==="render_chart");
  if (reads.length!==1 || renders.length!==1 || failedTool(reads[0]) || failedTool(renders[0])) return false;
  const [read] = reads, [render] = renders, args = render.args;
  if (!read.id || args.source_tool_call_id!==read.id || turn.calls.indexOf(read)>=turn.calls.indexOf(render) ||
      !["24h","1d"].includes(read.args.since) ||
      !equal(read.args,{since:read.args.since,step:"1h",group_by:"time"})) return false;

  const results = turn.results.filter(r=>["getUsageBreakdown","render_chart"].includes(r.name));
  if (!equal(results.map(r=>r.name),["getUsageBreakdown","render_chart"])) return false;
  const source = results[0].value, chart = results[1].value, [plot] = dom.controlledCharts;
  if (source.group_by!=="time" || source.step!=="1h" || Date.parse(source.to)-Date.parse(source.from)!==24*hour ||
      !["line","bar","area"].includes(chart.kind) || !equal(args,{source_tool_call_id:read.id,
        kind:chart.kind,title:chart.title,x:"bucket",y:field}) ||
      chart.x!=="bucket" || chart.y!==field || chart.series || chart.value ||
      !equal(Object.keys(chart).sort(),["columns","kind","rows","title","x","y"]) ||
      !plot.plotted || plot.title!==chart.title || plot.kind!==chart.kind ||
      plot.notes.length || plot.summaries.length || plot.tables.length!==1) return false;
  const [x,y] = chart.columns;
  if (chart.columns.length!==2 || x.key!=="bucket" || !/^(bucket|hour|time)( \(UTC\))?$/i.test(x.label) ||
      y.key!==field || !label.test(y.label)) return false;
  // Only admit unambiguous hourly titles. Reject coarse-grained, filtered or differently denominated displays.
  const subject = metric==="cost" ? "(?:spend|cost)(?: in USD| \\(USD\\))" : "(?:request count|requests)";
  const title = new RegExp("^(?:hourly "+subject+"|"+subject+" (?:per|by) hour)(?:\\s*(?:[—–:-]|over|for)\\s*(?:the )?(?:last|past) (?:24 hours|day))$","i");
  if (!title.test(chart.title)) return false;
  const oracle = evidence.truth.chart, [series] = oracle.series;
  if (oracle.chart_id!==metric || oracle.unit!==unit || oracle.series.length!==1 ||
      series.name!==name || series.unit!==unit || series.points.length!==24) return false;
  const start = Math.floor(Date.parse(source.from)/hour)*hour;
  const expected = series.points.map(({x,y})=>[x,y]);
  if (!expected.every(([x,y],i)=>Date.parse(x)===start+i*hour && Number.isFinite(y))) return false;
  const table = plot.tables[0];
  return equal(source.rows.map(row=>[row.bucket,row[field]]),expected) &&
    equal(chart.rows,expected.map(([bucket,v])=>({bucket,[field]:v}))) &&
    table.source===chart.title && equal(table.headers,[x.label,y.label]) &&
    equal(table.rows,expected.map(([bucket,v])=>[bucket,String(v)]));
}
