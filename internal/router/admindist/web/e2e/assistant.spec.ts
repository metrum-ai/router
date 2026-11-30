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
