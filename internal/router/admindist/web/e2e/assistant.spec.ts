// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from "@playwright/test";

// Vite serves the embedded bundle. The router supplies the base on each page.
function replay(threadId: string, messages: unknown[]) {
  return [{type:"RUN_STARTED",threadId,runId:"replay"}, {type:"MESSAGES_SNAPSHOT",messages}, {type:"RUN_FINISHED",threadId,runId:"replay"}]
    .map(event => "data: "+JSON.stringify(event)+"\n\n").join("");
}
async function replayCards(page: import("@playwright/test").Page, refs:()=>{name:string;value:Record<string,string>}[]) {
  await page.route("**/api/assistant/agent/default/connect", route=>{
    const cards=refs();
    const messages=cards.length ? [{id:"q",role:"user",content:"Review this change"}] : [];
    const snapshot={type:"CUSTOM",name:"conversation_results",value:cards.map(card=>({...card,turn:"q"}))};
    return route.fulfill({contentType:"text/event-stream",body:replay("ct_fixture",messages)
      .replace('data: {"type":"RUN_FINISHED"', 'data: '+JSON.stringify(snapshot)+'\n\ndata: {"type":"RUN_FINISHED"')});
  });
}
const prefix = "/operations/reports";
test.beforeEach(async ({ page, baseURL }) => {
  await page.route("**/operations/reports/**", async route => {
    const path = new URL(route.request().url()).pathname.slice(prefix.length);
    if (path.startsWith("/api/")) return route.fulfill({ json: {} });
    if (route.request().resourceType() === "document") {
      const shell = await route.fetch({ url: baseURL + "/" });
      return route.fulfill({ contentType: "text/html", body: (await shell.text()).replace("<head>", `<head><base href="${prefix}/">`) });
    }
    return route.fulfill({ response: await route.fetch({ url: baseURL + path }) });
  });
  await page.route("**/admin/auth/me", route => route.fulfill({ json: { ok: true, source: "basic", subject: "basic:operator" } }));
  await page.route("**/api/reports/version", route => route.fulfill({ json: { commit: "fixturecommit" } }));
  await page.route("**/api/assistant/thread", route => route.fulfill({ json: { threadId: "ct_fixture" } }));
  await page.route("**/api/assistant/csrf", route => route.fulfill({ json: { csrf_token: "test-csrf" } }));
  await page.route("**/api/assistant/agent/default/connect", route => route.fulfill({
    contentType: "text/event-stream", body: replay("ct_fixture", []),
  }));
  await page.route("**/api/assistant/info", route => route.fulfill({ json: { agents: { default: {} } } }));
});

for (const status of [403, 404]) {
  test(`discovery HTTP ${status} shows Overview at the console root`, async ({ page }) => {
    const assistantRequests: string[] = [];
    page.on("request", request => { if (request.url().includes("/api/assistant/")) assistantRequests.push(new URL(request.url()).pathname); });
    await page.route("**/api/assistant/info", route => route.fulfill({ status }));
    await page.goto(prefix + "/");
    await expect(page.getByRole("heading", { name: "Overview", exact: true })).toBeVisible();
    expect(new URL(page.url()).pathname).toBe(prefix + "/");
    await expect(page.getByLabel("Message to assistant")).toHaveCount(0);
    expect(assistantRequests).toEqual([prefix + "/api/assistant/info"]);
  });
}

test("chat attaches scoped router visuals to their own turn and preserves the report period", async ({ page, baseURL }) => {
  const requests: string[] = [];
  page.on("request", request => requests.push(request.url()));
  await page.route("**/api/assistant/csrf", route => route.fulfill({ json: { csrf_token: "test-csrf" } }));
  const period = { from: "2026-11-28T00:00:00Z", to: "2026-11-29T00:00:00Z" };
  const chart = { chart_id: "requests", title: "Hourly requests", alternative_presets: ["Cost", "Latency And Duration"], ...period, x_axis: { label: "Time", type: "time", unit: "UTC hour" }, y_axis: { label: "Requests", type: "number" }, series: [{ name: "Cost", unit: "usd", color_key: "blue", points: [{ x: "group-a", y: 0.00012345 }] }, { name: "Throughput", unit: "tokens_per_sec", color_key: "green", points: [{ x: "bucket-2", y: 12345.678901 }] }] };
  const summary = { summary: { requests: 7, totalTokens: 1234 }, byGroup: [{ key: "group-b", requests: 7 }], period, href: "https://example.invalid/export" };
  let run = 0;
  await page.route("**/api/assistant/agent/default/run", route => {
    const request = route.request();
    expect(request.method()).toBe("POST");
    expect(request.headers()["x-csrf-token"]).toBe("test-csrf");
    const { threadId, runId, messages } = request.postDataJSON();
    const first = run++ === 0;
    expect(messages.at(-1).content).toBe(first ? "Chart request volume" : "Summarize usage");
    const messageId = runId + "-answer";
    const events = [
      { type: "RUN_STARTED", threadId, runId },
      { type: "CUSTOM", name: first ? "chart_metrics" : "getAdminReportSummary", value: first ? chart : summary },
      { type: "TEXT_MESSAGE_START", messageId, role: "assistant" },
      { type: "TEXT_MESSAGE_CONTENT", messageId, delta: first ? '<img src="https://example.invalid/image">' : "Usage for this period." },
      { type: "TEXT_MESSAGE_END", messageId },
      { type: "RUN_FINISHED", threadId, runId },
    ];
    return route.fulfill({ contentType: "text/event-stream", body: events.map(event => "data: " + JSON.stringify(event) + "\n\n").join("") });
  });
  await page.goto(prefix + "/");
  await expect(page.getByLabel("Signed-in user")).toHaveText("basic:operator");
  await expect(page.getByRole("contentinfo").getByText("beta", { exact: true })).toBeVisible();
  await expect(page.getByRole("contentinfo")).toContainText("Commit fixturecommi");
  await page.getByRole("button", { name: "Chart request volume" }).click();
  const turns = page.getByRole("article", { name: "Conversation turn" });
  await expect(turns.first()).toContainText("Hourly requests");
  await expect(turns.first()).toContainText('<img src="https://example.invalid/image">');
  const offer = "You can also chart Cost or Latency And Duration.";
  await expect(turns.first().getByRole("paragraph").filter({ hasText: offer })).toBeVisible();
  await expect(turns.first().locator("canvas")).toHaveCount(1);
  await turns.first().getByRole("button", { name: "View chart data" }).click();
  await expect(turns.first().getByRole("table").getByRole("cell")).toHaveText(["Cost", "group-a", "0.00012345", "Throughput", "bucket-2", "12345.678901"]);
  await page.getByLabel("Message to assistant").fill("Summarize usage");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(turns).toHaveCount(2);
  await expect(turns.nth(1).getByText(offer)).toHaveCount(0);
  await expect(turns.nth(1).getByRole("table")).toContainText("group-b");
  await expect(turns.nth(1)).toContainText("1,234");
  await expect(turns.first()).not.toContainText("group-b");
  const link = turns.first().getByRole("link", { name: "Open full report" });
  const fullReport = new URL((await link.getAttribute("href"))!);
  expect(fullReport.pathname).toBe(prefix + "/reports");
  expect(fullReport.searchParams.get("tab")).toBe("overview");
  expect(fullReport.searchParams.get("from")).toBe(period.from);
  expect(fullReport.searchParams.get("to")).toBe(period.to);
  const load = page.waitForRequest(request => new URL(request.url()).pathname === prefix + "/api/reports/summary");
  await link.click();
  const params = new URL((await load).url()).searchParams;
  expect(params.get("from")).toBe(period.from);
  expect(params.get("to")).toBe(period.to);
  expect(params.has("since")).toBe(false);
  await expect(page.getByRole("heading", { name: "Overview", exact: true })).toBeVisible();
  expect(requests.every(url => new URL(url).origin === baseURL)).toBe(true);
  expect(requests.filter(url => url.endsWith("/api/assistant/info"))).toHaveLength(1);
});

test("OIDC mobile home links to standalone reports; reload and history restore the right surface", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.route("**/admin/auth/me", route => route.fulfill({ json: { ok: true, source: "oidc_session", subject: "oidc-operator" } }));
  await page.goto(prefix + "/");
  await expect(page.getByLabel("Signed-in user")).toHaveText("oidc-operator");
  await expect(page.getByLabel("Message to assistant")).toBeInViewport();
  await page.getByRole("link", { name: "Reports", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Groups", exact: true })).toBeVisible();
  await page.reload();
  await expect(page.getByLabel("Message to assistant")).toHaveCount(0);
  await page.goBack();
  await expect(page.getByLabel("Message to assistant")).toBeVisible();
  await expect(page).toHaveURL(new RegExp(prefix + "/$"));
});

test("CSRF denial displays a recoverable error without sending the prompt", async ({ page }) => {
  await page.route("**/api/assistant/info", route => route.fulfill({ json: { agents: { default: {} } } }));
  await page.route("**/api/assistant/csrf", route => route.fulfill({ status: 403 }));
  const runs: string[] = [];
  page.on("request", request => { if (request.url().endsWith("/run")) runs.push(request.url()); });
  await page.goto(prefix + "/");
  await page.getByLabel("Message to assistant").fill("Show requests");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("HTTP 403");
  expect(runs).toEqual([]);
});

test("stream and HTTP failures show local classifications and clear on retry", async ({ page }) => {
  const privateText = "private upstream diagnostics";
  const consoleMessages: string[] = [];
  page.on("console", msg => consoleMessages.push(msg.text()));
  await page.route("**/api/assistant/info", route => route.fulfill({ json: { agents: { default: {} } } }));
  await page.route("**/api/assistant/csrf", route => route.fulfill({ json: { csrf_token: "test-csrf" } }));
  let attempt = 0;
  await page.route("**/api/assistant/agent/default/run", route => {
    const { runId, threadId } = route.request().postDataJSON();
    attempt++;
    if (attempt === 3) return route.fulfill({ status: 429, body: privateText });
    const end = attempt === 4 ? { type: "RUN_ERROR", code: "tokens", message: "Answer truncated before a complete sentence." } :
      attempt === 5 ? { type: "RUN_FINISHED", runId, threadId } :
      { type: "RUN_ERROR", code: attempt === 1 ? "provider-timeout" : privateText, message: privateText };
    return route.fulfill({ contentType: "text/event-stream", body: [{ type: "RUN_STARTED", runId, threadId }, end].map(event => "data: " + JSON.stringify(event) + "\n\n").join("") });
  });
  await page.goto(prefix + "/");
  for (const expected of ["provider timed out", "Assistant request failed", "HTTP 429", "Answer truncated before a complete sentence.", ""]) {
    await page.getByLabel("Message to assistant").fill("Show requests");
    await page.getByRole("button", { name: "Send", exact: true }).click();
    await expect(page.getByRole("button", { name: "Stop", exact: true })).toHaveCount(0);
    if (expected) await expect(page.getByRole("alert")).toContainText(expected);
    else await expect(page.getByRole("alert")).toHaveCount(0);
    await expect(page.locator("body")).not.toContainText(privateText);
  }
  expect(consoleMessages.join("\n")).not.toContain(privateText);
});

test("native activity renderer reads through an opaque frame using session CSRF", async ({ page, baseURL }) => {
  const { readFileSync } = await import("node:fs");
  const script = readFileSync("../../assistantassets/frame.js", "utf8");
  const upstream = readFileSync("node_modules/@jetbrains/websandbox/dist/frame.js", "utf8").split("//# sourceMappingURL")[0];
  expect(script.endsWith(upstream)).toBe(true);
  const urls: string[] = [];
  const reads: unknown[] = [];
  page.on("request", req => urls.push(req.url()));
  await page.route("**/api/assistant/sandbox/frame", route => route.fulfill({
    contentType: "text/html", headers: { "Content-Security-Policy": "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'none'; img-src data:; font-src data:; form-action 'none'; base-uri 'none'; frame-src 'none'; object-src 'none'; frame-ancestors 'self'; sandbox allow-scripts" },
    body: "<!doctype html><html><head></head><body><script>" + script + "</script></body></html>",
  }));
  await page.route("**/api/assistant/sandbox/read", route => {
    expect(route.request().method()).toBe("POST");
    expect(route.request().headers()["x-csrf-token"]).toBe("test-csrf");
    const call = route.request().postDataJSON();
    reads.push(call);
    const row = { requestId: "sample", timeUtc: "2026-11-29T00:00:00Z", status: 200, latencyMs: 12, tokens: 42 };
    const replies: Record<string, unknown> = {
      getReportSummary: { requests: 23, errors: 0, tokens: 500, costUsd: 7 },
      getMetricSeries: { metric: "requests", series: [{ name: "total", points: [{ x: "today", y: 23 }] }] },
      listRequests: { requests: [row] }, getRequest: row,
      listPolicySets: { rows: [{ id: "live", name: "Production policy", status: "active", version: 12 }] },
      getProvider: { rows: [{ id: "pool", dialect: "openai-chat" }] },
      getCallerQuotaPivot: { rows: [{ user: "operator", callerKey: "client-a", dailyRequestLimit: null, remainingRequests: null, unlimited: false, source: "global_default", scope: "router", bounds: [{ dimension: "month.tokens", amount: 12345, unit: "tokens", source: "global_default", scope: "router" }] }] },
      getSecurityEvents: { events: [{ timeUtc: row.timeUtc, status: 403, outcome: "denied" }] },
    };
    return route.fulfill({ json: replies[call.name] });
  });
  await page.route("**/api/assistant/csrf", route => route.fulfill({ json: { csrf_token: "test-csrf" } }));
  const bindings = [
    { name: "getReportSummary", args: { since: "6h" } }, { name: "getMetricSeries", args: { metric: "tokens", group_by: "provider" } },
    { name: "listRequests", args: { limit: 1 } }, { name: "getRequest", args: { request_id: "sample" } },
    { name: "getSecurityEvents", args: { since: "1h" } },
    { name: "listPolicySets", args: {} }, { name: "getProvider", args: { provider: "pool" } },
    { name: "getCallerQuotaPivot", args: {} },
  ];
  let runs = 0;
  await page.route("**/api/assistant/agent/default/run", route => {
    const { threadId, runId } = route.request().postDataJSON();
    const html = runs++ === 0 ? "<section><h2>Token usage by provider</h2>" + bindings.map(b => `<div data-source="${b.name}" data-args='${JSON.stringify(b.args)}'></div>`).join("") + "</section>" :
      '<section><a href="https://example.invalid">Overview</a></section>';
    const activity = { messageId: runId + "-visual", activityType: "open-generative-ui" };
    const events = [
      { type: "RUN_STARTED", threadId, runId },
      { type: "ACTIVITY_SNAPSHOT", ...activity, content: { generating: true, initialHeight: 240 } },
      { type: "ACTIVITY_DELTA", ...activity, patch: [
        { op: "add", path: "/html", value: [html] },
        { op: "add", path: "/htmlComplete", value: true },
        { op: "replace", path: "/generating", value: false },
      ] },
      { type: "RUN_FINISHED", threadId, runId },
    ];
    return route.fulfill({ contentType: "text/event-stream", body: events.map(e => "data: " + JSON.stringify(e) + "\n\n").join("") });
  });
  await page.goto(prefix + "/");
  await page.getByRole("button", { name: "Chart request volume" }).click();
  const frame = page.locator('iframe[title="Router report visual"]');
  await expect(frame).toHaveAttribute("sandbox", "allow-scripts");
  await expect(frame).toHaveAttribute("src", baseURL + prefix + "/api/assistant/sandbox/frame");
  const body = frame.contentFrame().locator("body");
  await expect(body).toContainText("Token usage by provider");
  await expect(body.getByRole("table")).toHaveCount(bindings.length);
  await expect(body.getByRole("table").first()).toContainText("500");
  await expect(body).toContainText("denied");
  await expect(body).toContainText("Production policy");
  await expect(body).toContainText("openai-chat");
  await expect(body).toContainText("No daily request limit");
  await expect(body).toContainText("month.tokens 12345 global_default router");
  expect(await body.evaluate(async () => {
    const policy = new Promise<string>(resolve => window.addEventListener("securitypolicyviolation", event => resolve(event.effectiveDirective), { once: true }));
    await fetch(location.href).catch(() => {});
    return policy;
  })).toBe("connect-src");
  expect(await body.evaluate(() => {
    let storage = "allowed";
    try { localStorage.getItem("probe"); } catch { storage = "denied"; }
    return { origin: self.origin, storage };
  })).toEqual({ origin: "null", storage: "denied" });
  expect(await frame.evaluate(el => (el as HTMLIFrameElement).contentDocument === null)).toBe(true);
  const href = await page.getByRole("link", { name: "Open full report" }).first().getAttribute("href");
  expect(new URL(href!).searchParams.get("since")).toBe("6h");
  await page.getByLabel("Message to assistant").fill("Show a second visual");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.getByRole("log")).toContainText("Visual unavailable.");
  await expect(frame).toHaveCount(1);
  expect(reads).toEqual(bindings);
  expect(urls.every(url => new URL(url).origin === baseURL)).toBe(true);
});

test("renders safe GFM and keeps interrupted output through retry", async ({page}) => {
  await page.route("**/api/assistant/csrf", route => route.fulfill({json:{csrf_token:"test"}}));
  let runs = 0;
  await page.route("**/api/assistant/agent/default/run", route => {
    const {threadId,runId,messages} = route.request().postDataJSON();
    expect(messages.at(-1).content).toBe("Chart request volume");
    const first = ++runs === 1;
    const text = first ? "| Label | Value |\n|---|---|\n| **One** | `Two` |\n\n- Item\n\n[unsafe](javascript:alert(1)) ![image](https://invalid.example/model.png) <img src=x onerror=alert(1)>" : "Finished after retry.";
    const messageId = runId+"-text";
    const events = [{type:"RUN_STARTED",threadId,runId},{type:"TEXT_MESSAGE_START",messageId,role:"assistant"},
      {type:"TEXT_MESSAGE_CONTENT",messageId,delta:text},{type:"TEXT_MESSAGE_END",messageId},
      first ? {type:"RUN_ERROR",code:"router-restarting",message:"restart"} : {type:"RUN_FINISHED",threadId,runId}];
    return route.fulfill({contentType:"text/event-stream",body:events.map(e=>"data: "+JSON.stringify(e)+"\n\n").join("")});
  });
  await page.goto(prefix+"/");
  await page.getByRole("button",{name:"Chart request volume"}).click();
  const log = page.getByRole("log");
  await expect(log.getByRole("cell",{name:"One"})).toBeVisible();
  await expect(log.locator("td strong")).toHaveText("One");
  await expect(log.locator("td code")).toHaveText("Two");
  await expect(log.getByRole("listitem")).toHaveText("Item");
  await expect(log.locator("img, script, a[href], [onerror]")).toHaveCount(0);
  await expect(page.getByRole("alert")).toHaveText("The router restarted while answering. Ask again.");
  await expect(log.getByText("Incomplete answer")).toBeVisible();
  await log.getByRole("button",{name:"Retry"}).click();
  await expect(log.getByText("Finished after retry.")).toBeVisible();
  expect(runs).toBe(2);
});

test("key metadata tools render fixed, separate tables and reject malformed results", async ({page}) => {
  const caller = { id:"caller-first", kind:"caller", owner:"demo-user", project:"demo", environment:"prod",
    status:"active", created:"2026-11-01", expiry:"", lastUsed:"2026-11-29", permissions:"read", groups:"summary" };
  const client = { id:"service-client", kind:"credential", status:"active" };
  await page.route("**/api/assistant/csrf", route => route.fulfill({json:{csrf_token:"fixture"}}));
  await page.route("**/api/assistant/agent/default/run", route => {
    const {threadId,runId,messages} = route.request().postDataJSON();
    expect(messages.at(-1).content).toBe("list of api keys");
    const custom = (name:string,value:unknown) => ({type:"CUSTOM",name,value});
    const events = [{type:"RUN_STARTED",threadId,runId},
      custom("listCallers",{rows:[{...caller,honeytoken:false}]}), custom("listCallers",{rows:[caller]}), custom("getCallerQuota",{rows:[{...caller,id:"quota-id",quota:"Daily: 42 requests (global_default, global); monthly: 80 requests (key, visible)"}, {...caller,id:"no-quota"}]}),
      custom("listAdminClients",{rows:[client]}), custom("getAdminClient",{rows:[{...client,id:"client-detail"}]}),
      custom("getAdminClientAccessReview",{rows:[]}),
      custom("listCallers",{rows:[caller,{...caller,token:"unexpected-field"}]}),
      custom("getAdminClient",{rows:[client],title:"Untrusted title"}),
      custom("listCallers",{rows:[{...caller,honeytoken:"false"}]}),
      custom("getAdminClient",{rows:[{...client,permissions:["unexpected"]}]}),
      ...["listCallers","listAdminClients","getAdminClient","getAdminClientAccessReview"].map(name =>
        custom(name,{rows:[{...caller,quota:"unexpected quota"}]})),
      custom("getCallerQuota",{rows:[{...caller,quota:100}]}),
      custom("unrecognizedOperation",{rows:[client]}), {type:"RUN_FINISHED",threadId,runId}];
    return route.fulfill({contentType:"text/event-stream",body:events.map(e=>"data: "+JSON.stringify(e)+"\n\n").join("")});
  });
  await page.goto(prefix+"/");
  await page.getByLabel("Message to assistant").fill("list of api keys");
  await page.getByRole("button",{name:"Send",exact:true}).click();
  const log = page.getByRole("log");
  const callers = log.getByRole("region",{name:"Caller API keys",exact:true});
  const admins = log.getByRole("region",{name:"Admin clients and credentials",exact:true});
  await expect(callers).toHaveCount(3);
  await expect(admins).toHaveCount(3);
  const table = callers.first().getByRole("table");
  await expect(table.getByRole("columnheader")).toHaveText(["ID","Kind","Owner","Project","Environment","Status","Created","Expiry","Last used","Permissions","Groups","Honeytoken"]);
  await expect(table.getByRole("cell")).toHaveText(["caller-first","caller","demo-user","demo","prod","active","2026-11-01","-","2026-11-29","read","summary","no"]);
  await expect(admins.first().getByRole("table")).toContainText("service-client");
  await expect(callers.nth(1).getByRole("columnheader",{name:"Honeytoken"})).toHaveCount(0);
  await expect(admins.first().getByRole("columnheader",{name:"Honeytoken"})).toHaveCount(0);
  const quotaTable = callers.nth(2).getByRole("table");
  await expect(log.getByRole("columnheader",{name:"Effective quota",exact:true})).toHaveCount(1);
  await expect(quotaTable.getByRole("row").filter({hasText:"quota-id"}).getByRole("cell").last()).toHaveText("Daily: 42 requests (global_default, global); monthly: 80 requests (key, visible)");
  await expect(quotaTable.getByRole("row").filter({hasText:"no-quota"}).getByRole("cell").last()).toHaveText("-");
  await expect(admins.nth(1)).toContainText("client-detail");
  await expect(admins.last().getByText("No rows for the selected filters.",{exact:true})).toBeVisible();
  await expect(log.getByRole("button",{name:/CSV/})).toHaveCount(0);
  await expect(log.getByRole("link")).toHaveCount(0);
});

test("scoped results group caller quotas and render security drill-down and provider spend", async ({ page }) => {
  const timeUtc = "2026-11-29T01:23:45Z";
  const requestId = "fixture-request-7";
  const quota = (user: string, callerKey: string, dailyRequestLimit: number | null, remainingRequests: number | null) =>
    ({ user, callerKey, dailyRequestLimit, remainingRequests, unlimited: false, source: "key", scope: callerKey });
  const quotas = [{...quota("Ada", "writer", null, null), unlimited:true, status:"active", source:"global_default", scope:"global"}, {...quota("Pat", "disabled", null, null), bounds:[{dimension:"month.requests",amount:4500,unit:"requests",source:"key",scope:"disabled"}]}, {...quota("Ada", "exhausted", 9, 0),source:"global_default",scope:"global", bounds:[
    {dimension:"day.tokens",amount:100,unit:"tokens",source:"key",scope:"exhausted"},
    {dimension:"month.tokens",amount:800,unit:"tokens",source:"project_default",scope:"demo"},
    {dimension:"lifetime_tokens",amount:10000,unit:"tokens",source:"global_default",scope:"global"},
  ]}];
  const event = { timeUtc, status: 403, outcome: "forbidden", requestId };
  const detail = { timeUtc, status: 403, requestId, latencyMs: 14, tokens: 9 };
  const results = [
    ["getCallerQuotaPivot", { rows: quotas }],
    ["getSecurityEvents", { events: [event, { timeUtc, status: 200, outcome: "allowed" }] }],
    ["getRequest", detail], ["listRequests", { requests: [detail] }],
    ["getSecurityEvents", { events: [{ ...event, requestId: ".." }] }],
    ["getCallerQuotaPivot", { rows: [{ ...quotas[0], token: "unexpected-field" }] }],
    ["getAdminReportSummary", { summary: { requests: 2 }, byGroup: [{ key: "models", requests: 2 }],
      byProvider: [{ key: "mock-secondary", requests: 2, totalCostUsd: 0.0045, secret: "unexpected-field" }] }],
  ];
  await page.route("**/api/assistant/csrf", route => route.fulfill({ json: { csrf_token: "fixture" } }));
  await page.route("**/api/assistant/agent/default/run", route => {
    const { threadId, runId } = route.request().postDataJSON();
    const events = [{ type: "RUN_STARTED", threadId, runId }, ...results.map(([name, value]) => ({ type: "CUSTOM", name, value })),
      { type: "RUN_FINISHED", threadId, runId }];
    return route.fulfill({ contentType: "text/event-stream", body: events.map(e => "data: " + JSON.stringify(e) + "\n\n").join("") });
  });
  await page.goto(prefix + "/");
  await page.getByLabel("Message to assistant").fill("Show quotas, incidents and provider spend");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  const pivot = page.getByRole("region", { name: "Caller quotas by user" });
  const ada = pivot.locator('th[scope="rowgroup"]').filter({ hasText: "Ada" });
  await expect(ada).toHaveAttribute("rowspan", "2");
  await expect(pivot.locator("tbody").first().getByRole("cell")).toHaveText(["writer", "Unlimited (explicit)", "Unlimited (explicit)", "-", "global_default", "global", "exhausted", "9", "0", "Daily 100 tokens (key, exhausted); Monthly 800 tokens (project_default, demo); Lifetime 10,000 tokens (global_default, global)", "global_default", "global"]);
  await expect(pivot.locator("tbody").last().getByRole("cell")).toHaveText(["disabled", "No daily request limit", "No daily request limit", "Monthly 4,500 requests (key, disabled)", "key", "disabled"]);
  await pivot.getByRole("textbox").fill("exhausted");
  await expect(ada).toHaveAttribute("rowspan", "1");
  const events = page.getByRole("region", { name: "Security events", exact: true });
  await expect(events.getByRole("cell")).toHaveText([timeUtc, "403", "forbidden", requestId, timeUtc, "200", "allowed", "-"]);
  await expect(events.getByRole("link")).toHaveAttribute("href", new RegExp(prefix + "/requests/" + requestId + "$"));
  await expect(page.getByRole("region", { name: "Request details" }).getByRole("cell")).toHaveText([requestId, timeUtc, "403", "14", "9"]);
  const report = page.getByRole("region", { name: "Report summary" });
  await expect(report.getByRole("table")).toHaveCount(2);
  await expect(report.getByRole("table").filter({ hasText: "Provider" }).getByRole("cell")).toHaveText(["mock-secondary", "2", "-", "$0.0045"]);
  await expect(report.getByRole("table").filter({ hasText: "Model group" })).toContainText("models");
  await expect(page.getByRole("log")).not.toContainText("unexpected-field");
});

test("starting discovery backs off until ready and a later run 503 stays an error", async ({ page }) => {
  let polls = 0;
  await page.route("**/api/assistant/info", route => ++polls < 3
    ? route.fulfill({status:202, json:{runtime:{state:"starting"}, agents:{}}})
    : route.fulfill({json:{runtime:{state:"ready"}, agents:{default:{}}}}));
  await page.route("**/api/assistant/csrf", route => route.fulfill({json:{csrf_token:"fixture"}}));
  await page.route("**/api/assistant/agent/default/run", route => route.fulfill({status:503}));
  await page.goto(prefix + "/");
  await expect(page.getByText("Assistant is starting", {exact:true})).toBeVisible();
  await expect(page.getByLabel("Message to assistant")).toHaveCount(0);
  await page.getByLabel("Message to assistant").fill("Show requests");
  await page.getByRole("button", {name:"Send", exact:true}).click();
  await expect(page.getByRole("alert")).toContainText("503");
  expect(polls).toBe(3);
});

test("leaving the assistant during startup cancels discovery polling", async ({ page }) => {
  let polls = 0;
  await page.route("**/api/assistant/info", route => {
    polls++;
    return route.fulfill({status:202, json:{runtime:{state:"starting"}, agents:{}}});
  });
  await page.clock.install();
  await page.goto(prefix + "/");
  await expect(page.getByText("Assistant is starting", {exact:true})).toBeVisible();
  // Restore a report history entry in the same document. Its cleanup must
  // cancel the timer even though the browser still has the React app mounted.
  await page.evaluate(path => {
    history.pushState({}, "", path);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, prefix + "/reports");
  await expect(page.getByText("Assistant is starting", {exact:true})).toHaveCount(0);
  const count = polls;
  await page.clock.runFor(10000);
  expect(polls).toBe(count);
});

test("failed discovery shows an error and keeps reports accessible", async ({ page }) => {
  await page.route("**/api/assistant/info", route => route.fulfill({status:503, json:{runtime:{state:"failed"},agents:{}}}));
  await page.goto(prefix + "/");
  await expect(page.getByRole("alert")).toContainText("unavailable");
  await expect(page.getByRole("link", {name:"Reports", exact:true})).toBeVisible();
  await expect(page.getByLabel("Message to assistant")).toHaveCount(0);
});

for (const kind of ["bar", "grouped_bar", "stacked_bar", "line", "area", "pie", "donut", "scatter", "heatmap", "table"]) {
  test("render_chart displays " + kind + " from the controlled event", async ({ page }) => {
    const errors: string[] = [];
    page.on("pageerror", e => errors.push(e.message));
    const columns = ["bucket","provider","modelGroup","requests","errors","spendUsd"].map(key=>({key,label:key}));
    const rows = [
      {bucket:"09:00",provider:"alpha",modelGroup:"fast",requests:3,errors:0,spendUsd:0.000123},
      {bucket:"10:00",provider:"beta",modelGroup:"deep",requests:7,errors:1,spendUsd:12345.678901},
    ];
    const chart = {kind,title:"Scoped usage",columns,rows,x:kind==="scatter"?"requests":"bucket",
      y:kind==="heatmap"?"provider":"spendUsd",...(kind==="heatmap"?{value:"spendUsd"}:{}),
      ...(["grouped_bar","stacked_bar","area","line","scatter"].includes(kind)?{series:"provider"}:{})};
    await page.route("**/api/assistant/csrf", route => route.fulfill({json:{csrf_token:"fixture"}}));
    await page.route("**/api/assistant/agent/default/run", route => {
      const {threadId,runId}=route.request().postDataJSON();
      const events=[{type:"RUN_STARTED",threadId,runId},
        {type:"CUSTOM",name:"render_chart",value:{...chart,title:"Invalid result",rows:[{...rows[0],options:{}}]}},
        {type:"CUSTOM",name:"render_chart",value:chart},{type:"RUN_FINISHED",threadId,runId}];
      return route.fulfill({contentType:"text/event-stream",body:events.map(e=>"data: "+JSON.stringify(e)+"\n\n").join("")});
    });
    await page.goto(prefix + "/");
    await page.getByLabel("Message to assistant").fill("Show scoped usage");
    await page.getByRole("button",{name:"Send",exact:true}).click();
    const result=page.getByRole("region",{name:"Scoped usage",exact:true});
    await expect(result).toHaveAttribute("data-chart-kind",kind);
    await expect(page.getByText("Invalid result")).toHaveCount(0);
    if (kind === "heatmap") {
      await expect(result.getByTitle("09:00 / alpha: 0.000123")).toHaveText("0.000123");
      await expect(result.getByTitle("10:00 / beta: 12345.678901")).toHaveText("12345.678901");
    } else if (kind !== "table") {
      const canvas=result.getByRole("img",{name:"Scoped usage"});
      await expect(canvas).toBeVisible();
      await expect.poll(()=>canvas.evaluate(el=>{
        const c=el as HTMLCanvasElement;
        return c.getContext("2d")!.getImageData(0,0,c.width,c.height).data.some(n=>n!==0);
      })).toBe(true);
    }
    if (kind !== "table") await result.getByRole("button",{name:"View chart data"}).click();
    await expect(result.getByRole("columnheader")).toHaveCount(6);
    await expect(result.getByRole("cell")).toHaveText(["09:00","alpha","fast","3","0","0.000123","10:00","beta","deep","7","1","12345.678901"]);
    await expect(result.getByRole("link")).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

for (const summed of [false, true]) {
  test("remaining quotas display beside " + (summed ? "finite user sums" : "key series"), async ({page}) => {
    const title = "Remaining quotas";
    const measure = summed ? "Sum of finite daily requests remaining" : "Daily requests remaining";
    const chart = {
      title, kind: summed ? "bar" : "grouped_bar", x:"user", y:"remainingRequests",
      ...(summed ? {} : {series:"callerKey"}),
      columns:[{key:"user",label:"User"}, ...(summed ? [] : [{key:"callerKey",label:"Caller key"}]),
        {key:"remainingRequests",label:measure}],
      rows: summed ? [{user:"mixed",remainingRequests:12},{user:"spent",remainingRequests:0}] :
        [{user:"mixed",callerKey:"finite",remainingRequests:12},{user:"spent",callerKey:"empty",remainingRequests:0}],
      notes:["mixed / open — Unlimited","other / unmetered — Unlimited","spent / empty — 0 daily requests remaining"]
    };
    await page.route("**/api/assistant/csrf", r => r.fulfill({json:{csrf_token:"fixture"}}));
    await page.route("**/api/assistant/agent/default/run", route => {
      const {threadId,runId} = route.request().postDataJSON();
      const events = [{type:"RUN_STARTED",threadId,runId},{type:"CUSTOM",name:"render_chart",value:chart},
        {type:"RUN_FINISHED",threadId,runId}];
      return route.fulfill({contentType:"text/event-stream",body:events.map(e=>"data: "+JSON.stringify(e)+"\n\n").join("")});
    });
    await page.goto(prefix + "/");
    await page.getByLabel("Message to assistant").fill(title);
    await page.getByRole("button",{name:"Send",exact:true}).click();
    const result = page.getByRole("region",{name:title,exact:true});
    await expect(result.getByRole("img",{name:title})).toBeVisible();
    await expect(result.getByText(measure + (summed ? " per user" : " by caller key per user"),{exact:true})).toBeVisible();
    await expect(result.getByRole("listitem")).toHaveText(chart.notes);
    await result.getByRole("button",{name:"View chart data"}).click();
    await expect(result.getByRole("cell")).toHaveText(summed ? ["mixed","12","spent","0"] :
      ["mixed","finite","12","spent","empty","0"]);
  });
}

test("usage breakdown renders the scoped model group totals without a chart call", async ({page})=>{
  await page.route("**/api/assistant/csrf", r=>r.fulfill({json:{csrf_token:"fixture"}}));
  await page.route("**/api/assistant/agent/default/run",route=>{
    const {threadId,runId}=route.request().postDataJSON();
    const value={from:"2026-01-01T00:00:00Z",to:"2026-01-02T00:00:00Z",step:"total",group_by:"model_group",
      rows:[{modelGroup:"analysis",requests:15,errors:2,tokens:12345,spendUsd:0.016001},
            {modelGroup:"summary",requests:12,errors:0,tokens:100,spendUsd:0}]};
    const events=[{type:"RUN_STARTED",threadId,runId},{type:"CUSTOM",name:"getUsageBreakdown",value},
      {type:"RUN_FINISHED",threadId,runId}];
    return route.fulfill({contentType:"text/event-stream",body:events.map(e=>"data: "+JSON.stringify(e)+"\n\n").join("")});
  });
  await page.goto(prefix+"/");
  await page.getByLabel("Message to assistant").fill("Show model group totals");
  await page.getByRole("button",{name:"Send",exact:true}).click();
  const table=page.getByRole("region",{name:"Usage by model group",exact:true}).getByRole("table");
  await expect(table.getByRole("columnheader")).toHaveText(["Model group","Requests","Errors","Tokens","Spend (USD)"]);
  await expect(table.getByRole("cell")).toHaveText(["analysis","15","2","12345","0.016001","summary","12","0","100","0"]);
});

test("reload restores the current thread and clearing requires confirmation", async ({ page }) => {
  let cleared = false;
  let deletes = 0;
  await page.route("**/api/assistant/thread", route => {
    if (route.request().method() === "DELETE") {
      expect(route.request().headers()["x-csrf-token"]).toBe("test-csrf");
      cleared = true;
      deletes++;
      return route.fulfill({ status: 204 });
    }
    return route.fulfill({ json: { threadId: cleared ? "ct_new" : "ct_saved" } });
  });
  await page.route("**/api/assistant/agent/default/connect", route => {
    expect(route.request().postDataJSON().threadId).toBe(cleared ? "ct_new" : "ct_saved");
    const messages = cleared ? [] : [
      { id: "question", role: "user", content: "What is the total?" },
      { id: "answer", role: "assistant", content: "The total is seven." },
    ];
    return route.fulfill({ contentType: "text/event-stream", body: replay(cleared ? "ct_new" : "ct_saved", messages) });
  });
  await page.goto(prefix + "/");
  await expect(page.getByText("The total is seven.")).toBeVisible();
  await page.reload();
  await expect(page.getByText("The total is seven.")).toBeVisible();
  page.once("dialog", dialog => dialog.dismiss());
  await page.getByRole("button", { name: "New conversation" }).click();
  expect(deletes).toBe(0);
  page.once("dialog", dialog => dialog.accept());
  await page.getByRole("button", { name: "New conversation" }).click();
  await expect(page.getByText("The total is seven.")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Chart request volume" })).toBeVisible();
  expect(deletes).toBe(1);
});

test("replay obtains current form and proposal state from the scoped record endpoints", async ({page})=>{
  const id="a".repeat(64), proposal="b".repeat(64);
  const messages=[{id:"q",role:"user",content:"Review this change"}];
  await page.route("**/api/assistant/forms?*",route=>route.fulfill({json:{forms:[{form_id:id,state:"submitted",operation:"updateCallerQuota"}]}}));
  await page.route("**/api/assistant/approvals?*",route=>route.fulfill({json:{proposals:[{...destructiveProposal,proposal_id:proposal,state:"expired"}]}}));
  await page.route("**/api/assistant/agent/default/connect",route=>{
    const original=replay("ct_fixture",messages);
    const refs={type:"CUSTOM",name:"conversation_results",value:[
      {turn:"q",name:"request_input",value:{form_id:id}},
      {turn:"q",name:"proposal",value:{proposal_id:proposal}},
    ]};
    return route.fulfill({contentType:"text/event-stream",body:original.replace('data: {"type":"RUN_FINISHED"', 'data: '+JSON.stringify(refs)+'\n\ndata: {"type":"RUN_FINISHED"')});
  });
  await page.goto(prefix+"/");
  await expect(page.getByText("Form submitted.")).toBeVisible();
  await expect(page.getByText("This proposal expired.")).toBeVisible();
});

const destructiveProposal = {
  proposal_id: "server-issued-test-reference",
  operation_id: "revokeCaller", method: "POST", path: "/admin/v1/callers/example/revoke",
  etag: '"version-5"', destructive: true, confirmation_text: "POST /admin/v1/callers/example/revoke",
};

async function proposeChange(page: import("@playwright/test").Page, proposal: Record<string, unknown> = destructiveProposal) {
  const turns: unknown[] = [];
  let tokens = 0;
  await page.route("**/api/assistant/csrf", route => route.fulfill({ json: { csrf_token: "session-csrf-" + (++tokens) } }));
  await page.route("**/api/assistant/agent/default/run", route => {
    const input = route.request().postDataJSON();
    turns.push(input);
    const { threadId, runId } = input;
    const events = [
      { type: "RUN_STARTED", threadId, runId },
      ...(turns.length === 1 ? [{ type: "CUSTOM", name: "proposal", value: proposal }] : []),
      { type: "RUN_FINISHED", threadId, runId },
    ];
    return route.fulfill({ contentType: "text/event-stream", body: events.map(e => "data: " + JSON.stringify(e) + "\n\n").join("") });
  });
  await page.goto(prefix + "/");
  await page.getByLabel("Message to assistant").fill("Propose the change");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  return turns;
}

test("backup confirmation displays the accepted operation without a revision", async ({page}) => {
  const id = "a".repeat(32);
  await page.route("**/api/assistant/apply", route => route.fulfill({status: 202, json: {operation_id: id, status: "accepted"}}));
  await proposeChange(page, {proposal_id: "backup-1", operation_id: "startControlPlaneBackup", method: "POST",
    path: "/admin/v1/control-plane/backups", destructive: false, confirmation_text: ""});
  const card = page.getByRole("region", {name: "Proposed change"});
  await expect(card).not.toContainText("ETag");
  await card.getByRole("button", {name: "Confirm change"}).click();
  await expect(card.getByRole("status")).toContainText("Backup accepted. Operation ID " + id);
});

test("destructive confirmation sends only the reviewed reference and typed text with session CSRF", async ({ page, baseURL }) => {
  const applies: unknown[] = [];
  await page.route("**/api/assistant/apply", route => {
    const request = route.request();
    expect(request.url()).toBe(baseURL + prefix + "/api/assistant/apply");
    expect(request.method()).toBe("POST");
    expect(request.headers()["x-csrf-token"]).toBe("session-csrf-3");
    applies.push(request.postDataJSON());
    return route.fulfill({ json: { ok: true, privateValue: "browser-result-fixture" } });
  });
  const turns = await proposeChange(page);
  const card = page.getByRole("region", { name: "Proposed change" });
  await expect(card).toContainText("POST /admin/v1/callers/example/revoke");
  await expect(card).toContainText('"version-5"');
  const confirm = card.getByRole("button", { name: "Confirm change" });
  await expect(confirm).toBeDisabled();
  const input = card.getByLabel("Destructive confirmation");
  await input.fill("post /admin/v1/callers/example/revoke");
  await expect(confirm).toBeDisabled();
  await input.fill(destructiveProposal.confirmation_text + " ");
  await expect(confirm).toBeDisabled();
  await input.fill(destructiveProposal.confirmation_text);
  await expect(confirm).toBeEnabled();
  expect(applies).toHaveLength(0);
  await confirm.click();
  await expect(card.getByRole("status")).toHaveText("Change applied.");
  await expect(confirm).toHaveCount(0);
  expect(applies).toEqual([{ proposal_id: destructiveProposal.proposal_id, confirmation: destructiveProposal.confirmation_text }]);
  await page.getByLabel("Message to assistant").fill("Show current usage");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect.poll(() => turns.length).toBe(2);
  expect(JSON.stringify(turns[1])).not.toContain("browser-result-fixture");
  expect(JSON.stringify(turns[1])).not.toContain(destructiveProposal.proposal_id);
});

test("canceling a proposal never sends an apply request", async ({ page }) => {
  const applies: string[] = [];
  page.on("request", req => { if (req.url().endsWith("/apply")) applies.push(req.url()); });
  await proposeChange(page);
  const card = page.getByRole("region", { name: "Proposed change" });
  await card.getByRole("button", { name: "Cancel" }).click();
  await expect(card.getByRole("status")).toHaveText("Proposal canceled.");
  await expect(card.getByRole("button", { name: "Confirm change" })).toHaveCount(0);
  expect(applies).toEqual([]);
});

test("a stale ordinary proposal shows the conflict and requires a fresh review", async ({ page }) => {
  await page.route("**/api/assistant/apply", route => route.fulfill({ status: 412, body: "internal-diagnostic-fixture" }));
  await proposeChange(page, { ...destructiveProposal, operation_id: "updateCaller", method: "PATCH", path: "/admin/v1/callers/example", body:{rate:{rpm:77}}, destructive: false, confirmation_text: "" });
  const card = page.getByRole("region", { name: "Proposed change" });
  await expect(card.getByLabel("Destructive confirmation")).toHaveCount(0);
  await card.getByRole("button", { name: "Confirm change" }).click();
  await expect(card.getByRole("alert")).toContainText("proposal is stale");
  await expect(card).not.toContainText("internal-diagnostic-fixture");
  await expect(card.getByRole("button", { name: "Confirm change" })).toHaveCount(0);
});

test("normal quota proposal reviews body and applies only the issued reference once", async ({ page }) => {
  const posts: unknown[] = [];
  await page.route("**/api/assistant/apply", route => {
    expect(route.request().headers()["x-csrf-token"]).toBe("session-csrf-3");
    posts.push(route.request().postDataJSON());
    return route.fulfill({status:204});
  });
  await proposeChange(page, {...destructiveProposal, proposal_id:"quota-ref", operation_id:"updateCallerQuota",
    method:"POST",path:"/admin/v1/callers/example/quota",body:{quota:{day:{requests:250}}},destructive:false,confirmation_text:""});
  const card = page.getByRole("region",{name:"Proposed change"});
  await expect(card).toContainText("updateCallerQuota");
  await expect(card).toContainText("POST /admin/v1/callers/example/quota");
  await expect(card).toContainText('"requests": 250');
  await expect(card.getByRole("textbox")).toHaveCount(0);
  expect(posts).toEqual([]);
  await card.getByRole("button",{name:"Confirm change"}).click();
  await expect(card.getByRole("status")).toHaveText("Change applied.");
  expect(posts).toEqual([{proposal_id:"quota-ref", confirmation:""}]);
});

test("malformed destructive proposal never offers confirmation", async ({page}) => {
  await proposeChange(page, {...destructiveProposal, confirmation_text:""});
  await expect(page.getByRole("button",{name:"Send",exact:true})).toBeVisible();
  await expect(page.getByRole("region",{name:"Proposed change"})).toHaveCount(0);
});

test("reload restores the server's exact approval and confirmed state", async ({page}) => {
  let confirmed = false;
  await replayCards(page,()=>[{name:"proposal",value:{proposal_id:destructiveProposal.proposal_id}}]);
  await page.route("**/api/assistant/approvals?*", route => route.fulfill({
    json: { proposals: [{...destructiveProposal, state: confirmed ? "confirmed" : "pending"}] },
  }));
  await page.route("**/api/assistant/csrf", route => route.fulfill({json:{csrf_token:"fixture"}}));
  await page.route("**/api/assistant/apply", route => {
    expect(route.request().postDataJSON()).toEqual({proposal_id:destructiveProposal.proposal_id, confirmation:destructiveProposal.confirmation_text});
    confirmed = true;
    return route.fulfill({status:204});
  });
  await page.goto(prefix + "/");
  const card = page.getByRole("region", {name:"Proposed change"});
  await expect(card).toContainText(destructiveProposal.etag);
  await page.reload();
  await expect(card.getByRole("button", {name:"Confirm change"})).toBeDisabled();
  await card.getByLabel("Destructive confirmation").fill(destructiveProposal.confirmation_text);
  await card.getByRole("button", {name:"Confirm change"}).click();
  await expect(card.getByRole("status")).toHaveText("Change applied.");
  await page.reload();
  await expect(card.getByRole("status")).toHaveText("Change applied.");
  await expect(card.getByRole("button", {name:"Confirm change"})).toHaveCount(0);
});

test("requested input uses authenticated form fields, validates inline and restores the proposal", async ({page}) => {
  let state = "pending", submissions = 0;
  let issued = false;
  await replayCards(page,()=>issued ? [{name:"request_input",value:{form_id:"form-test"}}] : []);
  const form = () => ({form_id:"form-test",operation:"Edit connection",state,proposal_id:state==="submitted" ? "p-test" : undefined,fields:state === "pending" ? [
    {name:"label",label:"Display name",type:"text",prefill:"existing",required:true,suggestion:"Suggested name"},
    {name:"limit",label:"Limit",type:"number",min:1,max:100,unit:"requests",prefill:8,source:"global default"},
    {name:"enabled",label:"Enabled",type:"boolean",prefill:false},
    {name:"groups",label:"Groups",type:"multi-choice",choices:["analysis","chat"],prefill:["analysis"]},
    {name:"credential",label:"Credential",type:"secret",required:true},
  ] : null});
  const proposal = {proposal_id:"p-test",operation_id:"updateCaller",method:"PATCH",path:"/admin/v1/callers/test",
    etag:"revision",destructive:true,confirmation_text:"confirm test",body:{label:"existing"}};
  const fakeValue = "browser-only-fixture";
  const destinations: string[] = [];
  page.on("request",req => { if (req.postData()?.includes(fakeValue)) destinations.push(new URL(req.url()).pathname); });
  await page.route("**/api/assistant/forms?*",r => r.fulfill({json:{forms:issued ? [form()] : []}}));
  await page.route("**/api/assistant/approvals?*",r => r.fulfill({json:{proposals:state === "submitted" ? [proposal] : []}}));
  await page.route("**/api/assistant/csrf",r => r.fulfill({json:{csrf_token:"test-token"}}));
  await page.route("**/api/assistant/agent/default/run",r => {
    issued = true;
    const {threadId,runId} = r.request().postDataJSON();
    return r.fulfill({contentType:"text/event-stream",body:[
      {type:"RUN_STARTED",threadId,runId}, {type:"CUSTOM",name:"request_input",value:{form_id:"form-test"}},
      {type:"RUN_FINISHED",threadId,runId},
    ].map(e => "data: "+JSON.stringify(e)+"\n\n").join("")});
  });
  await page.route("**/api/assistant/forms/submit",r => {
    expect(r.request().headers()["x-csrf-token"]).toBe("test-token");
    expect(r.request().postDataJSON()).toEqual({form_id:"form-test",values:{label:"existing",limit:submissions ? 12 : 8,enabled:false,groups:["analysis"],credential:fakeValue}});
    if (++submissions === 1) return r.fulfill({status:422,json:{errors:{limit:"invalid"}}});
    state = "submitted";
    return r.fulfill({json:{form:form(),proposal}});
  });
  await page.goto(prefix + "/");
  await page.getByRole("button",{name:"Chart request volume"}).click();
  await expect(page.getByRole("article").getByRole("form",{name:"Requested input"})).toBeVisible();
  await page.getByLabel("Credential").fill(fakeValue);
  await page.reload();
  await expect(page.getByLabel("Credential")).toHaveValue("");
  await page.getByLabel("Credential").fill(fakeValue);
  await page.getByLabel("Credential").press("Tab");
  await expect(page.getByRole("button",{name:"Review change"})).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("spinbutton")).toBeFocused();
  await expect(page.getByRole("spinbutton")).toHaveAccessibleDescription("Check this value and try again.");
  await page.getByRole("spinbutton").fill("12");
  await page.getByRole("button",{name:"Review change"}).click();
  await expect(page.getByRole("status").filter({hasText:"Form submitted."})).toBeVisible();
  await page.reload();
  await expect(page.getByRole("region",{name:"Proposed change"})).toContainText("revision");
  await expect(page.getByRole("button",{name:"Confirm change"})).toBeDisabled();
  await page.getByLabel("Destructive confirmation").fill("confirm test");
  await expect(page.getByRole("button",{name:"Confirm change"})).toBeEnabled();
  await expect(page.getByRole("log")).not.toContainText(fakeValue);
  expect(destinations).toEqual(Array(2).fill(prefix+"/api/assistant/forms/submit"));
});

test("cancel bypasses required input, sends only the ID and restores the terminal outcome", async ({page}) => {
  let state = "pending";
  await replayCards(page,()=>[{name:"request_input",value:{form_id:"cancel-test"}}]);
  const form = () => ({form_id:"cancel-test",operation:"Edit settings",state,fields:[{name:"credential",label:"Credential",type:"secret",required:true}]});
  await page.route("**/api/assistant/forms?*",r => r.fulfill({json:{forms:[form()]}}));
  await page.route("**/api/assistant/csrf",r => r.fulfill({json:{csrf_token:"test-token"}}));
  await page.route("**/api/assistant/forms/cancel",r => {
    expect(r.request().postDataJSON()).toEqual({form_id:"cancel-test"});
    expect(r.request().headers()["x-csrf-token"]).toBe("test-token");
    state="cancelled";
    return r.fulfill({json:{form:form()}});
  });
  await page.goto(prefix+"/");
  await page.getByRole("button",{name:"Cancel form"}).press("Enter");
  await expect(page.getByRole("status").filter({hasText:"Form cancelled."})).toBeVisible();
  await page.reload();
  await expect(page.getByRole("status").filter({hasText:"Form cancelled."})).toBeVisible();
  await expect(page.getByLabel("Credential")).toHaveCount(0);
});

test("expiry reads the router outcome and a revoked grant clears restored controls", async ({page}) => {
  await replayCards(page,()=>[{name:"request_input",value:{form_id:"expiry"}}]);
  let reads = 0;
  await page.route("**/api/assistant/forms?*", r => {
    if (++reads > 2) return r.fulfill({status:403});
    const pending = reads === 1;
    return r.fulfill({json:{forms:[{form_id:"expiry",operation:"Edit settings",state:pending ? "pending" : "expired",
      expires_at:new Date(Date.now()+1200).toISOString(), fields:pending ? [{name:"label",label:"Display name",type:"text"}] : null}]}});
  });
  await page.goto(prefix+"/");
  await expect(page.getByLabel("Display name")).toBeVisible();
  await expect(page.getByRole("status").filter({hasText:"Form expired."})).toBeVisible();
  await expect(page.getByLabel("Display name")).toHaveCount(0);
  await page.reload();
  await expect(page.getByText("Review this change")).toBeVisible();
  await expect(page.getByRole("region",{name:"Edit settings"})).toHaveCount(0);
});

test("registry date, duration, choice and key-value controls submit typed values", async ({page}) => {
  const fields = [
    {name:"date",label:"Start date",type:"date"},
    {name:"ttl",label:"Duration",type:"duration"},
    {name:"env",label:"Environment",type:"single-choice",choices:["test","prod"]},
    {name:"labels",label:"Labels",type:"key-value"},
  ];
  await replayCards(page,()=>[{name:"request_input",value:{form_id:"settings"}}]);
  const form = {form_id:"settings",operation:"Edit settings",state:"pending",fields};
  await page.route("**/api/assistant/forms?*",r => r.fulfill({json:{forms:[form,
    {...form,form_id:"invalid",operation:"Invalid descriptor",fields:[{name:"key",label:"Unsafe",type:"secret",prefill:"never-display"}]}]}}));
  await page.route("**/api/assistant/csrf",r => r.fulfill({json:{csrf_token:"test-token"}}));
  const bodies: unknown[] = [];
  await page.route("**/api/assistant/forms/submit",r => {
    bodies.push(r.request().postDataJSON());
    return r.fulfill({status:422,json:{errors:{ttl:"invalid-duration"}}});
  });
  await page.goto(prefix+"/");
  await page.getByLabel("Start date").fill("2026-11-29");
  await page.getByRole("textbox",{name:"Duration"}).fill("1h");
  await page.getByRole("combobox",{name:"Environment"}).selectOption("test");
  const labels = page.getByRole("textbox",{name:"Labels"});
  await labels.fill("[]");
  await page.getByRole("button",{name:"Review change"}).click();
  await expect(labels).toBeFocused();
  await expect(labels).toHaveAccessibleDescription("Enter a JSON object with text values.");
  expect(bodies).toHaveLength(0);
  await labels.fill('{"team":"billing"}');
  await page.getByRole("button",{name:"Review change"}).click();
  await expect(page.getByRole("textbox",{name:"Duration"})).toBeFocused();
  expect(bodies).toEqual([{form_id:"settings",values:{date:"2026-11-29",ttl:"1h",env:"test",labels:{team:"billing"}}}]);
  await expect(page.getByRole("region",{name:"Invalid descriptor"})).toHaveCount(0);
});
