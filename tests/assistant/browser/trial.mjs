// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { createRequire } from "node:module";
import { readFile, mkdir, writeFile } from "node:fs/promises";
import { dirname, basename, join } from "node:path";
import { fileURLToPath } from "node:url";
import { request } from "node:http";
import { check, digest, parseSSE, redact, safeStream, summarize, TrialError } from "./evidence.mjs";
import { resultWindow } from "./report-window.mjs";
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
    return {nativeOffers,text:text(el),answer:nodes("[data-assistant-answer]").map(text).join("\n"),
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
async function intercept(page,root,record,prompts) {
  let runs=0;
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
    if(path===root.pathname+"api/assistant/info") return route.fulfill({status:record.access.discovery??404,json:{agents:{default:{}}}});
    if(path==="/admin/auth/me") return route.fulfill({json:{ok:true,source:"basic",subject:"fixture"}});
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
    if(replay) await intercept(page,root,record,prompts);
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
    if(record.access.console===200) {
      stage="browser-navigate";
      await page.goto(root.href,{waitUntil:"domcontentloaded"});
      if(record.access.discovery===200 && !failures.includes("browser-readiness-state")) {
        for (const [i,prompt] of prompts.entries()) {
          stage="browser-composer";
          const composer=page.getByLabel("Message to assistant");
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
          stage="browser-stream-end";
          await page.waitForFunction(i=>window.__assistantTrialStreams[i].complete,i,wait);
          const captured=await page.evaluate(i=>window.__assistantTrialStreams[i],i);
          if(captured.error) throw new TrialError(captured.error==="stream-size"?"stream-size":"stream-read");
          stage="browser-stream-parse";
          const events=captured.status>=200 && captured.status<300 ? parseSSE(captured.body) : [];
          if (!replay && i===0 && c.exact_report_oracle) {
            const period=resultWindow(summarize(events).results);
            if (period) {
              const query={...c.exact_report_oracle,path:"api/reports/summary?"+new URLSearchParams(period)};
              Object.assign(record.truth,await groundTruth({ground_truth:[query]},ctx,root,secrets,failures));
            }
          }
          if (!replay && c.usage_oracle) {
            const calls=summarize(events).calls;
            const reference=calls.find(call=>call.name==="render_chart")?.args?.source_tool_call_id;
            const call=calls.find(call=>call.id===reference);
            const since=call?.args?.since ?? "24h";
            check(/^(?:[1-9][0-9]{0,2}h|[1-9][0-9]?d)$/.test(since),"browser-usage-range");
            const q={...c.usage_oracle,path:"api/reports/requests?limit=500&since="+since};
            Object.assign(record.truth,await groundTruth({ground_truth:[q]},ctx,root,secrets,failures));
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
          const turn=page.getByRole("article",{name:"Conversation turn"}).nth(i);
          stage="browser-render";
          const dom=await snapshot(turn);
          const alerts=await page.getByRole("alert").allInnerTexts();
          dom.alerts=alerts;
          if(alerts.length) dom.text+="\n"+alerts.join("\n");
          const clean=redact(dom,secrets);
          if(clean.touched) failures.push("secret-in-render");
          if(!replay) record.rendered.push(clean.data);
          turns.push({...summarize(events),dom});
        }
      }
    } else {
      // A Basic-auth challenge may cause Chromium to reject navigation. The
      // direct authenticated-context HTTP status remains the access oracle.
      await page.goto(root.href,{timeout:5000}).catch(()=>{});
    }
    if(replay && record.streams.length!==turns.length) failures.push("replay-turn-count");
  } catch(error) { failures.push(error instanceof TrialError?error.message:stage); }
  finally { await browser.close(); }
  if(!replay) {
    record.captureFailures=[...new Set(failures)];
    await mkdir(dirname(recording),{recursive:true});
    await writeFile(recording,JSON.stringify(record)+"\n",{flag:"wx",mode:0o600});
  }
  return evaluate(c,{turns,truth:record.truth,access:record.access,captureFailures:failures});
}

if(process.argv[1]===fileURLToPath(import.meta.url)) {
  let failures;
  try { failures=await trial(...process.argv.slice(2)); }
  catch(error) { failures=[error instanceof TrialError?error.message:"trial-configuration"]; }
  process.stdout.write(JSON.stringify({passed:failures.length===0,failures,input_tokens:null,output_tokens:null})+"\n");
  if(failures.length) process.exitCode=1;
}
