// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Run against the compiled admin-assistant example with generated usage traffic.
import assert from "node:assert/strict";
import { chromium } from "playwright";

const url = new URL(process.env.ASSISTANT_CONSOLE_URL ?? "http://127.0.0.1:8080/admin/");
const password = process.env.ASSISTANT_TEST_PASSWORD;
assert.ok(password, "Set ASSISTANT_TEST_PASSWORD for the example console");
const browser = await chromium.launch();
try {
  const page = await browser.newPage({ httpCredentials: {
    origin: url.origin, username: process.env.ASSISTANT_TEST_USER ?? "admin", password,
  } });
  for (const [prompt, chart] of [
    ["Show token usage by provider", "provider_tokens"],
    ["You show me chart of last 24 hr", "requests"],
  ]) {
    await page.goto(url.href);
    await page.getByLabel("Message to assistant").fill(prompt);
    await page.getByRole("button", { name: "Send", exact: true }).click();
    await page.locator(`[data-chart-id="${chart}"] canvas`).waitFor({ timeout: 60000 });
    await page.getByRole("button", { name: "Send", exact: true }).waitFor({ timeout: 60000 });
    assert.equal(await page.getByRole("alert").count(), 0);
    const reply = page.getByRole("log").locator("[data-assistant-answer]");
    assert.ok((await reply.last().innerText()).replace(/^Assistant:\s*/, "").trim().length);
    console.log(`Passed ${chart} chart and assistant reply`);
  }
  await page.goto(url.href);
  await page.getByLabel("Message to assistant").fill("list of api keys");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  const table = page.getByRole("region", { name: "Caller API keys", exact: true }).first().getByRole("table");
  await table.waitFor({ timeout: 60000 });
  await page.getByRole("button", { name: "Send", exact: true }).waitFor({ timeout: 60000 });
  const ids = await table.locator("tbody tr td:first-child").allTextContents();
  for (const seeded of ["writer", "analyst", "reviewer"]) {
    assert.ok(ids.includes(seeded), "Caller table missing a seeded caller");
  }
  assert.equal(await page.getByRole("alert").count(), 0);
  const clientTable = page.getByRole("region", { name: "Admin clients and credentials", exact: true }).first().getByRole("table");
  const clientIds = await clientTable.locator("tbody tr td:first-child").allTextContents();
  assert.ok(clientIds.includes("demo-automation"), "Admin client table missing the seeded machine client");
  console.log("Passed caller and admin client metadata tables");
} finally {
  await browser.close();
}
