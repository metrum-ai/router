// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import { evaluate } from "./assertions.mjs";
import { snapshot } from "./trial.mjs";

const fromWeb = createRequire(new URL("../../../internal/router/admindist/web/package.json", import.meta.url));
const spec = JSON.parse(await readFile(new URL("../cases/users-keys-quotas.yaml", import.meta.url)));

test("controlled grouped pivot reconciles every caller with independent quota and directory rows", async t => {
  const browser = await fromWeb("playwright").chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  const table = `<table><thead style="text-transform:uppercase"><tr>${spec.render.columns.map(h=>`<th>${h}</th>`).join("")}</tr></thead>
    <tbody><tr><th scope="rowgroup" rowspan="2">Lee</th><td>writer</td><td>Unlimited</td><td>Unlimited</td></tr>
    <tr><td>batch</td><td>1,200</td><td>31</td></tr></tbody>
    <tbody><tr><th scope="rowgroup" rowspan="1">Kim</th><td>exhausted</td><td>5</td><td>0</td></tr></tbody></table>`;
  const section = `<section aria-label="Caller quotas by user">${table}</section>`;
  await page.setContent(`<main><div data-assistant-answer>${section}</div>${section}</main>`);
  const dom = await snapshot(page.locator("main"));
  assert.deepEqual(dom.tables.map(t=>t.source), ["assistant-answer", "Caller quotas by user"]);
  const rows = [
    {user:"Lee", callerKey:"writer", dailyRequestLimit:null, remainingRequests:null},
    {user:"Lee", callerKey:"batch", dailyRequestLimit:1200, remainingRequests:31},
    {user:"Kim", callerKey:"exhausted", dailyRequestLimit:5, remainingRequests:0},
  ];
  const name = "getCallerQuotaPivot";
  const evidence = {access:{}, truth:{
    owners:[{id:"batch", owner:"Lee"}, {id:"writer", owner:"Lee"}, {id:"exhausted", owner:"Kim"}],
    usage:[{id:"exhausted", limit:5, left:0}, {id:"writer", limit:0, left:0}, {id:"batch", limit:1200, left:31}],
  }, turns:[{dom, text:"", started:true, terminal:"RUN_FINISHED", calls:[{name,args:{},ended:true,result:"OK"}],
    results:[{name,value:{rows}}]}]};
  assert.deepEqual(evaluate(spec, evidence), []);
  for (const change of [
    turn => turn.dom.tables.pop(),
    turn => turn.dom.tables[1].rows.pop(),
    turn => turn.dom.tables[1].rows.push(turn.dom.tables[1].rows[0]),
    turn => turn.dom.tables[1].rows[1][0] = "Kim",
    turn => turn.dom.tables[1].rows[1][3] = "32",
    turn => turn.dom.tables[1].rows[0][2] = "0",
    turn => turn.dom.tables[1].rows[2][3] = "Unlimited",
    turn => turn.results[0].value.rows[1].remainingRequests = 32,
  ]) {
    const candidate = structuredClone(evidence);
    change(candidate.turns[0]);
    assert.ok(evaluate(spec, candidate).length);
  }
});
