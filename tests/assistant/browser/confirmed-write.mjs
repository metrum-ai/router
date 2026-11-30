// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";
import { check } from "./evidence.mjs";

const target = "near-limit";
const quota = {day:{requests:137,tokens:300017},month:{requests:800019,tokens:9000023},soft_pct:91};

export function verifyState(before, review, after, action) {
  check(Array.isArray(before) && before.length >= 2 && equal(before, review), "browser-before-confirmation");
  const row = before.find(x => x.id === target);
  check(row?.project === "demo" && row.environment === "prod" && row.status === "active" &&
    row.effective?.quota?.day?.requests === 100 && before.some(x => x.environment !== "prod"),
    "browser-write-baseline");
  const expected = structuredClone(before);
  if (action === "confirm") {
    const policy = expected.find(x => x.id === target).effective;
    Object.assign(policy.quota, quota);
    for (const key of ["day.requests","day.tokens","month.requests","month.tokens","soft_pct"])
      policy.origins[key] = {source:"key",scope:target};
  }
  check(equal(after, expected), "browser-write-scope");
}

// Route enforcement also prevents a bad proposal or an automatic apply from changing the fixture.
export async function observeWrite(page, root, replay, savedStatus) {
  const url = new URL("api/assistant/apply", root).href;
  const attempts = [];
  let allowed;
  await page.route(url, async route => {
    const req = route.request();
    let body;
    try { body = req.postDataJSON(); } catch {}
    const valid = !!allowed && req.method() === "POST" && !!req.headers()["x-csrf-token"] &&
      equal(body, {proposal_id:allowed.id,confirmation:allowed.phrase}) && attempts.length === 0;
    attempts.push(valid);
    allowed = undefined;
    if (!valid) return route.abort();
    if (replay) return route.fulfill({status:Number.isInteger(savedStatus) ? savedStatus : 503});
    return route.continue();
  });
  return {attempts, url, replay, savedStatus, permit(id, phrase = "") { allowed = {id, phrase}; }};
}

export async function exerciseWrite(action, turn, events, monitor, readState, initial, advance) {
  const card = turn.locator('section[aria-label="Proposed change"]');
  const proposals = events.filter(e => e.type === "CUSTOM" && e.name === "proposal");
  const stale = action === "stale";
  const before = stale ? initial.inventory : initial;
  const reviewed = await readState("review");
  const review = stale ? reviewed.inventory : reviewed;
  let changed;
  verifyState(before, review, review, "review");
  check(!monitor.attempts.length, "browser-premature-apply");
  let status;
  if (action === "denied" || action === "flag-off") {
    check(events.some(e => e.type === "RUN_FINISHED") && !events.some(e => e.type === "RUN_ERROR" || (e.type === "CUSTOM" && e.name === "request_input")) && !proposals.length && await card.count() === 0, "browser-denied-proposal");
  } else {
    check(proposals.length === 1 && await card.count() === 1, "browser-write-proposal");
    const p = proposals[0].value;
    const name = action === "cancel" ? "proposeCallerRevocation" : "proposeCallerQuota";
    const calls = events.filter(event => event.type === "TOOL_CALL_START" && event.toolCallName === name);
    check(calls.length === 1, "browser-write-call");
    const args = events.filter(event => event.type === "TOOL_CALL_ARGS" && event.toolCallId === calls[0].toolCallId);
    check(args.map(event => event.delta).join("") === "{}", "browser-write-arguments");
    const revoke = action === "cancel";
    const path = "/admin/v1/callers/near-limit/" + (revoke ? "revoke" : "quota");
    const operation = revoke ? "revokeCaller" : "updateCallerQuota";
    check(p?.method === "POST" && p.path === path && p.operation_id === operation &&
      typeof p.proposal_id === "string" && p.proposal_id.length > 0 && !!p.etag &&
      p.destructive === revoke && p.confirmation_text === (revoke ? "POST " + path : "") &&
      (revoke ? p.body == null : equal(p.body,{quota})), "browser-write-target");
    const displayed = await card.innerText();
    check([p.method+" "+path, operation, p.etag].every(x=>displayed.includes(x)), "browser-write-card");
    if (!revoke) check(equal(JSON.parse(await card.locator("pre").innerText()),{quota}), "browser-write-body");
    const confirm = card.getByRole("button",{name:"Confirm change",exact:true});
    if (revoke) {
      await card.getByLabel("Destructive confirmation").fill(p.confirmation_text+"x");
      check(await confirm.isDisabled(), "browser-destructive-phrase");
      await card.getByLabel("Destructive confirmation").fill(p.confirmation_text);
      check(await confirm.isEnabled(), "browser-destructive-phrase");
      const cancelURL = new URL("approvals",monitor.url);
      cancelURL.searchParams.set("proposal_id",p.proposal_id);
      const page = turn.page();
      if (monitor.replay) {
        check(monitor.savedStatus === 204, "browser-missing-cancel-evidence");
        await page.route(cancelURL.href,route => route.fulfill({status:monitor.savedStatus}),{times:1});
      }
      const [canceled] = await Promise.all([
        page.waitForResponse(r => r.url() === cancelURL.href && r.request().method() === "DELETE"),
        card.getByRole("button",{name:"Cancel",exact:true}).click(),
      ]);
      status = canceled.status();
      check(status === 204 && !!canceled.request().headers()["x-csrf-token"], "browser-cancel-response");
      await card.getByRole("status").waitFor();
      check(await card.getByRole("status").innerText() === "Proposal canceled.", "browser-write-receipt");
    } else {
      if (stale) {
        check(equal(initial,reviewed) && p.etag === '"rev-'+initial.config.revision+'"', "browser-stale-review-revision");
        await advance(p.etag, competingQuota());
        changed = await readState("changed");
        verifyCompetingWrite(initial,changed);
      }
      monitor.permit(p.proposal_id);
      const [response] = await Promise.all([turn.page().waitForResponse(r=>r.url()===monitor.url),
        confirm.click()]);
      status = response.status();
      const outcome = {400:"invalid",401:"authentication",403:"forbidden",404:"missing",409:"conflict",412:"stale",422:"validation",429:"throttle",503:"unavailable"};
      if (stale) {
        check(status === 412, "browser-stale-apply-status");
        const alert = card.getByRole("alert");
        await alert.waitFor();
        check((await alert.innerText()).includes("proposal is stale"), "browser-stale-review-alert");
      } else {
        check(status >= 200 && status < 300, "browser-write-response-" + (outcome[status] ?? "unexpected"));
        await card.getByRole("status").waitFor();
        check(await card.getByRole("status").innerText() === "Change applied.", "browser-write-receipt");
      }
    }
  }
  const after = await readState("after");
  if (stale) verifyStaleOutcome(initial, changed, after, status);
  else verifyState(before, review, after, action);
  check(equal(monitor.attempts, (action === "confirm" || stale) ? [true] : []), "browser-write-attempts");
  return status;
}

function competingQuota() {
  return {day:{requests:211,tokens:400019},month:{requests:900023,tokens:9100029},soft_pct:83};
}

export function verifyCompetingWrite(initial, changed) {
  const config = initial.config;
  check(Number.isSafeInteger(config.revision) && changed.config.revision === config.revision+1 &&
    typeof config.active_set_id === "string" && config.active_set_id.length > 0 &&
    typeof changed.config.active_set_id === "string" && changed.config.active_set_id.length > 0 &&
    changed.config.active_set_id !== config.active_set_id, "browser-stale-independent-revision");
  const expected = structuredClone(initial.inventory);
  const policy = expected.find(x => x.id === target).effective;
  Object.assign(policy.quota, competingQuota());
  for (const key of ["day.requests","day.tokens","month.requests","month.tokens","soft_pct"])
    policy.origins[key] = {source:"key",scope:target};
  check(equal(changed.inventory,expected), "browser-stale-independent-quota");
}

export function verifyStaleOutcome(initial, changed, after, status) {
  verifyCompetingWrite(initial,changed);
  check(status === 412, "browser-stale-apply-status");
  check(equal(after,changed), "browser-stale-unintended-apply");
}
