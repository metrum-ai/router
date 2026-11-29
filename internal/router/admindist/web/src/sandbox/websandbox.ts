// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import renderScript from "./frame-render.js?raw";
import { consoleURL } from "@/lib/consoleRoutes";
import { parseLayout, validArgs } from "./layout";

type Api = Record<string, (args: unknown, signal: AbortSignal) => Promise<unknown>>;

function create(api: Api, options: { frameContainer: HTMLElement; frameContent: string }) {
  const layout = parseLayout(options.frameContent.replace(/^<head><\/head>/, ""));
  const used = new Set<string>();
  const remaining = [...layout.bindings];
  const iframe = document.createElement("iframe");
  iframe.title = "Router report visual";
  iframe.sandbox.add("allow-scripts");
  iframe.referrerPolicy = "no-referrer";
  iframe.src = consoleURL("api/assistant/sandbox/frame");
  const controller = new AbortController();
  let phase: "boot" | "script" | "ready" = "boot";
  let resolveReady!: () => void;
  const promise = new Promise<void>(resolve => { resolveReady = resolve; });
  const post = (data: unknown) => iframe.contentWindow?.postMessage(data, "*");
  function close() {
    window.removeEventListener("message", receive);
    controller.abort();
    clearTimeout(deadline);
  }
  async function receive(event: MessageEvent) {
    if (event.source !== iframe.contentWindow || event.origin !== "null" || controller.signal.aborted) return;
    const m = event.data;
    if (!m || typeof m !== "object") return;
    if (phase === "boot" && m.type === "service-message" && m.methodName === "iframeInitialized" && Array.isArray(m.arguments) && m.arguments.length === 0) {
      phase = "script";
      post({ type: "service-message", callId: "render", methodName: "runCode", arguments: [renderScript] });
      return;
    }
    if (phase === "script" && m.type === "console-render-ready") {
      phase = "ready";
      post({ type: "console-layout", nodes: layout.nodes });
      resolveReady();
      return;
    }
    if (phase !== "ready" || m.type !== "message" || typeof m.callId !== "string" || !/^\d{1,12}$/.test(m.callId)) return;
    const reply = (success: boolean, result?: unknown) => {
      if (!controller.signal.aborted) post({type: "response", callId: m.callId, success, result});
    };
    if (!Array.isArray(m.arguments) || m.arguments.length !== 1 || typeof m.methodName !== "string" || !Object.hasOwn(api, m.methodName) || !validArgs(m.methodName, m.arguments[0])) {
      reply(false);
      return;
    }
    const args = m.arguments[0];
    const index = remaining.findIndex(b => b.name === m.methodName && Object.keys(b.args).length === Object.keys(args).length &&
      Object.entries(b.args).every(([k,v]) => args[k] === v));
    if (index < 0 || used.has(m.callId)) { reply(false); return; }
    used.add(m.callId);
    remaining.splice(index, 1);
    try { reply(true, await api[m.methodName](args, controller.signal)); }
    catch { reply(false); }
  }
  const deadline = window.setTimeout(() => {
    close();
    if (phase !== "ready") iframe.replaceWith(document.createTextNode("Visual unavailable."));
  }, 30000);
  window.addEventListener("message", receive);
  options.frameContainer.append(iframe);
  // The native renderer requests optional CSS and measurement scripts via run.
  // Only the fixed bridge above can execute code.
  return { iframe, promise, run: () => Promise.resolve(), destroy() { close(); iframe.remove(); } };
}
export default { create };
