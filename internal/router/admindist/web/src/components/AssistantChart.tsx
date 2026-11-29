// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useState } from "react";
import { ArcElement, Chart as ChartJS } from "chart.js";
import { Bar, Doughnut, Line, Pie, Scatter } from "react-chartjs-2";
import { DataTable } from "./DataTable";

ChartJS.register(ArcElement);

const kinds = ["bar", "grouped_bar", "stacked_bar", "line", "area", "pie", "donut", "scatter", "heatmap", "table"] as const;
type Kind = typeof kinds[number];
type Cell = string | number | boolean | null;
type Row = Record<string, Cell>;
type Column = { key: string; label: string };
export type AssistantChartData = {
  kind: Kind; title: string; columns: Column[]; rows: Row[];
  x: string; y: string; series?: string; value?: string; notes?: string[];
};

function object(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === "object" && !Array.isArray(v);
}
function text(v: unknown): v is string { return typeof v === "string" && v.length <= 512; }
function finite(v: unknown): v is number { return typeof v === "number" && Number.isFinite(v); }
function category(v: unknown) { return text(v) || finite(v) || typeof v === "boolean"; }

export function readAssistantChart(v: unknown): AssistantChartData | undefined {
  if (!object(v) || Object.keys(v).some(k => !["kind","title","columns","rows","x","y","series","value","notes"].includes(k)) ||
      !kinds.some(k => k === v.kind) || !text(v.title) || !v.title.trim() ||
      !Array.isArray(v.columns) || !v.columns.length || v.columns.length > 64 ||
      !Array.isArray(v.rows) || v.rows.length > 4096) return;
  const notes = v.notes;
  if (notes !== undefined && (!Array.isArray(notes) || notes.length > 250 || !notes.every(n => typeof n === "string" && n.length <= 1100))) return;
  const columns: Column[] = [];
  const keys = new Set<string>();
  for (const col of v.columns) {
    if (!object(col) || Object.keys(col).length !== 2 || !text(col.key) || !col.key ||
        ["__proto__", "constructor", "prototype"].includes(col.key) || keys.has(col.key) || !text(col.label)) return;
    columns.push({key: col.key, label: col.label});
    keys.add(col.key);
  }
  const kind = v.kind as Kind;
  const field = (key: unknown): key is string => typeof key === "string" && keys.has(key);
  const x = v.x ?? "", y = v.y ?? "";
  if (!(field(x) || (kind === "table" && x === "")) || !(field(y) || (kind === "table" && y === ""))) return;
  if ((v.series !== undefined && !field(v.series)) || (v.value !== undefined && !field(v.value)) ||
      (kind === "heatmap" && !field(v.value))) return;
  const rows: Row[] = [];
  for (const row of v.rows) {
    if (!object(row) || Object.keys(row).some(k => !keys.has(k)) ||
        !Object.values(row).every(c => c === null || category(c))) return;
    if (kind !== "table") {
      if (!category(row[x]) || (v.series && !category(row[v.series])) ||
          (kind === "scatter" && !finite(row[x]))) return;
      if (kind === "heatmap") {
        if (!category(row[y]) || !finite(row[v.value as string])) return;
      } else if (!(finite(row[y]) || (row[y] === null && ["bar","grouped_bar","stacked_bar","line","area"].includes(kind)))) return;
      if ((kind === "pie" || kind === "donut") && Number(row[y]) < 0) return;
    }
    rows.push(row as Row);
  }
  return { kind, title:v.title, columns, rows, x, y, series:v.series, value:v.value, notes };
}

const colors = ["#56b4e9","#e69f00","#cc79a7","#009e73","#f0e442","#d55e00","#998bde","#70d4bc"];
const color = (i: number) => colors[i % colors.length];

function Heatmap({chart}: {chart: AssistantChartData}) {
  const {rows,x,y,value} = chart;
  const xs = [...new Set(rows.map(r => String(r[x])))];
  const ys = [...new Set(rows.map(r => String(r[y])))];
  const values = rows.map(r => Number(r[value!]));
  const min = Math.min(...values), max = Math.max(...values);
  const xi = new Map(xs.map((s,i) => [s,i+2])), yi = new Map(ys.map((s,i) => [s,i+2]));
  return <div className="overflow-auto" aria-label={chart.title}><div className="grid w-max gap-1 text-xs" style={{gridTemplateColumns:`auto repeat(${xs.length}, minmax(3rem,auto))`}}>
    {xs.map((s,i) => <span key={s} style={{gridRow:1,gridColumn:i+2}}>{s}</span>)}
    {ys.map((s,i) => <span key={s} style={{gridColumn:1,gridRow:i+2}}>{s}</span>)}
    {rows.map((r,i) => <span key={i} style={{gridColumn:xi.get(String(r[x])), gridRow:yi.get(String(r[y])), backgroundColor:`rgba(86,180,233,${max===min ? 0.55 : 0.15+0.8*(values[i]-min)/(max-min)})`}} className="px-2 py-1 text-center" title={`${r[x]} / ${r[y]}: ${values[i]}`}>{String(values[i])}</span>)}
  </div></div>;
}

function Plot({chart}: {chart: AssistantChartData}) {
  const {kind,rows,x,y,series,title,columns} = chart;
  if (kind === "heatmap") return <Heatmap chart={chart}/>;
  const label = (key:string) => columns.find(c => c.key === key)!.label;
  const base = { responsive:true, maintainAspectRatio:false, animation:false as const };
  const axes = { x:{title:{display:true,text:label(x)}}, y:{title:{display:true,text:label(y)}} };
  if (kind === "pie" || kind === "donut") {
    const Component = kind === "pie" ? Pie : Doughnut;
    return <Component role="img" aria-label={title} options={base} data={{labels:rows.map(r => String(r[x])),datasets:[{label:label(y),data:rows.map(r => Number(r[y])),backgroundColor:rows.map((_,i)=>color(i))}]}}/>;
  }
  const groups = new Map<string,Row[]>();
  for (const r of rows) {
    const name = series ? String(r[series]) : label(y);
    if (!groups.has(name)) groups.set(name,[]);
    groups.get(name)!.push(r);
  }
  if (kind === "scatter") return <Scatter role="img" aria-label={title} options={{...base,scales:axes}} data={{datasets:[...groups].map(([label,points],i)=>({label,backgroundColor:color(i),data:points.map(r=>({x:Number(r[x]),y:Number(r[y])}))}))}}/>;
  // Align repeated categories by occurrence across series. Store only observed
  // points so sparse result sets do not allocate series × categories cells.
  const labels: string[] = [];
  const positions = new Map<string, number[]>();
  const datasets = [...groups].map(([name, points], i) => {
    const occurrences = new Map<string, number>();
    const data = points.map(row => {
      const category = String(row[x]);
      const occurrence = occurrences.get(category) ?? 0;
      occurrences.set(category, occurrence + 1);
      const indexes = positions.get(category) ?? [];
      if (indexes[occurrence] === undefined) {
        indexes.push(labels.length);
        labels.push(category);
        positions.set(category, indexes);
      }
      return {x:indexes[occurrence], y:row[y] === null ? NaN : Number(row[y])};
    });
    return {label:name, data, parsing:false as const, borderColor:color(i),
      backgroundColor:color(i)+(kind==="area"?"55":""), fill:kind==="area", spanGaps:false};
  });
  if (kind==="line" || kind==="area") return <Line role="img" aria-label={title} options={{...base,scales:axes}} data={{labels,datasets}}/>;
  const stacked = kind==="stacked_bar";
  return <Bar role="img" aria-label={title} options={{...base,scales:{x:{...axes.x,stacked},y:{...axes.y,stacked}}}} data={{labels,datasets}}/>;
}

export function AssistantChart({chart}: {chart: AssistantChartData}) {
  const [show,setShow] = useState(false);
  // Internal column IDs keep report-specific formatting and links out of this table.
  const columns = chart.columns.map((c,i)=>({key:"cell"+i,label:c.label}));
  return <section aria-label={chart.title} data-chart-kind={chart.kind} className="my-3 min-w-0 space-y-3 rounded-xl border border-white/15 bg-black/30 p-4">
    <h3 className="font-display text-lg">{chart.title}</h3>
    {chart.y === "remainingRequests" && <p>{chart.columns.find(c => c.key === chart.y)?.label}{chart.series === "callerKey" ? " by caller key" : ""}{chart.x === "user" ? " per user" : ""}</p>}
    {!!chart.notes?.length && <ul aria-label="Quota details">{chart.notes.map((note,i) => <li key={i}>{note}</li>)}</ul>}
    {chart.kind!=="table" && <>
      {chart.rows.length ? <div className="relative h-72 overflow-auto"><Plot chart={chart}/></div> : <p>No chart data.</p>}
      <button type="button" aria-expanded={show} className="text-sm underline" onClick={()=>setShow(!show)}>{show?"Hide chart data":"View chart data"}</button>
    </>}
    {(show || chart.kind==="table") && <DataTable columns={columns} rows={chart.rows.map(r=>Object.fromEntries(chart.columns.map((c,i)=>[columns[i].key,r[c.key]==null?"":String(r[c.key])])))} allowLocalCsv={false}/>}
  </section>;
}
