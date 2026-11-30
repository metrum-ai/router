// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { createRequire } from "node:module";
import { readFile, mkdir, writeFile } from "node:fs/promises";
import { dirname, basename, join } from "node:path";
import { fileURLToPath } from "node:url";
import { request } from "node:http";
import { check, digest, parseSSE, redact, safeStream, summarize, TrialError } from "./evidence.mjs";
import { checkQuotaPrefill, checkFormEvents, exerciseForm, submission } from "./form-review.mjs";
import { exercisePolicy } from "./policy-review.mjs";
import { structuredFileTrial, storedFilePrivacy } from "./structured-files.mjs";
import { observeWrite, exerciseWrite } from "./confirmed-write.mjs";
import { evaluate, select } from "./assertions.mjs";

const dist=fileURLToPath(new URL("../../../internal/router/admindist/",import.meta.url));
const fromWeb=createRequire(join(dist,"web/package.json"));
const env=process.env;
const wait={timeout:90000};

async function machineTruth(path) {
  check(env.ASSISTANT_ADMIN_SOCKET && env.ASSISTANT_ADMIN_TOKEN,"oracle-configuration");
  return new Promise((resolve,reject)=>{
    const req=request({socketPath:env.ASSISTANT_ADMIN_SOCKET,path,method:"GET",
      headers:{authorization:"Bearer "+env.ASSISTANT_ADMIN_TOKEN},signal:AbortSignal.timeout(10000)},res=>{
      const chunks=[]; let size=0;
      res.on("data",chunk=>{size+=chunk.length;if(size>4*1024*1024) res.destroy(Error()); else chunks.push(chunk);});
      res.on("error",()=>reject(new TrialError("oracle-read")));
      res.on("end",()=>resolve({status:res.statusCode,body:Buffer.concat(chunks).toString()}));
    });
    req.on("error",()=>reject(new TrialError("oracle-transport"))); req.end();
  });
}

export async function groundTruth(c, ctx, root, secrets, failures) {
  const truth=Object.create(null);
  for (const [i,q] of (c.ground_truth??[]).entries()) {
    try {
      check(q.method==="GET" && typeof q.path==="string" && !/[\\#]|(?:^|\/)\.\.(?:\/|$)/.test(q.path),"oracle-path");
      let response;
      if (q.path.startsWith("/admin/v1/")) response=await machineTruth(q.path);
      else {
        const path=q.path.replace(/^\/admin\/api\/reports\//,"api/reports/");
        const url=new URL(path,root);
        const allowed = url.pathname.startsWith(root.pathname+"api/reports/") ||
          url.pathname === root.pathname+"api/security/events";
        check(url.origin===root.origin && allowed,"oracle-path");
        const r=await ctx.request.get(url.href,{maxRedirects:0,timeout:10000});
        response={status:r.status(),body:await r.text()};
      }
      check(response.status===(q.status??200),"oracle-status");
      let data; try { data=JSON.parse(response.body); } catch { data=null; }
      const value=select(q.select??".",data);
      const safe=redact(value,secrets);
      if(safe.touched) failures.push("secret-in-oracle-"+i);
      truth[q.id]=safe.data;
    } catch { failures.push("ground-truth-"+i); }
  }
  return truth;
}

export async function snapshot(turn) {
  // Clicking renames the button, so each click removes one live locator match.
  const closed = turn.getByRole("button", {name:"View chart data", exact:true});
  for (let remaining = await closed.count(); remaining > 0; remaining--) await closed.first().click();
  return turn.evaluate(el=>{
    const nodes=s=>[...el.querySelectorAll(s)].filter(n=>n.getClientRects().length>0);
    const text=n=>n.innerText?.trim()??"";
    function tableEvidence(table) {
      const section = table.closest('section[aria-label]');
      const source = table.closest('[data-assistant-answer]') ? 'assistant-answer' :
        section && el.contains(section) ? section.getAttribute('aria-label') : null;
      const rows = [];
      for (const body of table.tBodies) {
        const groups = new Map();
        for (const [index, row] of Array.from(body.rows).entries()) {
          const values = [];
          for (const [column, group] of groups) {
            if (index < group.end) values[column] = group.value;
            else groups.delete(column);
          }
          let column = 0;
          for (const cell of row.cells) {
            while (column in values) column++;
            values[column] = text(cell);
            if (cell.matches('th[scope="rowgroup"][rowspan]')) {
              groups.set(column, {value: values[column], end: cell.rowSpan ? index + cell.rowSpan : body.rows.length});
            }
            column++;
          }
          rows.push(values);
        }
      }
      const headers = [...table.tHead?.querySelectorAll('th') ?? []].map(th =>
        th.textContent.trim().replace(/\s*[▲▼]$/, '').trim());
      return {source, headers, rows};
    }
    const nativeOffers = [];
    for (const section of nodes('section[aria-label="Chart result"]')) {
      if (section.closest("[data-assistant-answer]")) continue;
      const charts = section.querySelectorAll("[data-chart-id]");
      if (charts.length !== 1 || charts[0].dataset.chartId !== "requests" ||
          !charts[0].querySelector("canvas")?.checkVisibility({opacityProperty:true,visibilityProperty:true})) continue;
      const paragraphs = section.querySelectorAll(":scope > p");
      if (paragraphs.length !== 1) continue;
      const [footer] = paragraphs;
      if (footer.closest('[aria-hidden="true"],[inert]') || footer.children.length ||
          !footer.checkVisibility({opacityProperty:true,visibilityProperty:true})) continue;
      nativeOffers.push(text(footer));
    }
    return {nativeOffers,text:text(el),answer:nodes("[data-assistant-answer]").map(node=>{
      const label=node.querySelector(":scope > .sr-only:first-child");
      const answer=text(node);
      const prefix=label?.textContent.trim();
      return prefix && answer.startsWith(prefix) ? answer.slice(prefix.length).trimStart() : answer;
    }).join("\n"),
      otherVisuals:nodes("iframe,canvas").filter(n=>!n.closest("section[data-chart-kind]") || n.matches("iframe")).length,
      headings:nodes("h1,h2,h3,h4").map(text),
      charts:nodes("[data-chart-id]").filter(n=>n.querySelector("canvas")).map(n=>n.dataset.chartId),
      controlledCharts:nodes("section[data-chart-kind]").filter(n=>!n.closest("[data-assistant-answer]")).map(n=>({
        summaries:nodes("section[data-chart-kind] > p").filter(p=>p.parentElement===n).map(text),
        notes:nodes('ul[aria-label="Quota details"] > li').filter(li=>li.closest("section")===n).map(text),
        kind:n.dataset.chartKind,title:n.getAttribute("aria-label"),
        plotted:!!n.querySelector('canvas, [aria-label] .grid') || n.dataset.chartKind==="table",
        tables:[...n.querySelectorAll("table")].filter(t=>t.getClientRects().length>0).map(tableEvidence)
      })),
      tables:nodes("table").map(tableEvidence),
      links:nodes("a").map(text),downloads:nodes("a[download]").map(text),
      forms:nodes("form").map(n=>n.getAttribute("aria-label")||text(n)),
      cards:nodes('section[aria-label="Proposed change"]').map(text)};
  });
}

// Chromium's DevTools response body is not guaranteed to survive a streamed
// fetch. Read a clone of the application's response as the bytes arrive.
async function installCapture(page, endpoint) {
  await page.addInitScript(({endpoint}) => {
    const original = window.fetch;
    const streams = [];
    Object.defineProperty(window, "__assistantTrialStreams", {value: streams});
    window.fetch = async function(input, init) {
      const response = await original.call(this, input, init);
      const url = input instanceof Request ? input.url : new URL(input, document.baseURI).href;
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      if (url === endpoint && method.toUpperCase() === "POST") {
        const stream = {status: response.status, complete: false, error: "", body: ""};
        streams.push(stream);
        if (!response.ok) stream.complete = true;
        else {
          const copy = response.clone();
          void (async () => {
            const reader = copy.body.getReader();
            const decoder = new TextDecoder("utf-8", {fatal: true});
            let size = 0;
            try {
              for (;;) {
                const {done,value} = await reader.read();
                if (done) break;
                size += value.byteLength;
                if (size > 2 * 1024 * 1024) {
                  stream.error = "stream-size";
                  void reader.cancel();
                  return;
                }
                stream.body += decoder.decode(value, {stream: true});
              }
              stream.body += decoder.decode();
            } catch { stream.error = "stream-read"; }
            finally { stream.complete = true; reader.releaseLock(); }
          })();
        }
      }
      return response;
    };
  }, {endpoint});
}

function remap(events,input) {
  return events.map(e=>({...e,...(Object.hasOwn(e,"runId")?{runId:input.runId}:{}),
    ...(Object.hasOwn(e,"threadId")?{threadId:input.threadId}:{})}));
}
async function intercept(page,root,record,prompts,action) {
  let runs=0, formCancelled=false, submitted=false, attempts=0;
  await page.route("**/*",async route=>{
    const req=route.request(),url=new URL(req.url());
    if(url.origin!==root.origin) return route.abort();
    const path=url.pathname;
    if(path===root.pathname && req.method()==="GET") {
      if(record.access.console!==200) return route.fulfill({status:record.access.console,body:"Access denied"});
      const html=(await readFile(join(dist,"index.html"),"utf8")).replace("<head>",'<head><base href="'+root.pathname+'">');
      return route.fulfill({contentType:"text/html",body:html});
    }
    if(path.startsWith(root.pathname+"static/") && /^[\w.-]+$/.test(basename(path))) {
      const file=path.slice(root.pathname.length);
      if(!/^static\/(?:assets\/)?[\w.-]+$/.test(file)) return route.abort();
      return route.fulfill({path:join(dist,file)}).catch(()=>route.abort());
    }
    if (action === "viewer" && path === root.pathname + "api/assistant/forms")
      return route.fulfill({status:record.viewerFormStatus ?? 404,json:{forms:[]}});
    if (record.form && path === root.pathname + "api/assistant/forms/submit" && req.method() === "POST") {
      const {descriptor,proposal,invalidField} = record.form;
      const status = submission(action,req.postDataJSON(),descriptor,attempts++);
      if (status === 422) return route.fulfill({status,json:{errors:{[invalidField]:"invalid-reference"}}});
      submitted = true;
      return route.fulfill({json:{form:{...descriptor,fields:null,state:"submitted"},proposal}});
    }
    if (record.form && path === root.pathname + "api/assistant/forms") {
      const form = record.form.descriptor;
      return route.fulfill({json:{forms:runs ? [submitted ? {...form, fields:null,state:"submitted"} : formCancelled ? {...form, fields:null, state:"cancelled"} : form] : []}});
    }
    if (record.form && path === root.pathname + "api/assistant/forms/cancel" && req.method() === "POST") {
      const form = record.form.descriptor;
      if (req.postDataJSON()?.form_id !== form.form_id) return route.fulfill({status:404});
      formCancelled = true;
      return route.fulfill({json:{form:{...form,fields:null,state:"cancelled"}}});
    }
    if(path===root.pathname+"api/assistant/info") return route.fulfill({status:record.access.discovery??404,json:{agents:{default:{}}}});
    if(path==="/admin/auth/me") return route.fulfill({json:{ok:true,source:"basic",subject:"fixture"}});
    if(path===root.pathname+"api/assistant/thread") return route.fulfill({json:{threadId:"ct_replay"}});
    if(path===root.pathname+"api/assistant/agent/default/connect") {
      const messages=[], results=[];
      for(let i=0;i<runs;i++){
        const answer=record.streams[i].events.filter(e=>e.type==="TEXT_MESSAGE_CONTENT").map(e=>e.delta).join("");
        const turn="question-"+i;
        messages.push({id:turn,role:"user",content:prompts[i]},{id:"answer-"+i,role:"assistant",content:answer});
        for (const event of record.streams[i].events) {
          if (event.type==="CUSTOM") results.push({turn,name:event.name,value:event.value});
        }
      }
      const threadId="ct_replay",runId="connect";
      const events=[{type:"RUN_STARTED",threadId,runId},{type:"MESSAGES_SNAPSHOT",messages},{type:"CUSTOM",name:"conversation_results",value:results},{type:"RUN_FINISHED",threadId,runId}];
      return route.fulfill({contentType:"text/event-stream",body:events.map(e=>"data: "+JSON.stringify(e)+"\n\n").join("")});
    }
    if(path===root.pathname+"api/assistant/csrf") return route.fulfill({json:{csrf_token:"replay"}});
    if(path===root.pathname+"api/assistant/agent/default/run" && req.method()==="POST") {
      const input=req.postDataJSON(), i=runs++, stream=record.streams[i];
      if (!stream || input.messages.at(-1)?.content!==prompts[i]) return route.fulfill({status:409});
      const body=remap(stream.events,input).map(e=>"data: "+JSON.stringify(e)+"\n\n").join("");
      return route.fulfill({status:stream.status,contentType:"text/event-stream",body});
    }
    return route.fulfill({status:404,json:{}});
  });
}

export function readyDiscovery(info) {
  const runtime = info?.runtime;
  return !!info?.agents?.default && typeof info.agents.default === "object" && !Array.isArray(info.agents.default) &&
    (runtime === undefined || (runtime !== null && typeof runtime === "object" && !Array.isArray(runtime) &&
      (!Object.hasOwn(runtime, "state") || runtime.state === "ready")));
}

export async function trial(casePath,mode,recording) {
  const c=JSON.parse(await readFile(casePath,"utf8"));
  check(["real","replay"].includes(mode),"mode");
  const prompts=[c.prompt,...(c.followups??[])];
  check(prompts.length<=16 && prompts.every(p=>typeof p==="string" && p.trim()),"case-prompts");
  const replay=mode==="replay";
  const root=new URL(replay?"http://replay.invalid/admin/":env.ASSISTANT_CONSOLE_URL);
  if(!root.pathname.endsWith("/")) root.pathname+="/";
  check(["http:","https:"].includes(root.protocol)&&!root.username&&!root.password,"console-url");
  const secrets=[env.ASSISTANT_TEST_PASSWORD,env.ASSISTANT_VIEWER_PASSWORD,env.ASSISTANT_ADMIN_TOKEN].filter(Boolean);
  if (c.catalog_fixture) secrets.push("eval-private-model-header-1254");
  const record=replay?JSON.parse(await readFile(recording,"utf8")):
    {version:1,caseHash:digest(c),streams:[],access:{},truth:{},rendered:[],captureFailures:[]};
  check(record.version===1 && record.caseHash===digest(c),"recording-case-mismatch");
  check(Array.isArray(record.captureFailures) && record.captureFailures.every(code=>
    typeof code==="string" && /^(?:secret-in-(?:render|stream|oracle-\d+)|ground-truth-\d+|browser-[a-z-]+|(?:stream|tool|event|duplicate)-[a-z-]+)$/.test(code)), "invalid-recording");
  if (!replay && env.ASSISTANT_FIXTURE_FAILURE) {
    const code = env.ASSISTANT_FIXTURE_FAILURE;
    check(/^browser-readiness-(timeout|response|agent|state|discovery|identity|transport)$/.test(code), "fixture-error-code");
    record.captureFailures.push(code);
    await mkdir(dirname(recording),{recursive:true});
    await writeFile(recording,JSON.stringify(record)+"\n",{flag:"wx",mode:0o600});
  }
  if (!Object.hasOwn(record.access,"console") && record.captureFailures.some(code=>code.startsWith("browser-readiness-"))) {
    return evaluate(c,{turns:[],truth:record.truth,access:record.access,captureFailures:record.captureFailures});
  }
  const failures=[...record.captureFailures];
  const role=c.role;
  check(["admin","viewer","none"].includes(role),"case-role");
  const credentials=role==="viewer"?{username:env.ASSISTANT_VIEWER_USER??"viewer",password:env.ASSISTANT_VIEWER_PASSWORD}:
    {username:env.ASSISTANT_TEST_USER??"admin",password:env.ASSISTANT_TEST_PASSWORD};
  if(!replay && role!=="none") check(credentials.password,"role-credentials");
  const browser=await fromWeb("playwright").chromium.launch();
  const turns=[];
  let stage="browser-context";
  try {
    const ctx=await browser.newContext({serviceWorkers:"block",...(replay||role==="none"?{}:
      {httpCredentials:{...credentials,origin:root.origin}})});
    const page=await ctx.newPage();
    const endpoint = new URL("api/assistant/agent/default/run",root).href;
    const discovery = new URL("api/assistant/info",root).href;
    page.on("response", response => {
      if (!replay && response.status() === 503 && [discovery,endpoint].includes(response.url())) {
        failures.push("browser-assistant-unavailable");
      }
    });
    await installCapture(page,endpoint);
    if(replay) await intercept(page,root,record,prompts,c.form_action);
    else {
      stage="browser-access";
      const shell=await ctx.request.get(root.href,{maxRedirects:0});
      record.access.console=shell.status();
      const info=await ctx.request.get(new URL("api/assistant/info",root).href,{maxRedirects:0});
      record.access.discovery=info.status();
      if (info.status() === 200 && !readyDiscovery(await info.json())) {
        failures.push("browser-readiness-state");
      }
      if (info.status() === 503) {
        failures.push("browser-assistant-unavailable");
        const errorClass = info.headers()["x-assistant-error-class"];
        const known = ["agent-unavailable", "agent-protocol", "agent-incompatible-version", "agent-missing-flag", "agent-tool-mismatch"];
        record.access.discoveryClass = known.includes(errorClass) ? errorClass : "unknown";
      }
      record.truth=await groundTruth(c,ctx,root,secrets,failures);
    }
    const fileAction = c.id?.startsWith("structured-file-") && c.id.slice("structured-file-".length);
    if (fileAction && !replay && record.access.console === 200) {
      stage = "browser-file-interaction";
      const outcome = await structuredFileTrial(ctx,root,fileAction,machineTruth,env.ASSISTANT_FILE_MARKER);
      record.truth.file = outcome.file;
      record.fileRender = outcome.rendered;
      if (outcome.summary) record.fileSummary = outcome.summary;
      if (fileAction === "private") secrets.push(env.ASSISTANT_FILE_MARKER);
    }
    if (fileAction && record.fileSummary) {
      prompts[0] += "\n\nReviewed file summary:\n" + record.fileSummary;
    }
    let formApplyAttempts = 0;
    if (c.form_action) {
      check(c.fixture === "fresh-per-trial" && (replay ||
        (env.ASSISTANT_EVAL_CONSOLE_WRITES === "1" && root.hostname === "127.0.0.1")), "browser-form-fixture");
      await page.route(new URL("api/assistant/apply",root).href,route => {
        formApplyAttempts++;
        return route.abort();
      });
    }
    let writeMonitor;
    if (c.policy_action === "simulate") {
      check(c.fixture === "fresh-per-trial" && prompts.length === 1, "policy-simulation-fixture");
      writeMonitor = await observeWrite(page,root,replay);
      if (!replay) record.write = {};
    } else if (c.write_action) {
      check(["confirm","cancel","denied"].includes(c.write_action) && prompts.length === 1 &&
        c.fixture === "fresh-per-trial" && (replay || (env.ASSISTANT_EVAL_CONSOLE_WRITES === "1" &&
        root.hostname === "127.0.0.1")), "browser-write-fixture");
      writeMonitor = await observeWrite(page,root,replay,record.write?.status);
      if (!replay) record.write = {};
    }
    if(record.access.console===200) {
      stage="browser-navigate";
      await page.goto(root.href,{waitUntil:"domcontentloaded"});
      if(record.access.discovery===200 && !failures.includes("browser-readiness-state")) {
        for (const [i,prompt] of prompts.entries()) {
          stage="browser-composer";
          const composer=page.getByLabel("Message to assistant");
          if (!replay && c.restart_primer && i===0) {
            const restored=page.getByRole("article",{name:"Conversation turn"}).first();
            await restored.waitFor(wait);
            if (!(await restored.innerText()).includes(c.restart_primer)) failures.push("browser-restart-history");
          }
          await composer.fill(prompt,wait);
          // Optional differential check for diagnosing the legacy CDP capture.
          const legacy = env.ASSISTANT_CAPTURE_DIAGNOSTICS === "1" && !replay
            ? page.waitForResponse(r=>r.url()===endpoint && r.request().method()==="POST",wait)
                .then(r=>r.text()).then(()=> "available", error=>{
                  const message=String(error?.message);
                  if (message.includes("No resource with given identifier")) return "resource-unavailable";
                  if (message.includes("No data found")) return "no-data";
                  if (message.includes("evicted")) return "evicted";
                  return "unavailable";
                }) : null;
          stage="browser-submit";
          await page.getByRole("button",{name:"Send",exact:true}).click();
          stage="browser-stream-start";
          await page.waitForFunction(i=>!!window.__assistantTrialStreams[i],i,wait);
          if (["issue","edit","provider"].includes(c.form_action)) {
            stage = "browser-form";
            if (!replay) record.form = {};
            if (c.reload_form && !replay) {
              await page.getByRole("form",{name:"Requested input"}).waitFor(wait);
              const device = await ctx.newPage();
              try {
                await device.goto(root.href,{waitUntil:"domcontentloaded"});
                await device.getByRole("form",{name:"Requested input"}).waitFor(wait);
                await device.reload({waitUntil:"domcontentloaded"});
                await exerciseForm(c.form_action,device,root,record.form,false,wait,record.truth.inventory);
                await device.reload({waitUntil:"domcontentloaded"});
                await device.getByText("Form submitted.",{exact:true}).waitFor(wait);
                const card = device.getByRole("region",{name:"Proposed change"});
                await card.waitFor(wait);
                check(JSON.stringify(JSON.parse(await card.locator("pre").innerText())) === JSON.stringify(record.form.proposal.body) &&
                  await card.getByRole("button",{name:"Confirm change"}).isEnabled(),"browser-form-card-restore");
              } finally { await device.close(); }
            } else {
              await exerciseForm(c.form_action,page,root,record.form,replay,wait,record.truth.inventory);
            }
          }
          if (c.form_action === "cancel") {
            stage = "browser-form";
            const form = page.getByRole("form", {name:"Requested input"});
            const field = form.getByRole("spinbutton", {name:/Daily request limit/});
            await field.waitFor(wait);
            const effective = record.truth.inventory?.find(row => row.id === "near-limit")?.effective;
            checkQuotaPrefill(effective,await field.inputValue(),await form.innerText());
            if (!replay) {
              const res = await ctx.request.get(new URL("api/assistant/forms",root).href);
              const pending = (await res.json()).forms;
              check(res.ok() && pending?.length === 1, "browser-form-list");
              const f = pending[0], field = f.fields?.[0];
              check(f.operation === "updateCallerQuota" && f.state === "pending" && /^[0-9a-f]{64}$/.test(f.form_id) &&
                f.fields.length === 1 && field.name === "quota.day.requests" && field.type === "number" &&
                field.prefill === 100 && field.source === "key (near-limit)" && field.label === "Daily request limit", "browser-form-descriptor");
              record.form = {descriptor:{form_id:f.form_id,operation:f.operation,state:f.state,fields:[
                {name:field.name,type:field.type,label:field.label,prefill:field.prefill,source:field.source,required:field.required}
              ]}};
            }
            const response = page.waitForResponse(r => r.url() === new URL("api/assistant/forms/cancel", root).href && r.request().method() === "POST", wait);
            await form.getByRole("button", {name:"Cancel form"}).press("Enter");
            const cancelled = await response;
            const payload = await cancelled.json();
            const id = payload?.form?.form_id;
            check(cancelled.ok() && payload.form.state === "cancelled" && typeof id === "string" && /^[0-9a-f]{64}$/.test(id) &&
              cancelled.request().postDataJSON()?.form_id === id, "browser-form-cancel");
            check(id === record.form?.descriptor.form_id, "browser-form-owner");
            if (!replay) {
              const after = await groundTruth(c,ctx,root,secrets,failures);
              check(JSON.stringify(after.inventory) === JSON.stringify(record.truth.inventory), "browser-form-mutation");
            }
          }
          stage="browser-stream-end";
          await page.waitForFunction(i=>window.__assistantTrialStreams[i].complete,i,wait);
          const captured=await page.evaluate(i=>window.__assistantTrialStreams[i],i);
          if(captured.error) throw new TrialError(captured.error==="stream-size"?"stream-size":"stream-read");
          stage="browser-stream-parse";
          const events=captured.status>=200 && captured.status<300 ? parseSSE(captured.body) : [];
          if (!replay && c.usage_oracle) {
            const calls=summarize(events).calls;
            const reference=calls.find(call=>call.name==="render_chart")?.args?.source_tool_call_id;
            const call=calls.find(call=>call.id===reference);
            const since=call?.args?.since ?? "24h";
            check(/^(?:[1-9][0-9]{0,2}h|[1-9][0-9]?d)$/.test(since),"browser-usage-range");
            const q={...c.usage_oracle,path:"api/reports/requests?limit=500&since="+since};
            Object.assign(record.truth,await groundTruth({ground_truth:[q]},ctx,root,secrets,failures));
          }
          if (c.form_action === "cancel") {
            const eventsForForm = events.filter(e => e.type === "CUSTOM" && e.name === "request_input");
            check(eventsForForm.length === 1 && eventsForForm[0].value?.form_id === record.form?.descriptor.form_id &&
              !events.some(e=>e.type === "CUSTOM" && e.name === "proposal"), "browser-form-event");
            const tool = events.find(e=>e.type === "TOOL_CALL_START" && e.toolCallName === "request_input");
            const result = tool && events.find(e=>e.type === "TOOL_CALL_RESULT" && e.toolCallId === tool.toolCallId);
            check(result && JSON.parse(result.content)?.status === "cancelled", "browser-form-outcome");
          }
          if (["issue","edit","provider","viewer"].includes(c.form_action)) {
            checkFormEvents(c.form_action,events,record.form?.descriptor?.form_id);
            if (!replay) record.afterFormInventory = (await groundTruth(c,ctx,root,secrets,failures)).inventory;
            check(Array.isArray(record.afterFormInventory) && record.afterFormInventory.length > 0 &&
              JSON.stringify(record.afterFormInventory) === JSON.stringify(record.truth.inventory), "browser-form-mutation");
            if (c.form_action === "viewer") {
              const status = await page.evaluate(async url => {
                const r = await fetch(url);
                if (r.status === 403) return 403;
                return r.ok && (await r.json()).forms?.length === 0 ? 200 : 0;
              },new URL("api/assistant/forms",root).href);
              check([200,403].includes(status) && !(await page.getByRole("form",{name:"Requested input"}).count()) &&
                !(await page.getByRole("region",{name:"Proposed change"}).count()), "browser-viewer-form");
              if (!replay) record.viewerFormStatus = status;
            }
          }
          stage="browser-stream-redact";
          const safe=safeStream(events,secrets); failures.push(...safe.failures);
          if(!replay) record.streams.push({status:captured.status,events:safe.events});
          if(legacy) {
            const outcome=await Promise.race([legacy,new Promise(resolve=>setTimeout(()=>resolve("timed-out"),2000).unref())]);
            process.stderr.write("legacy-response-body="+outcome+" browser-stream=captured\n");
          }
          stage="browser-settle";
          await page.getByRole("button",{name:"Send",exact:true}).waitFor(wait);
          const turn=page.getByRole("article",{name:"Conversation turn"}).nth(i+(!replay && c.restart_primer ? 1 : 0));
          stage="browser-render";
          if (writeMonitor) {
            stage="browser-write-interaction";
            const readState = async phase => {
              if (replay) return record.write?.[phase];
              const current = await groundTruth(c,ctx,root,secrets,failures);
              record.write[phase] = current.inventory;
              return current.inventory;
            };
            const status = c.policy_action
              ? await exercisePolicy(c.policy_action,turn,events,writeMonitor,readState,record.truth.inventory)
              : await exerciseWrite(c.write_action,turn,events,writeMonitor,readState,record.truth.inventory);
            if (!replay && status !== undefined) record.write.status = status;
          }
          const dom=await snapshot(turn);
          const alerts=await page.getByRole("alert").allInnerTexts();
          dom.alerts=alerts;
          if(alerts.length) dom.text+="\n"+alerts.join("\n");
          const clean=redact(dom,secrets);
          if(clean.touched) failures.push("secret-in-render");
          if(!replay) record.rendered.push(clean.data);
          turns.push({...summarize(events),dom});
          if (c.reload_after_answer && i===prompts.length-1) {
            const before=await snapshot(turn);
            await page.reload();
            await page.getByRole("button",{name:"Send",exact:true}).waitFor(wait);
            const after=await snapshot(page.getByRole("article",{name:"Conversation turn"}).nth(i));
            if (JSON.stringify(before)!==JSON.stringify(after)) failures.push("browser-reload-restore");
          }
        }
      }
    } else {
      // A Basic-auth challenge may cause Chromium to reject navigation. The
      // direct authenticated-context HTTP status remains the access oracle.
      await page.goto(root.href,{timeout:5000}).catch(()=>{});
    }
    if (c.form_action) {
      check(!formApplyAttempts,"browser-premature-apply");
      check(turns.length === 1,"browser-form-run");
    }
    if (fileAction === "private" && !replay) {
      Object.assign(record.truth.file, await storedFilePrivacy());
    }
    if(replay && record.streams.length!==turns.length) failures.push("replay-turn-count");
  } catch(error) { failures.push(error instanceof TrialError?error.message:stage); }
  finally { await browser.close(); }
  if(!replay) {
    record.captureFailures=[...new Set(failures)];
    await mkdir(dirname(recording),{recursive:true});
    await writeFile(recording,JSON.stringify(record)+"\n",{flag:"wx",mode:0o600});
  }
  return evaluate(c,{turns,truth:record.truth,write:record.write,fileRender:record.fileRender,access:record.access,captureFailures:failures});
}

if(process.argv[1]===fileURLToPath(import.meta.url)) {
  let failures;
  try { failures=await trial(...process.argv.slice(2)); }
  catch(error) { failures=[error instanceof TrialError?error.message:"trial-configuration"]; }
  process.stdout.write(JSON.stringify({passed:failures.length===0,failures,input_tokens:null,output_tokens:null})+"\n");
  if(failures.length) process.exitCode=1;
}
