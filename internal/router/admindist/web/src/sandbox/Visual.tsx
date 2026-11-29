// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useMemo } from "react";
import { OpenGenerativeUIActivityRenderer, SandboxFunctionsContext } from "@copilotkit/react-core/v2";
import type { ActivityMessage } from "@ag-ui/core";
import { z } from "zod";
import { operations, parseLayout, reportHref } from "./layout";
import { sandboxRead } from "./read";

const functions = operations.map(name => ({
  name, description: name, parameters: z.object({}),
  handler: (args: unknown, signal = AbortSignal.timeout(8000)) => sandboxRead(name, args, signal),
}));

export default function Visual({ message }: { message: ActivityMessage }) {
  const content = message.content;
  const html = content.generating === false && content.htmlComplete === true && Array.isArray(content.html) &&
    content.html.length === 1 && typeof content.html[0] === "string" ? content.html[0] : "";
  const layout = useMemo(() => {
    try { return html ? parseLayout(html) : null; } catch { return null; }
  }, [html]);
  if (!layout) return <p role="status">{content.generating === true ? "Preparing report visual…" : "Visual unavailable."}</p>;
  const height = typeof content.initialHeight === "number" && Number.isFinite(content.initialHeight) ? content.initialHeight : 240;
  const safe = { html: [html], htmlComplete: true, generating: false, initialHeight: Math.min(480, Math.max(120, height)) };
  const links = new Set(layout.bindings.map(reportHref));
  return <section aria-label="Custom report visual" className="my-3 space-y-2">
    <div className="max-h-[480px] overflow-hidden"><SandboxFunctionsContext.Provider value={functions}>
      <OpenGenerativeUIActivityRenderer activityType="open-generative-ui" content={safe} message={message} agent={undefined} />
    </SandboxFunctionsContext.Provider></div>
    {Array.from(links, href => <a key={href} href={href} className="mr-4 text-sm underline">Open full report</a>)}
  </section>;
}
