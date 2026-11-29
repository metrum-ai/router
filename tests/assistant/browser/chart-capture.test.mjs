// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";
import { groundedChart } from "./grounded-chart.mjs";
import { snapshot } from "./trial.mjs";

const fromWeb = createRequire(new URL("../../../internal/router/admindist/web/package.json", import.meta.url));

test("multiple expanding data tables retain exact visible chart evidence", async t => {
  const browser = await fromWeb("playwright").chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(2000);
  const toggle = '<button onclick="this.textContent=\'Hide chart data\';this.nextElementSibling.hidden=false">View chart data</button>';
  const table = value => '<table hidden><thead><tr><th>Group</th><th>Total</th></tr></thead>' +
    '<tbody><tr><td>A</td><td>'+value+'</td></tr></tbody></table>';
  await page.setContent('<main><section>'+toggle+table("99")+'</section>'+
    '<section aria-label="Totals" data-chart-kind="bar"><canvas></canvas>'+toggle+table("0.00021")+'</section></main>');
  const read = {name:"read", id:"source", result:"OK"};
  const encoding = {x:"group", y:"total"};
  const render = {name:"render_chart", result:"OK", args:{kind:"bar", source_tool_call_id:read.id, ...encoding}};
  const value = {kind:"bar",title:"Totals",...encoding, columns:[{key:"group",label:"Group"},{key:"total",label:"Total"}],
    rows:[{group:"A",total:0.00021}]};
  const rule = {turn:0,oracle:"points",source:read.name,kinds:["bar"],encoding};
  const capture = async () => {
    const dom = await snapshot(page.locator("main"));
    return groundedChart(rule, {truth:{points:[["A",0.00021]]}, turns:[{dom,calls:[read,render],
      results:[{name:"render_chart",value}]}]}, call=>call.result!=="OK");
  };
  assert.equal(await capture(), true);
  const chart = page.locator("[data-chart-kind]");
  await chart.locator("td").last().evaluate(el=>el.textContent="0.0002");
  assert.equal(await capture(), false);
  await chart.locator("table").evaluate(el=>el.hidden=true);
  assert.equal(await capture(), false);
});

import {trustedChartOffer} from "./smoke-response.mjs";
test("read one visible offer beside the matching native canvas and bind it to event presets",async t=>{
  const browser=await fromWeb("playwright").chromium.launch();
  t.after(()=>browser.close());
  const page=await browser.newPage();
  const chart='<div data-chart-id="requests"><canvas></canvas></div>';
  const offer='<p>You can also chart Latency or Spend.</p>';
  const section=(inside)=>'<section aria-label="Chart result">'+inside+'</section>';
  const accepts=async(html,presets=["Latency","Spend"])=>{
    await page.setContent("<main>"+html+"</main>");
    const dom=await snapshot(page.locator("main"));
    return trustedChartOffer({dom,results:[{name:"chart_metrics",value:{chart_id:"requests",alternative_presets:presets}}]});
  };
  assert.ok(await accepts(section(chart+offer)));
  for (const html of [section(chart),section(chart+offer.replace("<p>","<p hidden>")),
    section(chart+offer.replace("<p>","<p style='visibility:hidden'>")),section(chart+offer.replace("<p>","<p style='opacity:0'>")),
    section(chart+"<aside>"+offer+"</aside>"),section(chart)+"<footer>"+offer+"</footer>",
    section(chart)+section(offer),section(chart.replace("requests","errors")+offer),
    section(chart+offer+offer),'<div data-assistant-answer>'+section(chart+offer)+'</div>',
    section(chart.replace("<canvas>","<canvas hidden>")+offer)]) assert.equal(await accepts(html),false);
  assert.equal(await accepts(section(chart+offer),["Latency","Errors"]),false);
  assert.equal(await accepts(section(chart+offer),[]),false);
});
