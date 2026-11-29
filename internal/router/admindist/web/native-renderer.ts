// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { readFileSync, readdirSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import type { Plugin } from "vite";

// The v2 barrel includes side-effectful chat/markdown initializers. Compile
// these three unmodified upstream modules from the exact published package.
export function nativeRenderer(): Plugin {
  const require = createRequire(import.meta.url);
  const root = path.dirname(require.resolve("@copilotkit/react-core/package.json"));
  const dist = path.join(root, "dist");
  const files = ["components/OpenGenerativeUIRenderer.tsx", "providers/SandboxFunctionsContext.ts", "lib/processPartialHtml.ts"];
  const sources = new Map<string, string>();
  const entry = path.join(root, "src/v2/console-renderer.ts");
  const id = (file: string) => path.join(root, "src/v2", file);
  return {
    name: "pinned-copilotkit-native-renderer",
    enforce: "pre",
    buildStart() {
      if (require(path.join(root, "package.json")).version !== "1.90.2") this.error("Review renderer packaging for the new CopilotKit version");
      const map = readdirSync(dist).find(file => /^copilotkit-.*\.mjs\.map$/.test(file));
      if (!map) this.error("Missing pinned CopilotKit source map");
      const { sources: names, sourcesContent } = JSON.parse(readFileSync(path.join(dist, map), "utf8"));
      for (const file of files) {
        const source = sourcesContent[names.indexOf("../src/v2/" + file)];
        if (typeof source !== "string") this.error("Missing upstream renderer module " + file);
        sources.set(id(file), source);
      }
    },
    resolveId(source, importer) {
      if (source === "@copilotkit/react-core/v2" && importer?.endsWith("/sandbox/Visual.tsx")) return entry;
      if (importer === entry || (importer && sources.has(importer))) {
        const resolved = path.resolve(path.dirname(importer!), source);
        for (const file of sources.keys()) if (file === resolved || file.replace(/\.tsx?$/, "") === resolved) return file;
      }
    },
    load(module) {
      if (module === entry) return 'export { OpenGenerativeUIActivityRenderer } from "./components/OpenGenerativeUIRenderer"; export { SandboxFunctionsContext } from "./providers/SandboxFunctionsContext";';
      return sources.get(module);
    },
  };
}
