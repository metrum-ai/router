// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from "@playwright/test";

// Mount the production bundle under a configurable reports prefix in Vite preview.
const prefix = "/operations/reports";
test.beforeEach(async ({ page, baseURL }) => {
  await page.route("**/operations/reports/**", async route => {
    const path = new URL(route.request().url()).pathname.slice(prefix.length);
    if (path.startsWith("/api/")) return route.fallback();
    const local = path === "/assistant" ? "/" : path;
    await route.fulfill({ response: await route.fetch({ url: baseURL + local }) });
  });
});

test("denied discovery keeps assistant unavailable", async ({ page }) => {
  await page.route("**/api/assistant/info", route => route.fulfill({ status: 403 }));
  await page.goto(prefix + "/");
  await expect(page.getByRole("button", { name: "Assistant", exact: true })).toHaveCount(0);
});

test("loads on demand and renders same-origin AG-UI text and chart events", async ({ page, baseURL }) => {
  const requests: string[] = [];
  page.on("request", request => requests.push(request.url()));
  await page.route("**/api/assistant/info", route => route.fulfill({ json: { version: "1.90.2", mode: "sse", agents: { default: { name: "Router assistant" } } } }));
  await page.route("**/api/assistant/csrf", route => route.fulfill({ json: { csrf_token: "test-csrf" } }));
  const title = "Requests by group";
  const text = '<img src="https://example.invalid/image">';
  await page.route("**/api/assistant/agent/default/run", route => {
    const request = route.request();
    expect(request.method()).toBe("POST");
    expect(request.headers()["x-csrf-token"]).toBe("test-csrf");
    const { threadId, runId, messages } = request.postDataJSON();
    expect(messages.at(-1).content).toBe("Show requests");
    const value = { chart_id: "requests", title, x_axis: { label: "Group", type: "category" }, y_axis: { label: "Requests", type: "number" }, series: [{ name: "Requests", unit: "requests", color_key: "blue", points: [{ x: "group-a", y: 4 }] }] };
    const events = [
      { type: "RUN_STARTED", threadId, runId },
      { type: "CUSTOM", name: "chart_metrics", value },
      { type: "TEXT_MESSAGE_START", messageId: "answer", role: "assistant" },
      { type: "TEXT_MESSAGE_CONTENT", messageId: "answer", delta: text },
      { type: "TEXT_MESSAGE_END", messageId: "answer" },
      { type: "RUN_FINISHED", threadId, runId },
    ];
    return route.fulfill({ contentType: "text/event-stream", body: events.map(event => "data: " + JSON.stringify(event) + "\n\n").join("") });
  });
  await page.goto(prefix + "/");
  const open = page.getByRole("button", { name: "Assistant", exact: true });
  await expect(open).toBeVisible();
  const initialScripts = requests.filter(url => url.endsWith(".js")).length;
  await open.click();
  await expect(open).toHaveAttribute("aria-current", "page");
  await expect(page).toHaveURL(new RegExp(prefix + "/assistant$"));
  await page.getByLabel("Message to assistant").fill("Show requests");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.getByRole("log")).toContainText(text);
  await expect(page.getByRole("region", { name: "Admin assistant" })).toContainText(title);
  expect(requests.filter(url => url.endsWith(".js")).length).toBeGreaterThan(initialScripts);
  expect(requests.every(url => new URL(url).origin === baseURL)).toBe(true);
});

test("mobile navigation selects Assistant and returns to reports", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.route("**/api/assistant/info", route => route.fulfill({ json: { agents: { default: {} } } }));
  await page.goto(prefix + "/");
  const navigation = page.getByRole("button", { name: "Open report navigation" });
  await navigation.click();
  const drawer = page.getByRole("dialog", { name: "Report navigation" });
  await drawer.getByRole("button", { name: "Assistant", exact: true }).click();
  await expect(drawer).toBeHidden();
  await expect(page.getByLabel("Message to assistant")).toBeVisible();
  await page.reload();
  await expect(page.getByLabel("Message to assistant")).toBeVisible();
  await navigation.click();
  await expect(drawer.getByRole("button", { name: "Assistant", exact: true })).toHaveAttribute("aria-current", "page");
  await drawer.locator('[data-report-tab="groups"]').click();
  await expect(page.getByLabel("Message to assistant")).toHaveCount(0);
  await expect(page).toHaveURL(/tab=groups/);
  await page.goBack();
  await expect(page.getByLabel("Message to assistant")).toBeVisible();
  await page.goForward();
  await expect(page).toHaveURL(/tab=groups/);
  await expect(page.getByLabel("Message to assistant")).toHaveCount(0);
  await page.goto(prefix + "/assistant");
  await expect(page.getByLabel("Message to assistant")).toBeVisible();
});

test("CSRF denial displays a recoverable error without sending the prompt", async ({ page }) => {
  await page.route("**/api/assistant/info", route => route.fulfill({ json: { agents: { default: {} } } }));
  await page.route("**/api/assistant/csrf", route => route.fulfill({ status: 403 }));
  const runs: string[] = [];
  page.on("request", request => { if (request.url().endsWith("/run")) runs.push(request.url()); });
  await page.goto(prefix + "/assistant");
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
  await page.goto(prefix + "/assistant");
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
