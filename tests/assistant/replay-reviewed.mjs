// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFile, readdir } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { trial } from "./browser/trial.mjs";

const here = new URL("./", import.meta.url);
const fixtures = new URL("recordings/", here);
const manifest = JSON.parse(await readFile(new URL("manifest.json", fixtures)));
const ids = [];
for (const file of await readdir(new URL("cases/", here))) {
  if (!file.endsWith(".yaml")) continue;
  const c = JSON.parse(await readFile(new URL("cases/" + file, here)));
  if (c.tier === "core") ids.push(c.id);
}
ids.sort();
assert.deepEqual(Object.keys(manifest.cases).sort(), ids, "Reviewed cases must match the complete core case bank");
assert.deepEqual((await readdir(fixtures)).sort(), ["manifest.json", ...ids.map(id => id + "-1.json")].sort());
assert.equal(manifest.trial, 1);
const sha256 = data => createHash("sha256").update(data).digest("hex");
let matches = 0;
for (const id of ids) {
  const entry = manifest.cases[id];
  const recording = fileURLToPath(new URL(id + "-1.json", fixtures));
  assert.equal(sha256(await readFile(recording)), entry.sha256, id + " recording hash");
  const expected = entry.realFailures.filter(f => f !== "no-model-request").sort();
  const actual = await trial(new URL("cases/" + id + ".yaml", here), "replay", recording);
  if (JSON.stringify(actual.sort()) === JSON.stringify(expected)) matches++;
  else console.error(id, "expected browser assertion codes", expected, "observed", actual);
}
console.log(`Reproduced ${matches}/${ids.length} reviewed first-trial browser outcomes.`);
if (matches !== ids.length) process.exitCode = 1;
