// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { filter } from "rxjs";
import type { MiddlewareFunction } from "@ag-ui/client";
import type { ActivityDeltaEvent, ActivitySnapshotEvent } from "@ag-ui/core";

export const visualType = "open-generative-ui";

// The Go emitter sends a placeholder and one atomic completion. Check patch
// paths before the SDK can apply them to conversation state.
export const visualEvents: MiddlewareFunction = (input, next) => {
  const pending = new Set<string>();
  let count = 0;
  return next.run(input).pipe(filter(event => {
    if (event.type !== "ACTIVITY_SNAPSHOT" && event.type !== "ACTIVITY_DELTA") return true;
    const activity = event as ActivitySnapshotEvent | ActivityDeltaEvent;
    if (activity.activityType !== visualType || typeof activity.messageId !== "string" || !activity.messageId || activity.messageId.length > 256) return false;
    if (activity.type === "ACTIVITY_SNAPSHOT") {
      const c = activity.content;
      if (++count > 4 || !c || c.generating !== true || !Number.isFinite(c.initialHeight) ||
          Object.keys(c).some(k => k !== "initialHeight" && k !== "generating")) return false;
      pending.add(activity.messageId);
      return true;
    }
    if (!pending.delete(activity.messageId)) return false;
    const patch = activity.patch;
    if (!Array.isArray(patch) || patch.length !== 3) throw new Error("Invalid visual update");
    const [html, complete, done] = patch;
    if (html.op !== "add" || html.path !== "/html" || !Array.isArray(html.value) || html.value.length !== 1 ||
        typeof html.value[0] !== "string" || new TextEncoder().encode(html.value[0]).length > 8192 ||
        complete.op !== "add" || complete.path !== "/htmlComplete" || complete.value !== true ||
        done.op !== "replace" || done.path !== "/generating" || done.value !== false) throw new Error("Invalid visual update");
    return true;
  }));
};
