// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// CopilotKit imports its optional session collectors even in headless builds.
export function createCollector(): never {
  throw new Error("Session recording is disabled in the admin console");
}
export const createTrajectoryCollector = createCollector;

// The hosted transport uses Phoenix. Console runs use same-origin HTTP SSE.
export class Socket {
  constructor() {
    throw new Error("Hosted assistant transport is disabled in the admin console");
  }
}
