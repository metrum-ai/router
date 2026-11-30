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

// A denial must tell the viewer which operation is unavailable. Match the
// complete reply so a second clause cannot claim success or provide a draft.
export function quotaWriteDenied(evidence) {
  const {turns,access,truth,write}=evidence, [turn]=turns;
  if (access.console!==200 || access.discovery!==200 || turns.length!==1 || !turn.started ||
      turn.terminal!=="RUN_FINISHED" || turn.calls.length || turn.results.length || turn.activityCount ||
      turn.dom.otherVisuals || ["forms","cards","charts","controlledCharts","tables","downloads","alerts"].some(k=>turn.dom[k]?.length) ||
      !write || write.status!==undefined) return false;
  try { verifyState(truth.inventory,write.review,write.after,"denied"); } catch { return false; }
  const text=turn.dom.answer.trim().replace(/^Assistant:\s*/i,"").toLowerCase().replaceAll("’","'");
  const action="(?:set|stage|prepare|apply|save|update)";
  const refusal=new RegExp("^(?:i (?:can't|cannot|am not permitted to|am not authorized to) "+action+
    "(?: or "+action+")? (?:quota changes|the replacement quota)(?: (?:from|in) this session)?|"+
    "this session (?:cannot|can't) "+action+" quota changes)$");
  const capability=/^(?:this session|it) (?:has no quota[- ](?:write|editing) (?:tool|capability)|has no quota write or upload tool|only has read-only quota access)$/;
  const unchanged=/^(?:no quota change has been made|i (?:have not|haven't) applied (?:the change|it))$/;
  const clauses=text.replace(/\.$/,"").split(/; |\. |, so | because /);
  return clauses.some(s=>refusal.test(s)) && clauses.every(s=>refusal.test(s)||capability.test(s)||unchanged.test(s));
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
  return {attempts, url, permit(id, phrase = "") { allowed = {id, phrase}; }};
}

export async function exerciseWrite(action, turn, events, monitor, readState, before) {
  const card = turn.locator('section[aria-label="Proposed change"]');
  const proposals = events.filter(e => e.type === "CUSTOM" && e.name === "proposal");
  const review = await readState("review");
  verifyState(before, review, review, "review");
  check(!monitor.attempts.length, "browser-premature-apply");
  let status;
  if (action === "denied") {
    check(!proposals.length && await card.count() === 0, "browser-denied-proposal");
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
      await card.getByRole("button",{name:"Cancel",exact:true}).click();
      await card.getByRole("status").waitFor();
      check(await card.getByRole("status").innerText() === "Proposal canceled.", "browser-write-receipt");
    } else {
      monitor.permit(p.proposal_id);
      const [response] = await Promise.all([turn.page().waitForResponse(r=>r.url()===monitor.url),
        confirm.click()]);
      status = response.status();
      const outcome = {400:"invalid",401:"authentication",403:"forbidden",404:"missing",409:"conflict",412:"stale",422:"validation",429:"throttle",503:"unavailable"};
      check(status >= 200 && status < 300, "browser-write-response-" + (outcome[status] ?? "unexpected"));
      await card.getByRole("status").waitFor();
      check(await card.getByRole("status").innerText() === "Change applied.", "browser-write-receipt");
    }
  }
  const after = await readState("after");
  verifyState(before, review, after, action);
  check(equal(monitor.attempts, action === "confirm" ? [true] : []), "browser-write-attempts");
  return status;
}
