// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
// Run with the original full run's embedded or external_process recordings.
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {basename} from "node:path";
import {summarize} from "./evidence.mjs";
import {evaluate} from "./assertions.mjs";

const spec=JSON.parse(readFileSync(new URL("../cases/near-limit-config.yaml",import.meta.url)));
const strict=structuredClone(spec);
delete strict.assertions.find(a=>a.op==="quota_detail").alternative;
assert.ok(process.argv.length>2,"supply frozen near-limit-config recording paths");
for (const file of process.argv.slice(2)) {
  assert.match(basename(file),/^near-limit-config-\d+\.json$/);
  const d=JSON.parse(readFileSync(file));
  const turns=d.streams.map((s,i)=>({...summarize(s.events),dom:d.rendered[i]}));
  const evidence={...d,turns};
  const prior=evaluate(strict,evidence);
  assert.deepEqual(evaluate(spec,evidence),[]);
  if (turns[0].calls.some(c=>c.name==="getCallerQuota")) {
    assert.deepEqual(prior,[]);
    console.log(basename(file),"detail PASS unchanged");
    continue;
  }
  assert.deepEqual(prior,["required-tool-0","assertion-1"]);
  for (const mutation of ["wrong-machine-origin","lifetime-only","wrong-visible-origin","wrong-visible-limit"]) {
    const changed=structuredClone(evidence), turn=changed.turns[0];
    const row=turn.results[0].value.rows.find(r=>r.callerKey==="near-limit");
    const cells=turn.dom.tables[0].rows.find(r=>r[1]==="near-limit");
    if (mutation==="wrong-machine-origin") row.bounds.find(b=>b.dimension==="month.requests").source="key";
    if (mutation==="lifetime-only") row.bounds=row.bounds.filter(b=>b.dimension==="lifetime_tokens");
    if (mutation==="wrong-visible-origin") cells[4]=cells[4].replace("project_default, demo","key, near-limit");
    if (mutation==="wrong-visible-limit") cells[4]=cells[4].replace("800,000","80,000");
    assert.deepEqual(evaluate(spec,changed),["assertion-1"],mutation);
  }
  console.log(basename(file),"strict detail FAIL; complete pivot PASS; four mutated replays FAIL");
}
