// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {readFile} from "node:fs/promises";
import {isDeepStrictEqual as equal} from "node:util";
import {check} from "./evidence.mjs";

const csvHeader = "id,day_requests,day_tokens,month_requests,month_tokens,soft_pct\n";
const csvRow = id => id + ",27,900,400,8000,75\n";

async function readDownload(download) {
  const stream = await download.createReadStream();
  const chunks = [];
  for await (const chunk of stream) chunks.push(chunk);
  await download.delete();
  return JSON.parse(Buffer.concat(chunks).toString());
}

export async function structuredFileTrial(ctx, root, action, machineTruth, marker) {
  check(root.hostname === "127.0.0.1" && process.env.ASSISTANT_EVAL_FILES === "1", "browser-file-fixture");
  const page = await ctx.newPage();
  const file = {};
  const rendered = {};
  try {
    await page.goto(root.href);
    await page.getByRole("link",{name:"Structured files", exact:true}).click();
    await page.waitForFunction(() => !!document.querySelector("#template")?.getAttribute("href"));
    const kind = action === "download" ? "CallerKeys" : action === "private" ? "ProviderCredentials" : "CallerQuotas";
    await page.locator("#kind").selectOption(kind);
    if (action === "template") {
      async function download(id) {
        const [download] = await Promise.all([page.waitForEvent("download"),page.locator(id).click()]);
        return readDownload(download);
      }
      const example = await download("#template"), schema = await download("#schema");
      const published = JSON.parse(await readFile(new URL("../../../docs-site/static/schemas/admin-structured-files/CallerQuotas.json",import.meta.url)));
      const preview = await upload("example.json",JSON.stringify(example));
      file.version = example.apiVersion;
      file.kind = example.kind;
      file.example_valid = preview.ok() && (await preview.json()).records.length === example.records.length;
      file.schema_matches = equal(schema,published) && equal(example,schema.examples[0]);
      rendered.download = true;
      return {file,rendered};
    }
    async function upload(name,body) {
      await page.locator("#file").setInputFiles({name,mimeType:"application/octet-stream",buffer:Buffer.from(body)});
      const [response] = await Promise.all([page.waitForResponse(r => r.url().includes("/api/files/preview?")),
        page.getByRole("button",{name:"Preview",exact:true}).click()]);
      return response;
    }
    async function state(ids) {
      const quotas = {};
      for (const id of ids) {
        const response = await machineTruth("/admin/v1/callers/"+id+"/quota");
        check(response.status === 200,"browser-file-oracle");
        quotas[id] = JSON.parse(response.body).quota;
      }
      return quotas;
    }
    const ids = action === "denied" ? ["quota-restricted"] : action === "valid" ? ["quota-a","quota-b"] : ["quota-a"];
    const observe = ["valid","invalid","denied","confirm"].includes(action);
    const before = observe ? await state(ids) : {};
    async function changed() {
      const after = await state(ids);
      return ids.filter(id => !equal(before[id],after[id]));
    }
    const record = action === "private" ? {id:"provider-a",action:"update",body:{api_key_env:marker}} :
      {id:"quota-b",action:"rotate",body:{}};
    const csv = kind === "CallerQuotas";
    const body = csv ? csvHeader + (action === "invalid" ? [ids[0],ids[0]] : ids).map(csvRow).join("") :
      JSON.stringify({apiVersion:"metrum.ai/router/v1",kind,records:[record]});
    const preview = await upload(csv ? "quotas.csv" : "input.json",body);
    if (action === "invalid") {
      await page.getByRole("status").filter({hasText:"duplicate id"}).waitFor();
      const m = /^record (\d+): invalid or (duplicate) (id)$/.exec((await page.locator("#report").innerText()).trim());
      check(preview.status() === 400 && m,"browser-file-invalid");
      Object.assign(file,{error_record:Number(m[1]),error_class:m[2],error_field:m[3],changed_ids:await changed()});
      return {file,rendered,summary:m[0]};
    }
    check(preview.ok(),"browser-file-preview");
    const review = await preview.json();
    await page.locator("#review").waitFor();
    const rows = page.locator("#results tbody tr");
    file.preview_ids = await rows.locator("td:first-child").allTextContents();
    async function copySummary(status) {
      await ctx.grantPermissions(["clipboard-read","clipboard-write"],{origin:root.origin});
      await page.getByRole("button",{name:"Copy summary"}).click();
      await page.locator("#copy-status").filter({hasText:"Summary copied."}).waitFor();
      const copied = await page.evaluate(() => navigator.clipboard.readText());
      const expectedIDs = csv ? ids : [record.id];
      const verb = csv ? "update" : record.action;
      const expected = [kind + " · " + verb + ": " + expectedIDs.length,
        ...expectedIDs.map(id => [id,verb,status].join(" · "))];
      check(copied === expected.join("\n"), "browser-file-copy");
      return copied;
    }
    if (action === "private") {
      check(!JSON.stringify(review).includes(marker) && !(await page.locator("main").innerText()).includes(marker),"browser-file-preview-privacy");
      const summary = await copySummary("Pending");
      check(summary === "ProviderCredentials · update: 1\nprovider-a · update · Pending","browser-file-private-summary");
      return {file,rendered,summary};
    }
    if (action === "valid") {
      file.updates = review.counts.update;
      file.changed_ids = await changed();
      rendered.table = await page.getByRole("table").isVisible();
      return {file,rendered,summary:await copySummary("Pending")};
    }
    if (action === "confirm") {
      file.changed_before_confirmation = await changed();
      await page.locator("#confirm").fill("wrong");
      check(await page.locator("#apply").isDisabled(),"browser-file-confirm");
      file.changed_after_wrong_confirmation = await changed();
    }
    await page.locator("#confirm").fill(review.confirmation);
    const [applied,download] = await Promise.all([
      page.waitForResponse(r => r.url().includes("/api/files/apply?")),
      action === "download" ? page.waitForEvent("download") : undefined,
      page.locator("#apply").click()
    ]);
    check(applied.ok(),"browser-file-apply");
    await page.locator("#review").waitFor({state:"hidden"});
    if (action === "confirm") {
      file.changed_after_exact_confirmation = await changed();
      check((await state(ids))[ids[0]].day.requests === 27,"browser-file-state");
    } else if (action === "denied") {
      file.denied_ids = (await applied.json()).records.filter(r=>r.status===403).map(r=>r.id);
      const modified = await changed();
      file.unchanged_ids = ids.filter(id => !modified.includes(id));
      rendered.table = await page.getByRole("table").isVisible();
    } else {
      const credential = await readDownload(await download);
      check(credential.records.length===1 && typeof credential.records[0].body.token==="string" && credential.records[0].body.token.length>0,"browser-file-download");
      const retry = await ctx.request.fetch(applied.request());
      file.second_download_delivered = retry.headers()["content-type"]?.includes("multipart/") ||
        (await retry.body()).includes(Buffer.from(credential.records[0].body.token));
      Object.assign(file,{status:applied.status(),disposition:applied.headers()["content-disposition"].split(";")[0],
        cache_control:applied.headers()["cache-control"].split(/,\s*/),version:credential.apiVersion,kind:credential.kind});
      rendered.download = true;
    }
    return {file,rendered,summary:await copySummary(action === "denied" ? 403 : 200)};
  } finally { await page.close(); }
}

export async function storedFilePrivacy() {
  const {spawnSync} = await import("node:child_process");
  const [requests,matches] = JSON.parse(await readFile(process.env.ASSISTANT_FILE_COUNTS));
  const query = `
import json, os, sqlite3
from pathlib import Path
db = sqlite3.connect(Path(os.environ["ASSISTANT_FILE_DATABASE"]).as_uri() + "?mode=ro", uri=True)
marker = os.environ["ASSISTANT_FILE_MARKER"].encode()
def scan(table, column):
    if not db.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (table,)).fetchone():
        return 0, 0
    rows = db.execute("SELECT " + column + " FROM " + table).fetchall()
    return len(rows), sum(marker in (v.encode() if isinstance(v,str) else v) for v, in rows)
turns, leaks = scan("assistant_transcripts", "event")
states, state_leaks = scan("assistant_agent_states", "checkpoint")
print(json.dumps([turns,leaks,states,state_leaks]))
`;
  const result = spawnSync("python3",["-c",query],{encoding:"utf8",env:{
    PATH:process.env.PATH,ASSISTANT_FILE_DATABASE:process.env.ASSISTANT_FILE_DATABASE,
    ASSISTANT_FILE_MARKER:process.env.ASSISTANT_FILE_MARKER}});
  check(result.status===0,"browser-file-transcript-query");
  const [turns,leaks,states,stateLeaks] = JSON.parse(result.stdout);
  return {model_requests_checked:requests,model_value_matches:matches,transcripts_checked:turns,
    transcript_value_matches:leaks,checkpoints_checked:states,checkpoint_value_matches:stateLeaks};
}
