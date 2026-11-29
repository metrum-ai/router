// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useState } from "react";
import { consoleURL } from "@/lib/consoleRoutes";

export function RequestDetail({ id }: { id: string }) {
  const [evidence, setEvidence] = useState<string>();
  const [error, setError] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    async function load() {
      const response = await fetch(consoleURL("api/reports/request/" + encodeURIComponent(id)), { credentials: "same-origin", signal: controller.signal });
      if (!response.ok) throw new Error("Request evidence unavailable (HTTP " + response.status + ")");
      setEvidence(JSON.stringify(await response.json(), null, 2));
    }
    void load().catch(err => { if (!controller.signal.aborted) setError(err.message); });
    return () => controller.abort();
  }, [id]);
  return <main className="space-y-4 rounded-lg border border-white/10 p-4">
    <h2 className="font-display text-xl">Request evidence</h2>
    <p className="break-all font-mono">{id}</p>
    {error ? <p role="alert">{error}</p> : evidence ? <pre className="overflow-auto">{evidence}</pre> : <p role="status">Loading request evidence…</p>}
  </main>;
}
