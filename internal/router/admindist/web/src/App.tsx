// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { consoleURL, currentPage, pageURL } from "@/lib/consoleRoutes";
import { lazy, Suspense, useEffect, useMemo, useRef, useState } from "react";
import { GlobalFilters } from "@/components/GlobalFilters";
import { MobileNavDrawer } from "@/components/MobileNavDrawer";
import { RequestDetail } from "@/components/RequestDetail";
import { ReportPanel } from "@/components/ReportPanel";
import { Sidebar } from "@/components/Sidebar";
import { tabFilterFields } from "@/lib/filters";
import { fetchReport, fetchVersion, filterFields, tabSpecs, type ReportFilters, type ReportPageAction, type ReportResponse, type TabSpec, type VersionResponse } from "@/lib/reports";

const Assistant = lazy(() => import("@/components/Assistant"));

function filtersFromUrl(): ReportFilters {
  const params = new URLSearchParams(window.location.search);
  const filters: ReportFilters = {};
  for (const [name, , defaultValue] of filterFields) {
    filters[name] = params.get(name) || defaultValue;
  }
  if (params.has("from")) {
    filters.from = params.get("from") || "";
    if (!params.has("since")) filters.since = "";
  }
  if (params.has("to")) filters.to = params.get("to") || "";
  return filters;
}

function readPage() {
  return currentPage(id => tabSpecs.some(tab => tab.id === id));
}

function resetPagination(filters: ReportFilters): ReportFilters {
  return { ...filters, cursor: "", offset: "" };
}

export function reportForTab(activeTab: string, state?: { tab: string; report: ReportResponse }): ReportResponse | undefined {
  return state?.tab === activeTab ? state.report : undefined;
}

type PageHistory = {
  previousCursors: string[];
  pageIndex: number | null;
};

type SecurityPostureSummary = {
  schema: string;
  generated_at: string;
  outcome: "pass" | "warn" | "fail";
  explicitly_unlimited_callers?: { id: string; project: string; environment: string; source: string; scope: string }[];
  findings: { check: string; status: "pass" | "warn" | "fail"; severity: string }[];
};

export default function App() {
  const [page, setPage] = useState(readPage);
  const home = page.tab === "home";
  const activeTab = home ? "overview" : page.tab;
  const { requestId } = page;
  const [identity, setIdentity] = useState<string | null>();
  const [discovery, setDiscovery] = useState<"loading" | "starting" | "failed">("loading");
  useEffect(() => {
    setDiscovery("loading");
    if (!home) { setIdentity(undefined); return; }
    const controller = new AbortController();
    const options = { credentials: "same-origin", redirect: "error", cache: "no-store", signal: controller.signal } as const;
    let timer: number | undefined;
    let delay = 1000;
    async function discover() {
      try {
        const info = await fetch(consoleURL("api/assistant/info"), options);
        if (controller.signal.aborted) return;
        if (info.status === 403 || info.status === 404 || info.status === 401) {
          setIdentity(null);
          return;
        }
        if (info.status === 202 && (await info.json()).runtime?.state === "starting") {
          if (controller.signal.aborted) return;
          setDiscovery("starting");
          timer = window.setTimeout(discover, delay);
          delay = Math.min(delay * 2, 4000);
          return;
        }
        if (!info.ok) throw new Error();
        if (!(await info.json()).agents?.default) {
          if (!controller.signal.aborted) setIdentity(null);
          return;
        }
        const response = await fetch(new URL("/admin/auth/me", document.baseURI), options);
        if (!response.ok) throw new Error();
        const me = await response.json();
        if (controller.signal.aborted) return;
        setIdentity(me.ok === true && ["basic", "oidc_session"].includes(me.source) &&
          typeof me.subject === "string" && me.subject.trim() ? me.subject : null);
      } catch {
        if (!controller.signal.aborted) setDiscovery("failed");
      }
    }
    void discover();
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [home]);
  const [filters, setFilters] = useState<ReportFilters>(filtersFromUrl);
  const [draftFilters, setDraftFilters] = useState<ReportFilters>(filtersFromUrl);
  const [report, setReport] = useState<{ tab: string; report: ReportResponse }>();
  const [version, setVersion] = useState<VersionResponse>();
  const [securityPosture, setSecurityPosture] = useState<SecurityPostureSummary>();
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const loadSequence = useRef(0);
  const [pageHistory, setPageHistory] = useState<PageHistory>(() => ({
    previousCursors: [],
    pageIndex: filtersFromUrl().cursor ? null : 0,
  }));

  const tab = useMemo(() => tabSpecs.find((spec) => spec.id === activeTab) || tabSpecs[1], [activeTab]);

  async function load(nextTab: TabSpec = tab, nextFilters: ReportFilters = filters) {
    const sequence = ++loadSequence.current;
    setLoading(true);
    setError("");
    try {
      const endpoint = nextTab.endpoint === "overview" ? "summary" : nextTab.endpoint;
      const nextReport = await fetchReport(endpoint, nextFilters);
      if (sequence !== loadSequence.current) return;
      setReport({ tab: nextTab.id, report: nextReport });
    } catch (err) {
      if (sequence !== loadSequence.current) return;
      setError(err instanceof Error ? err.message : "Report request failed");
      setReport(undefined);
    } finally {
      if (sequence === loadSequence.current) setLoading(false);
    }
  }

  useEffect(() => {
    void fetchVersion()
      .then(setVersion)
      .catch(() => setVersion(undefined));
  }, []);

  useEffect(() => {
    if (activeTab !== "security-events") return;
    void fetch(consoleURL("api/security/posture/latest"), { credentials: "same-origin" })
      .then(async (response) => response.ok ? response.json() as Promise<SecurityPostureSummary> : undefined)
      .then(setSecurityPosture)
      .catch(() => setSecurityPosture(undefined));
  }, [activeTab]);

  useEffect(() => {
    if (requestId || (home && identity !== null)) return;
    const url = pageURL(page.tab);
    for (const [key, value] of Object.entries(filters)) {
      if (value.trim()) url.searchParams.set(key, value.trim());
      else url.searchParams.delete(key);
    }
    history.replaceState(null, "", url);
    void load(tab, filters);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [page.tab, requestId, filters, home, identity]);

  useEffect(() => {
    const restore = () => {
      ++loadSequence.current;
      const next = filtersFromUrl();
      setPage(readPage());
      setFilters(next);
      setDraftFilters(next);
      setReport(undefined);
      setError("");
      setPageHistory({ previousCursors: [], pageIndex: next.cursor ? null : 0 });
    };
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, []);

  function applyFilters(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const next = resetPagination(draftFilters);
    setFilters(next);
    setDraftFilters(next);
    setPageHistory({ previousCursors: [], pageIndex: 0 });
  }

  function updateFilters(updater: React.SetStateAction<ReportFilters>) {
    const apply = (current: ReportFilters) => resetPagination(typeof updater === "function" ? updater(current) : updater);
    setFilters((current) => apply(current));
    setDraftFilters((current) => apply(current));
    setPageHistory({ previousCursors: [], pageIndex: 0 });
  }

  function clearTabFilters() {
    const clear = (current: ReportFilters) => {
      const next = { ...current };
      for (const [name, , defaultValue] of tabFilterFields) next[name] = defaultValue;
      return resetPagination(next);
    };
    setDraftFilters(clear);
    setFilters(clear);
    setPageHistory({ previousCursors: [], pageIndex: 0 });
  }

  function changeTab(tabId: string) {
    ++loadSequence.current;
    setReport(undefined);
    setError("");
    if (activeTab !== tabId || requestId) history.pushState(null, "", pageURL(tabId));
    setPage({ tab: tabId });
    setFilters((current) => resetPagination(current));
    setDraftFilters((current) => resetPagination(current));
    setPageHistory({ previousCursors: [], pageIndex: 0 });
  }

  function changePage(action: ReportPageAction, cursor?: string) {
    if (action === "first") {
      setFilters((current) => resetPagination(current));
      setPageHistory({ previousCursors: [], pageIndex: 0 });
      return;
    }
    if (action === "next" && cursor) {
      const currentCursor = filters.cursor || "";
      setFilters((current) => ({ ...current, cursor, offset: "" }));
      setPageHistory((history) => ({
        previousCursors: [...history.previousCursors, currentCursor],
        pageIndex: history.pageIndex === null ? null : history.pageIndex + 1,
      }));
      return;
    }
    if (action === "previous") {
      const previousCursor = cursor || pageHistory.previousCursors[pageHistory.previousCursors.length - 1] || "";
      setFilters((current) => ({ ...current, cursor: previousCursor, offset: "" }));
      setPageHistory((history) => {
        const previousCursors = history.previousCursors.slice(0, -1);
        return {
          previousCursors,
          pageIndex: history.pageIndex === null ? (previousCursors.length === 0 ? 0 : null) : Math.max(0, history.pageIndex - 1),
        };
      });
    }
  }

  const versionLabel = version?.version ? `v${version.version}` : "";
  const commitLabel = version?.commit && version.commit !== "unknown" ? version.commit.slice(0, 12) : "";
  const buildLabel = version?.build_date && version.build_date !== "unknown" ? version.build_date : "";

  const footer = commitLabel && <footer className="font-mono text-xs text-white/66"><span className="mr-2 rounded border border-white/25 px-1">beta</span>Commit {commitLabel}</footer>;
  if (home && identity !== null) {
    return <div className="flex h-dvh flex-col overflow-hidden bg-black text-white">
      <header className="flex min-h-14 shrink-0 items-center gap-4 border-b border-white/15 px-4 sm:px-8">
        <img className="w-24 sm:w-32" src={consoleURL("static/metrum_logo_white_new.png")} alt="Metrum AI" />
        <span className="font-display text-lg">Router</span>
        <a href={pageURL("groups", "").href} className="ml-auto text-sm underline underline-offset-4">Reports</a>
        {identity && <span aria-label="Signed-in user" className="max-w-[36vw] truncate text-sm text-white/70">{identity}</span>}
      </header>
      {identity ? <Suspense fallback={<p role="status" className="p-4">Loading conversation…</p>}><Assistant /></Suspense> :
        discovery === "failed" ? <p role="alert" className="flex-1 p-4">The assistant service is unavailable.</p> :
        <p role="status" className="flex-1 p-4">{discovery === "starting" ? "Assistant is starting" : "Loading console…"}</p>}
      {footer && <div className="shrink-0 px-4 pb-2 sm:px-8">{footer}</div>}
    </div>;
  }

  return (
    <div className="mx-auto w-full max-w-[1700px] space-y-5 px-4 py-5 lg:px-6">
      <header className="rounded-lg border border-white/10 bg-black p-4 shadow-2xl">
        <div className="grid gap-4">
          <div className="flex min-w-0 items-center gap-4" data-admin-header-brand>
            <a href={consoleURL("")} aria-label="Console home"><img className="w-44 max-w-[42vw]" src={consoleURL("static/metrum_logo_white_new.png")} alt="Metrum AI" /></a>
            <div className="min-w-0">
              <p className="font-mono text-xs uppercase text-white/58">Metrum AI Router</p>
              <h1 className="font-display text-3xl text-white">Admin Reports</h1>
              <p className="text-sm text-white/58">Operational usage, savings, routing, and security reporting.</p>
              {version && (
                <div className="mt-2 flex flex-wrap gap-1.5 font-mono text-[0.68rem] uppercase text-white/66 xl:justify-end">
                  {versionLabel && <span className="rounded border border-white/14 bg-white/6 px-2 py-1 text-white">{versionLabel}</span>}
                  {commitLabel && <span className="rounded border border-white/14 bg-white/[0.035] px-2 py-1">Commit {commitLabel}</span>}
                  {buildLabel && <span className="rounded border border-white/14 bg-white/[0.035] px-2 py-1">Built {buildLabel}</span>}
                  {version.license_compile_mode && <span className="rounded border border-metrum-purple/45 bg-metrum-purple/15 px-2 py-1 text-white/80">{version.license_compile_mode}</span>}
                </div>
              )}
            </div>
          </div>
          <div className="border-t border-white/10 pt-4" data-admin-header-filters>
            {requestId ? (
              <button type="button" className="lg:hidden" aria-label="Open report navigation" onClick={() => setMobileNavOpen(true)}>Sections</button>
            ) : <GlobalFilters
              activeTab={activeTab}
              draftFilters={draftFilters}
              filters={filters}
              onDraftChange={setDraftFilters}
              onClearTabFilters={clearTabFilters}
              onSubmit={applyFilters}
              onOpenMobileNav={() => setMobileNavOpen(true)}
            />}
          </div>
        </div>
      </header>
      <div className="grid min-w-0 gap-5 lg:grid-cols-[17rem_minmax(0,1fr)]">
        <Sidebar tabs={tabSpecs} activeTab={activeTab} onTabChange={changeTab} className="sticky top-5 hidden max-h-[calc(100vh-2.5rem)] overflow-y-auto lg:block" />
        <div className="min-w-0">
          {activeTab === "security-events" && securityPosture && (
            <section aria-label="Latest security posture self-test" className="mb-5 rounded-lg border border-white/10 bg-black/70 p-4">
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <h2 className="font-display text-xl text-white">Latest posture self-test</h2>
                <span className="font-mono text-xs uppercase text-white/65">{securityPosture.outcome} · {securityPosture.generated_at}</span>
              </div>
              <ul className="mt-3 grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
                {securityPosture.findings.map((finding) => (
                  <li key={finding.check} className="flex justify-between gap-3 rounded border border-white/10 px-3 py-2 text-sm">
                    <span className="text-white/80">{finding.check}</span>
                    <span className="font-mono uppercase text-white/60">{finding.status}</span>
                  </li>
                ))}
              </ul>
              {Boolean(securityPosture.explicitly_unlimited_callers?.length) && (
                <div className="mt-4">
                  <h3 className="font-semibold">Caller keys with explicitly unlimited quotas</h3>
                  <ul className="mt-2 space-y-1 text-sm">
                    {securityPosture.explicitly_unlimited_callers?.map(key => (
                      <li key={key.id}><code>{key.id}</code> · {key.project}/{key.environment} · {key.source} ({key.scope})</li>
                    ))}
                  </ul>
                </div>
              )}
            </section>
          )}
          {requestId ? <RequestDetail key={requestId} id={requestId} /> : <ReportPanel
            tab={tab}
            report={reportForTab(activeTab, report)}
            filters={filters}
            pageIndex={pageHistory.pageIndex}
            canGoBack={pageHistory.previousCursors.length > 0}
            loading={loading}
            error={error}
            onFiltersChange={updateFilters}
            onPageChange={changePage}
            onRefresh={() => void load(tab, filters)}
          />}
        </div>
      </div>
      {footer}
      <MobileNavDrawer open={mobileNavOpen} tabs={tabSpecs} activeTab={activeTab} onOpenChange={setMobileNavOpen} onTabChange={changeTab} />
    </div>
  );
}
