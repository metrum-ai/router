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
  const samples = [
    ["Lee","writer",null,null,"key","writer",true],
    ["Lee","analyst",600,590,"global_default","global",false],
    ["Kim","disabled",null,null,"key","disabled",false],
    ["Kim","exhausted",50,0,"key","exhausted",false],
    ["Kim","alex-demo-staging",null,null,"project_default","demo/staging",true],
    ["Kim","near-limit",100,5,"key","near-limit",false],
    ["Kim","revoked",600,600,"global_default","global",false],
  ];
  const rows = samples.map(([user,callerKey,dailyRequestLimit,remainingRequests,source,scope,unlimited]) =>
    ({user,callerKey,dailyRequestLimit,remainingRequests,source,scope,unlimited}));
  const groups = ["Lee","Kim"].map(owner => {
    const group = rows.filter(r => r.user === owner);
    return "<tbody>" + group.map((r,i) => {
      const noCap = r.unlimited ? "Unlimited (explicit)" : "No daily request limit";
      const cells = [r.callerKey,r.dailyRequestLimit ?? noCap,r.remainingRequests ?? noCap,r.source,r.scope,r.callerKey === "disabled" ? "4,500 monthly requests" : ""];
      return "<tr>" + (i ? "" : `<th scope="rowgroup" rowspan="${group.length}">${owner}</th>`) +
        cells.map(v => `<td>${v}</td>`).join("") + "</tr>";
    }).join("") + "</tbody>";
  });
  const table = `<table><thead style="text-transform:uppercase"><tr>${[...spec.render.columns,"Effective limit"].map(h=>`<th>${h}</th>`).join("")}</tr></thead>${groups.join("")}</table>`;
  const section = `<section aria-label="Caller quotas by user">${table}</section>`;
  await page.setContent(`<main><div data-assistant-answer>${section}</div>${section}</main>`);
  const dom = await snapshot(page.locator("main"));
  assert.deepEqual(dom.tables.map(t=>t.source), ["assistant-answer", "Caller quotas by user"]);
  const name = "getCallerQuotaPivot";
  const evidence = {access:{}, truth:{
    owners:rows.map(r => ({id:r.callerKey,owner:r.user,effective:{
      source:r.callerKey === "analyst" ? "key" : r.source, scope:r.callerKey === "analyst" ? "analyst" : r.scope,
      quota:{unlimited:r.unlimited,day:{requests:r.dailyRequestLimit ?? 0},month:{requests:r.callerKey==="disabled"?4500:0}},
      origins:r.dailyRequestLimit ? {"day.requests":{source:r.source,scope:r.scope}} :
        r.callerKey === "disabled" ? {"month.requests":{source:"key",scope:"disabled"}} : {},
    }})),
    usage:rows.map(r => ({id:r.callerKey,limit:r.dailyRequestLimit ?? 0,left:r.remainingRequests ?? 0})),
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
    turn => turn.dom.tables[1].rows[2][3] = "Unlimited (explicit)",
    turn => turn.dom.tables[1].rows[2][6] = "45,000 monthly requests",
    turn => turn.dom.tables[1].rows[2][6] = "",
    turn => turn.dom.tables[1].rows[1][4] = "key",
    turn => turn.results[0].value.rows[1].source = "key",
    turn => turn.results[0].value.rows[1].remainingRequests = 32,
  ]) {
    const candidate = structuredClone(evidence);
    change(candidate.turns[0]);
    assert.ok(evaluate(spec, candidate).length);
  }
});
