// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from "vitest";
import { validArgs } from "./layout";

test("only exact sandbox operations accept their scoped arguments", () => {
  expect(validArgs("getRequest", { request_id: "request-1" })).toBe(true);
  expect(validArgs("getMetricSeries", { metric: "tokens", group_by: "provider", step: "1d" })).toBe(true);
  expect(validArgs("getSecurityEvents", { limit: 100, since: "24h" })).toBe(true);
  for (const [name, args] of [
    ["getRequest", { request_id: ".." }], ["getRequest", {}], ["getRequest", { request_id: "req", since: "1h" }],
    ["listRequests", { limit: 101 }], ["listRequests", { limit: "4" }], ["getRequest.detail", {}],
    ["getReportSummary", { path: "/reports" }], ["getReportSummary", { since: "24h", from: "2026-06-01T00:00:00Z" }],
    ["getMetricSeries", { metric: "tokens", group_by: "time" }], ["getMetricSeries", { metric: "cost", step: "1s" }],
    ["getSecurityEvents", { from: "2026-07-01T00:00:00Z", to: "2026-06-01T00:00:00Z" }],
  ] as const) expect(validArgs(name, args)).toBe(false);
});
