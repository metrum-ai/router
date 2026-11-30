// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

const { chromium, expect } = require("@playwright/test");
const origin = process.argv[2];
async function run() {
  const browser = await chromium.launch();
  try {
    async function device(username) {
      const ctx = await browser.newContext({httpCredentials:{username,password:"fixture",origin}});
      const page = await ctx.newPage();
      page.setDefaultTimeout(20_000);
      await page.goto(origin + "/admin/");
      await page.getByLabel("Message to assistant").waitFor();
      return page;
    }
    async function ask(page,text) {
      await page.getByLabel("Message to assistant").fill(text);
      await page.getByRole("button",{name:"Send",exact:true}).click();
    }
    const first = await device("admin");
    const viewer = await device("other");
    const pending = first.getByRole("form",{name:"Requested input"});
    for (const [i,question] of ["set up a graph","list keys and draw a chart","how do I change the quota?"].entries()) {
      await ask(first,question);
      await expect(first.getByText("Read-only request completed.",{exact:true})).toHaveCount(i+1);
      await expect(pending).toHaveCount(0);
    }
    await ask(first,"Please revoke the caller");
    await expect(first.getByRole("region",{name:"Proposed change"})).toBeVisible();
    await ask(first,"Open a form to expire");
    await expect(pending).toBeVisible();
    const fresh = await device("admin");
    await expect(fresh.getByRole("form",{name:"Requested input"})).toBeVisible();
    expect((await fresh.request.post(origin+"/fixture/expire-pending")).status()).toBe(204);
    await fresh.reload();
    await expect(fresh.getByText("Form expired.",{exact:true})).toBeVisible();
    await expect(fresh.getByText("This proposal expired.",{exact:true})).toBeVisible();
    await expect(fresh.getByRole("button",{name:"Confirm change"})).toHaveCount(0);
    await expect(first.getByText("The form expired.",{exact:true})).toBeVisible({timeout:30000});
    first.once("dialog", dialog=>dialog.accept());
    await first.getByRole("button",{name:"New conversation"}).click();
    await expect(first.getByRole("button",{name:"Chart request volume"})).toBeVisible();
    await fresh.reload();
    await expect(fresh.getByRole("button",{name:"Chart request volume"})).toBeVisible();
    await expect(fresh.getByText("Form expired.",{exact:true})).toHaveCount(0);
    await expect(fresh.getByRole("region",{name:"Proposed change"})).toHaveCount(0);
    await fresh.context().close();
    await ask(first,"Open a form to cancel");
    await expect(pending).toBeVisible({timeout:30000});
    await ask(viewer,"Check viewer permissions");
    await expect(viewer.getByText("Viewer has no write form.",{exact:true})).toBeVisible({timeout:30000});
    await expect(viewer.getByRole("form",{name:"Requested input"})).toHaveCount(0);
    const list = await viewer.request.get(origin+"/admin/api/assistant/forms");
    if (list.status()===200) expect((await list.json()).forms).toEqual([]);
    else expect(list.status()).toBe(403);
    await pending.getByRole("button",{name:"Cancel form"}).press("Enter");
    await expect(first.getByText("Operator cancelled the form.",{exact:true})).toBeVisible({timeout:30000});
    await ask(first,"show me the form to edit this caller");
    await expect(pending).toBeVisible({timeout:30000});
    const second = await device("admin");
    await second.reload();
    const amount = second.getByRole("spinbutton",{name:/Daily request limit/});
    await amount.fill("1.5");
    const invalid = second.waitForResponse(r => r.url().endsWith("/forms/submit"));
    await second.getByRole("button",{name:"Review change"}).press("Enter");
    expect((await invalid).status()).toBe(422);
    await expect(amount).toBeFocused();
    await expect(amount).toHaveAttribute("aria-invalid","true");
    await amount.fill("743");
    await second.getByRole("button",{name:"Review change"}).click();
    await expect(first.getByText("Operator submitted the form.",{exact:true})).toBeVisible({timeout:30000});
    await expect(pending).toHaveCount(0);
    await expect(first.getByRole("region",{name:"Proposed change"}).filter({hasText:"updateCallerQuota"})).toContainText("743");
    const quota = second.getByRole("region",{name:"Proposed change"}).filter({hasText:"updateCallerQuota"});
    await expect(quota).toContainText("743");
    await second.reload();
    await expect(second.getByText("Form submitted.",{exact:true})).toBeVisible();
    await expect(quota).toContainText("743");
    await quota.getByRole("button",{name:"Confirm change"}).click();
    await expect(quota.getByRole("status")).toHaveText("Change applied.");
    await second.reload();
    await expect(quota.getByRole("status")).toHaveText("Change applied.");
    await ask(first,"Please rotate the caller");
    const rotation = first.getByRole("region",{name:"Proposed change"}).filter({hasText:"rotateCaller"});
    const rotate = rotation.getByRole("button",{name:"Confirm change"});
    await expect(rotate).toBeDisabled();
    await rotation.getByLabel("Destructive confirmation").fill("POST /admin/v1/callers/alice/rotate");
    await rotate.click();
    // Never serialize a credential or a credential-containing element into a test failure.
    try {
      const token = first.getByRole("complementary",{name:"Issued caller token"});
      await token.waitFor();
      if (!await token.locator("code").evaluate(el => {
        const transcript = document.querySelector('[role="log"]');
        return transcript && el.textContent.startsWith("rtr_") && !transcript.textContent.includes(el.textContent);
      })) throw Error();
      await token.getByRole("button",{name:"Dismiss token"}).click();
      await second.reload();
      if (await second.getByLabel("Issued caller token").count()) throw Error();
    } catch { throw Error("One-time rotation delivery failed"); }
    await ask(first,"Please revoke the caller");
    const revoke = first.getByRole("region",{name:"Proposed change"}).filter({hasText:"revokeCaller"});
    await expect(revoke).toBeVisible({timeout:30000});
    const confirm = revoke.getByRole("button",{name:"Confirm change"});
    const input = revoke.getByRole("textbox",{name:"Destructive confirmation"});
    await expect(confirm).toBeDisabled();
    await input.fill("wrong");
    await expect(confirm).toBeDisabled();
    await input.fill("POST /admin/v1/callers/alice/revoke");
    await confirm.press("Enter");
    await expect(revoke.getByRole("status")).toHaveText("Change applied.");
    await ask(first,"Please issue a caller");
    await pending.getByLabel("Owner user").fill("alice");
    await pending.getByLabel("Key slug").fill("browser-issue");
    await pending.getByLabel("Allowed model groups").selectOption("agent-default");
    await pending.getByRole("button",{name:"Review change"}).click();
    const issue = first.getByRole("region",{name:"Proposed change"}).filter({hasText:"issueCaller"});
    await issue.getByRole("button",{name:"Confirm change"}).click();
    // Only assert booleans here so failure diagnostics cannot serialize the credential.
    const notice = first.getByRole("complementary",{name:"Issued caller token"});
    try {
      await notice.waitFor();
      if (!await notice.locator("code").evaluate(el => el.textContent.startsWith("rtr_"))) throw Error();
      await second.reload();
      if (await second.getByLabel("Issued caller token").count()) throw Error();
      await notice.getByRole("button",{name:"Dismiss token"}).click();
      await first.reload();
      if (await first.getByLabel("Issued caller token").count()) throw Error();
    } catch { throw Error("One-time browser delivery failed"); }
    await ask(first,"Please issue an admin key");
    await pending.getByLabel("Expiration (RFC 3339)").fill(new Date(Date.now() + 3600000).toISOString());
    await pending.getByRole("button",{name:"Review change"}).click();
    const adminIssue = first.getByRole("region",{name:"Proposed change"}).filter({hasText:"issueAdminKey"});
    const confirmKey = adminIssue.getByRole("button",{name:"Confirm change"});
    await expect(confirmKey).toBeDisabled();
    await adminIssue.getByLabel("Destructive confirmation").fill("POST /admin/v1/admin-keys");
    await confirmKey.click();
    try {
      const privateKey = first.getByRole("complementary",{name:"Issued admin key"});
      await privateKey.waitFor();
      if (!await privateKey.evaluate(el => {
        const token = el.querySelector("code.block")?.textContent;
        return token?.startsWith("rtr_admin_") && !document.querySelector('[role="log"]')?.textContent.includes(token);
      })) throw Error();
      await second.reload();
      if (await second.getByLabel("Issued admin key").count()) throw Error();
      await privateKey.getByRole("button",{name:"Dismiss token"}).click();
      await first.reload();
      if (await first.getByLabel("Issued admin key").count()) throw Error();
    } catch { throw Error("Admin key browser delivery failed"); }
    await ask(first,"Please add a provider");
    await expect(pending.getByText(/router service environment on every replica/)).toBeVisible();
    await pending.getByLabel("Provider base URL").fill("https://gamma.example/v1");
    await pending.getByLabel("Provider dialect").selectOption("openai");
    const reference = pending.getByLabel("Credential environment variable");
    await reference.fill("sk-fixture-browser");
    await pending.getByRole("button",{name:"Review change"}).click();
    await expect(reference).toHaveAttribute("aria-invalid","true");
    await reference.fill("BROWSER_PROVIDER_KEY");
    await pending.getByRole("button",{name:"Review change"}).click();
    const provider = first.getByRole("region",{name:"Proposed change"}).filter({hasText:"putProvider"});
    await expect(provider).toContainText("BROWSER_PROVIDER_KEY");
    await provider.getByRole("button",{name:"Confirm change"}).click();
    await expect(provider.getByRole("status")).toHaveText("Change applied.");
    for (const [index, operation] of ["validateProvider", "validateConfigGroupTargets"].entries()) {
      await ask(first, index ? "Please validate targets" : "Please validate provider");
      if (index) {
        await pending.getByLabel("targets").selectOption("alpha/a-one");
      } else {
        await pending.getByLabel("Provider base URL").fill("https://preview.example/v1");
        await pending.getByLabel("Provider dialect").selectOption("openai");
      }
      await pending.getByRole("button",{name:"Review validation"}).click();
      const review = first.getByRole("region",{name:"Proposed change"}).filter({hasText:operation});
      await review.getByRole("button",{name:"Run validation"}).click();
      await expect(review.getByRole("status")).toHaveText("Validation passed.");
      await expect(first.getByText("Validation succeeded.",{exact:true})).toHaveCount(index + 1,{timeout:30000});
    }
    await ask(first,"Save my posture summary");
    await pending.getByLabel("Report generation time").fill("2026-01-02T03:04:05Z");
    await pending.getByLabel("admin-listener",{exact:true}).selectOption("warn");
    await pending.getByRole("button",{name:"Review change"}).click();
    const posture = first.getByRole("region",{name:"Proposed change"}).filter({hasText:"saveAdminSecurityPostureReport"});
    await expect(posture).toContainText("medium");
    await posture.getByRole("button",{name:"Confirm change"}).click();
    await expect(posture.getByRole("status")).toHaveText("Change applied.");
  } finally { await browser.close(); }
}
run().catch(error=>{console.error(error);process.exitCode=1;});
