// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

export function consoleURL(path: string) {
  return new URL(path, document.baseURI).href;
}

const destinations: Record<string, string> = {
  home: "", groups: "reports", "usage-by-caller": "reports/usage",
  cfo: "reports/cfo", "security-events": "security",
};

export function pageURL(tab: string, query = window.location.search) {
  const url = new URL(consoleURL(destinations[tab] ?? "reports"));
  url.search = query;
  url.searchParams.delete("tab");
  if (!Object.hasOwn(destinations, tab)) url.searchParams.set("tab", tab);
  return url;
}

export function currentPage(validTab: (id: string) => boolean) {
  const root = new URL(document.baseURI).pathname;
  const path = window.location.pathname.slice(root.length);
  const legacy = new URLSearchParams(window.location.search).get("tab");
  if ((path === "" || path === "reports" || path === "reports/") && legacy && validTab(legacy)) return { tab: legacy };
  if (/^requests\/[^/]+$/.test(path)) return { tab: "requests", requestId: decodeURIComponent(path.slice(9)) };
  const tab = Object.entries(destinations).find(([, destination]) => destination === path.replace(/\/$/, ""))?.[0];
  return { tab: tab ?? "overview" };
}

export function requestURL(id: string) {
  return consoleURL("requests/" + encodeURIComponent(id));
}
