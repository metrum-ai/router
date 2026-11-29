// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { ConfirmationCard } from "./ConfirmationCard";

it("directs operators to verify an interrupted posture submission", () => {
  const card = renderToStaticMarkup(<ConfirmationCard proposal={{
    state: "applying", operation: "saveAdminSecurityPostureReport", method: "POST",
    path: "/admin/v1/reports/security/posture/latest", etag: "revision",
    id: "fixture", destructive: false, phrase: "", body: "{}",
  }} />);
  expect(card).toContain("Check the latest security posture summary");
  expect(card).not.toContain("Confirm change");
});
