// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
// Pass the frozen ae5c7b64 full directory. Replays never contact a router.
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {join} from "node:path";
import {summarize} from "./evidence.mjs";
import {evaluate} from "./assertions.mjs";

const spec=JSON.parse(readFileSync(new URL("../cases/requests-week.yaml",import.meta.url)));
for (const arm of ["embedded","external_process"]) {
  for (let trial=1;trial<=5;trial++) {
    const d=JSON.parse(readFileSync(join(process.argv[2],arm,"recordings","requests-week-"+trial+".json")));
    const evidence={...d,turns:d.streams.map((s,i)=>({...summarize(s.events),dom:d.rendered[i]}))};
    const invalidChart=arm==="external_process" && trial===3;
    assert.deepEqual(evaluate(spec,evidence),invalidChart ? ["assertion-1"] : []);
    if (!invalidChart) {
      const mutations=[
        turn=>{turn.dom.answer=turn.dom.answer.replace("196","195");},
        turn=>{turn.calls[0].args.since="24h";},
        turn=>{const v=turn.results[0].value,p=v.period??v;p.from=p.to;},
        turn=>{turn.dom.answer+=" Also 197 requests.";},
      ];
      if (arm==="embedded" && trial===2) mutations.push(
        turn=>{turn.results[0].value.rows[0].provider="subset";},
        turn=>{turn.calls[0].args.limit=1;},
        turn=>{turn.results[0].value.rows.push({requests:0});});
      if (arm==="external_process" && trial>=4) mutations.push(
        turn=>{turn.dom.answer=turn.dom.answer.replace("22–29","21–28");},
        turn=>{turn.results[0].value.summary.historySource="finalized_daily_rollups";});
      for (const mutate of mutations) {
        const changed=structuredClone(evidence);mutate(changed.turns[0]);
        assert.ok(evaluate(spec,changed).includes("assertion-1"),String(mutate));
      }
      console.log(arm,trial,"PASS;",mutations.length,"mutations rejected");
    } else console.log(arm,trial,"FAIL preserved: additional incomplete daily chart");
  }
}
