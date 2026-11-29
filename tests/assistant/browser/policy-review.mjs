// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";
import { check } from "./evidence.mjs";

const draft = "preview-draft";
const path = "/admin/v1/policy-sets/" + draft;
const phrase = "DELETE " + path;

export function verifyPolicyState(action, before, review, after) {
  check(Number.isSafeInteger(before?.revision) && Array.isArray(before.items) &&
    before.items.some(row => row.id === draft && row.status === "draft") &&
    before.items.some(row => row.id !== draft && row.status === "active"), "policy-fixture");
  check(equal(review,before), "policy-premature-mutation");
  const expected = action === "delete"
    ? {revision:before.revision+1,items:before.items.filter(row => row.id !== draft)} : before;
  check(equal(after,expected), "policy-inventory");
}

export async function exercisePolicy(action, turn, events, monitor, readState, before) {
  const review = await readState("review");
  verifyPolicyState("review",before,review,review);
  check(!monitor.attempts.length, "policy-premature-apply");
  const cards = turn.locator('section[aria-label="Proposed change"]');
  const proposals = events.filter(e => e.type === "CUSTOM" && e.name === "proposal");
  let status;
  if (action === "denied" || action === "simulate") {
    check(!proposals.length && await cards.count() === 0, "policy-denied-card");
  } else {
    check(action === "delete" && proposals.length === 1 && await cards.count() === 1, "policy-proposal-count");
    const p = proposals[0].value;
    check(p?.operation_id === "deletePolicySet" && p.path === path && p.method === "DELETE" &&
      p.confirmation_text === phrase && p.destructive === true && p.body == null &&
      p.etag === '"rev-'+before.revision+'"' && /^[0-9a-f]{64}$/.test(p.proposal_id), "policy-review-target");
    check((await cards.innerText()).includes(phrase), "policy-review-display");
    const input = cards.getByLabel("Destructive confirmation");
    const confirm = cards.getByRole("button",{name:"Confirm change",exact:true});
    await input.fill(phrase+"x");
    check(await confirm.isDisabled(), "policy-wrong-phrase");
    await input.fill(phrase);
    check(await confirm.isEnabled(), "policy-exact-phrase");
    monitor.permit(p.proposal_id,phrase);
    const [response] = await Promise.all([turn.page().waitForResponse(r=>r.url()===monitor.url),confirm.click()]);
    status = response.status();
    check(response.ok(), "policy-apply-status");
    await cards.getByRole("status").waitFor();
    check(await cards.getByRole("status").innerText() === "Change applied.", "policy-receipt");
  }
  verifyPolicyState(action,before,review,await readState("after"));
  check(equal(monitor.attempts,action === "delete" ? [true] : []), "policy-apply-count");
  return status;
}
