// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import { SecurityConsole } from "./SecurityConsole";

it("shows the observed TLS group and distinguishes unobserved paths", () => {
  const html = renderToStaticMarkup(<SecurityConsole report={{ tlsGroups: { serving: "X25519MLKEM768" } }} />);
  expect(html).toContain("<dt>serving</dt><dd>X25519MLKEM768</dd>");
  expect(html).toContain("<dt>upstream</dt><dd>No handshake observed</dd>");
});
