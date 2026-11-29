// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Read-only diagnostics. Never changes the recordings, submits a prompt or
// writes a certification verdict. The source report remains authoritative.
import { execFileSync } from "node:child_process";
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { evaluate } from "./browser/assertions.mjs";
import { digest, summarize } from "./browser/evidence.mjs";

const [baseline, directory] = process.argv.slice(2);
if (!/^[a-f0-9]{40}$/.test(baseline ?? "") || !directory)
  throw Error("usage: node tests/assistant/audit-recordings.mjs BASELINE_SHA RECORDINGS_DIR");
const cases = fileURLToPath(new URL("./cases/", import.meta.url));
const readJSON = file => JSON.parse(readFileSync(file, "utf8"));
const report = readJSON(join(directory, "..", "report.json"));
const availability = new Set(readdirSync(directory));
for (const name of readdirSync(cases).filter(n => n.endsWith(".yaml")).sort()) {
  const original = JSON.parse(execFileSync("git", ["show", baseline + ":tests/assistant/cases/" + name], {encoding:"utf8"}));
  const candidate = readJSON(join(cases, name));
  for (let trial = 1; trial <= 3; trial++) {
    const filename = original.id + "-" + trial + ".json";
    const published = report.trials.find(t => t.case === original.id && t.trial === trial);
    if (!availability.has(filename)) {
      console.log(JSON.stringify({id:original.id, trial, status:"missing-recording", recorded:published?.failures}));
      continue;
    }
    const r = readJSON(join(directory, filename));
    if (r.caseHash !== digest(original)) throw Error("Case digest mismatch: " + filename);
    const turns = r.rendered.map((dom,i) => ({...summarize(r.streams[i].events),dom}));
    const evidence = {turns, truth:r.truth, access:r.access, captureFailures:r.captureFailures};
    const before = evaluate(original, evidence);
    const after = evaluate(candidate, evidence);
    // Only the runner observes the model meter. Preserve its verdict separately
    // from the browser checks that can be reproduced from this recording.
    const runnerFailures = (published?.failures ?? []).filter(f => f === "no-model-request");
    before.push(...runnerFailures);
    after.push(...runnerFailures);
    const agrees = published && JSON.stringify([...before].sort())===JSON.stringify([...published.failures].sort());
    console.log(JSON.stringify({id:original.id,trial,status:agrees?"reproduced":"report-mismatch",before,after,runnerFailures,recorded:published?.failures}));
  }
}
