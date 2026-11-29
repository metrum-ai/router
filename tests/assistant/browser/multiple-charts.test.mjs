// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { snapshot } from "./trial.mjs";

const fromWeb = createRequire(new URL("../../../internal/router/admindist/web/package.json", import.meta.url));

test("snapshot expands each chart and captures its own visible data", async t => {
  const browser = await fromWeb("playwright").chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(2000);
  await page.setContent("<article>" + ["Alpha", "Beta", "Gamma"].map((label, i) =>
    `<section aria-label="${label}" data-chart-kind="bar">
       <button onclick="this.textContent='Hide chart data';this.nextElementSibling.hidden=false">View chart data</button>
       <table hidden><tbody><tr><td>${i}</td></tr></tbody></table>
     </section>`).join("") + "</article>");
  const dom = await snapshot(page.locator("article"));
  assert.deepEqual(dom.controlledCharts.map(chart => [chart.title, chart.tables[0].rows]),
    [["Alpha", [["0"]]], ["Beta", [["1"]]], ["Gamma", [["2"]]]]);
});
