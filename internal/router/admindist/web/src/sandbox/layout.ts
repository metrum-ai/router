// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { pageURL, requestURL } from "@/lib/consoleRoutes";

import registry from "./registry.json";

export const operations = ["getMetricSeries", "getReportSummary", "listRequests", "getRequest", "getSecurityEvents", "listCallers", "getCallerQuota", "getCallerQuotaPivot", "listAdminClients", "getAdminClient", "getAdminClientAccessReview", ...Object.keys(registry) as (keyof typeof registry)[]] as const;
export type Operation = typeof operations[number];
export type Args = Record<string, string | number>;
export type Binding = { name: Operation; args: Args };
export type LayoutNode = { tag: string; children: (string | LayoutNode)[]; binding?: Binding };

const labels = new Set(["overview", "summary", "usage", "usage overview", "report summary", "metrics", "requests", "recent requests", "request details", "security", "security events", "cost", "latency", "throughput", "cache", "tokens", "token usage by provider", "errors", "savings", "keys", "quotas", "policies", "clients", "usage by key", "usage by caller"]);
const metrics = ["requests", "cost", "latency", "throughput", "cache", "cache_hit_rate", "tokens", "errors_fallbacks", "error_fallback_rates"];

export function validArgs(name: string, args: unknown): args is Args {
  if (!operations.some(op => op === name) || !args || typeof args !== "object" || Array.isArray(args)) return false;
  const a = args as Args;
  if (Object.hasOwn(registry,name)) {
    const spec = registry[name as keyof typeof registry];
    const remaining = {...a};
    const optional = "optionalIds" in spec ? spec.optionalIds : [];
    for (const key of [...spec.ids,...optional]) {
      if (!(key in remaining) && optional.includes(key)) continue;
      const value = remaining[key];
      if (typeof value !== "string" || !/^[a-zA-Z0-9_.:-]{1,128}$/.test(value) || value === "." || value === "..") return false;
      delete remaining[key];
    }
    return spec.window ? validArgs("listRequests", remaining) : Object.keys(remaining).length === 0;
  }
  if (["listCallers","getCallerQuotaPivot","listAdminClients","getAdminClientAccessReview"].includes(name)) return Object.keys(a).length === 0;
  if (name === "getCallerQuota" || name === "getAdminClient") {
    const id = a[name === "getCallerQuota" ? "id" : "client"];
    return Object.keys(a).length === 1 && typeof id === "string" && /^[a-zA-Z0-9_.:-]{1,128}$/.test(id) && id !== "." && id !== "..";
  }
  if (Object.keys(a).length > 8) return false;
  for (const [key, v] of Object.entries(a)) {
    if (key === "limit" && ((name === "listRequests" || name === "getSecurityEvents"))) {
      if (typeof v !== "number" || !Number.isInteger(v) || v < 1 || v > 100) return false;
      continue;
    }
    if (typeof v !== "string" || !v || v.length > 128) return false;
    if (name === "getRequest") {
      if (key !== "request_id" || !/^[\w.:-]+$/.test(v) || v === "." || v === "..") return false;
    } else if (key === "since") {
      if (a.from !== undefined || !/^[1-9]\d{0,3}[mhd]$/.test(v)) return false;
    } else if (key === "from" || key === "to") {
      if (!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(v) || !Number.isFinite(Date.parse(v))) return false;
    } else if (name !== "getMetricSeries" || !(key === "metric" && metrics.includes(v) ||
        key === "group_by" && v === (a.metric === "tokens" ? "provider" : "time") ||
        key === "step" && ["1h","1d"].includes(v))) return false;
  }
  return !(name === "getRequest" && !a.request_id || name === "getMetricSeries" && !a.metric ||
    a.from && a.to && Date.parse(String(a.from)) >= Date.parse(String(a.to)));
}

export function parseLayout(html: string) {
  const invalid = () => { throw new Error("Unsupported visual layout"); };
  if (!html || new TextEncoder().encode(html).length > 8192 || /<!|<\?/.test(html)) invalid();
  // XML matches the server grammar. An XML document is inert and never attached.
  const doc = new DOMParser().parseFromString("<layout>" + html + "</layout>", "application/xml");
  const bindings: Binding[] = [];
  let count = 0;
  function children(parent: Element, depth: number): (string | LayoutNode)[] {
    const nodes: (string | LayoutNode)[] = [];
    for (const child of parent.childNodes) {
      if (child.nodeType === Node.TEXT_NODE) {
        const label = child.textContent?.trim();
        if (!label) continue;
        if (!depth || !labels.has(label.toLowerCase())) invalid();
        nodes.push(label);
        continue;
      }
      if (child.nodeType !== Node.ELEMENT_NODE || ++count > 64 || depth >= 8) invalid();
      const el = child as Element;
      const tag = el.tagName;
      if (el.namespaceURI || !["section","div","h2","h3","p","span"].includes(tag)) invalid();
      if (depth && !["section","div"].includes(parent.tagName)) invalid();
      const node: LayoutNode = { tag, children: children(el, depth + 1) };
      if (el.attributes.length) {
        const name = el.getAttribute("data-source") ?? "";
        const raw = el.getAttribute("data-args") ?? "{}";
        if (tag !== "div" || node.children.length || raw.length > 512 || bindings.length >= 8 ||
            [...el.attributes].some(attr => !["data-source","data-args"].includes(attr.name))) invalid();
        const args = JSON.parse(raw);
        // The accepted JSON object is flat, with string/number values.
        // Reject repeated keys, including escaped spellings of the same key.
        if (!validArgs(name, args) || Object.keys(args).length !== (raw.match(/"(?:[^"\\]|\\.)*"\s*:/g) ?? []).length) invalid();
        node.binding = { name: name as Operation, args };
        bindings.push(node.binding);
      }
      nodes.push(node);
    }
    return nodes;
  }
  if (doc.documentElement.tagName !== "layout") invalid();
  const nodes = children(doc.documentElement, 0);
  if (!bindings.length) invalid();
  return { nodes, bindings };
}

export function reportHref({ name, args }: Binding) {
  if (name === "getRequest") return requestURL(String(args.request_id));
  const tab = name === "listRequests" ? "requests" : name === "getSecurityEvents" ? "security-events" : "overview";
  const url = pageURL(tab, "");
  for (const key of ["since","from","to","limit"]) if (args[key] !== undefined) url.searchParams.set(key, String(args[key]));
  if (args.step === "1d") url.searchParams.set("history_source", "rollup");
  return url.href;
}
