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
