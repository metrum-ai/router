// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from "@playwright/test";

// Vite serves the embedded bundle. The router supplies the base on each page.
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
  const chart = { chart_id: "requests", title: "Requests by group", ...period, x_axis: { label: "Group", type: "category" }, y_axis: { label: "Requests", type: "number" }, series: [{ name: "Requests", unit: "requests", color_key: "blue", points: [{ x: "group-a", y: 4 }] }] };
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
  await expect(page.getByRole("contentinfo")).toContainText("Commit fixturecommi");
  await page.getByRole("button", { name: "Chart request volume" }).click();
  const turns = page.getByRole("article", { name: "Conversation turn" });
  await expect(turns.first()).toContainText("Requests by group");
  await expect(turns.first()).toContainText('<img src="https://example.invalid/image">');
  await turns.first().getByRole("button", { name: "View chart data" }).click();
  await expect(turns.first().getByRole("table")).toContainText("group-a");
  await page.getByLabel("Message to assistant").fill("Summarize usage");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(turns).toHaveCount(2);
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
    const end = attempt === 4 ? { type: "RUN_FINISHED", runId, threadId } :
      { type: "RUN_ERROR", code: attempt === 1 ? "provider-timeout" : privateText, message: privateText };
    return route.fulfill({ contentType: "text/event-stream", body: [{ type: "RUN_STARTED", runId, threadId }, end].map(event => "data: " + JSON.stringify(event) + "\n\n").join("") });
  });
  await page.goto(prefix + "/");
  for (const expected of ["provider timed out", "Assistant request failed", "HTTP 429", ""]) {
    await page.getByLabel("Message to assistant").fill("Show requests");
    await page.getByRole("button", { name: "Send", exact: true }).click();
    await expect(page.getByRole("button", { name: "Stop", exact: true })).toHaveCount(0);
    if (expected) await expect(page.getByRole("alert")).toContainText(expected);
    else await expect(page.getByRole("alert")).toHaveCount(0);
    await expect(page.locator("body")).not.toContainText(privateText);
  }
  expect(consoleMessages.join("\n")).not.toContain(privateText);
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

test("destructive confirmation sends only the reviewed reference and typed text with session CSRF", async ({ page, baseURL }) => {
  const applies: unknown[] = [];
  await page.route("**/api/assistant/apply", route => {
    const request = route.request();
    expect(request.url()).toBe(baseURL + prefix + "/api/assistant/apply");
    expect(request.method()).toBe("POST");
    expect(request.headers()["x-csrf-token"]).toBe("session-csrf-2");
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
    expect(route.request().headers()["x-csrf-token"]).toBe("session-csrf-2");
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
  await page.route("**/api/assistant/approvals", route => route.fulfill({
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
  const form = () => ({form_id:"form-test",operation:"Edit connection",state,fields:state === "pending" ? [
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
  await page.route("**/api/assistant/forms",r => r.fulfill({json:{forms:issued ? [form()] : []}}));
  await page.route("**/api/assistant/approvals",r => r.fulfill({json:{proposals:state === "submitted" ? [proposal] : []}}));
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
  const form = () => ({form_id:"cancel-test",operation:"Edit settings",state,fields:[{name:"credential",label:"Credential",type:"secret",required:true}]});
  await page.route("**/api/assistant/forms",r => r.fulfill({json:{forms:[form()]}}));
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
  let reads = 0;
  await page.route("**/api/assistant/forms", r => {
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
  await expect(page.getByRole("heading",{name:"What would you like to know?"})).toBeVisible();
  await expect(page.getByRole("region",{name:"Edit settings"})).toHaveCount(0);
});

test("registry date, duration, choice and key-value controls submit typed values", async ({page}) => {
  const fields = [
    {name:"date",label:"Start date",type:"date"},
    {name:"ttl",label:"Duration",type:"duration"},
    {name:"env",label:"Environment",type:"single-choice",choices:["test","prod"]},
    {name:"labels",label:"Labels",type:"key-value"},
  ];
  const form = {form_id:"settings",operation:"Edit settings",state:"pending",fields};
  await page.route("**/api/assistant/forms",r => r.fulfill({json:{forms:[form,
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
