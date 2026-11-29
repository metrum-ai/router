// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { createRequire } from "node:module";
import { readFile } from "node:fs/promises";

const require = createRequire(new URL("../../../internal/router/admindist/web/package.json", import.meta.url));
const spec = JSON.parse(await readFile(process.argv[2], "utf8"));
const root = new URL(process.env.ASSISTANT_CONSOLE_URL);
const browser = await require("playwright").chromium.launch();
try {
  const page = await browser.newPage({httpCredentials: {origin:root.origin,username:"admin",password:process.env.ASSISTANT_TEST_PASSWORD}});
  await page.goto(root.href);
  const editor = page.getByLabel("Message to assistant");
  await editor.fill(spec.restart_primer);
  await page.getByRole("button",{name:"Send",exact:true}).click();
  await page.getByRole("button",{name:"Send",exact:true}).waitFor({timeout:90000});
  const answer = await page.getByRole("article",{name:"Conversation turn"}).last().innerText();
  if (!answer.includes(spec.restart_primer) || await page.getByRole("alert").count()) throw Error("session primer failed");
} finally { await browser.close(); }
