// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { nativeRenderer } from "./native-renderer";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";
import path from "node:path";

export default defineConfig({
  base: "./",
  plugins: [nativeRenderer(), react(), {
    name: "metrum-copyright",
    generateBundle(_options, bundle) {
      for (const output of Object.values(bundle)) {
        if (output.type === "chunk") {
          // Fail the embedded console build if a dependency upgrade restores
          // hosted transport, session capture, inspection, or HTML rendering.
          for (const [id, module] of Object.entries(output.modules)) {
            if (module.renderedLength && /\/node_modules\/(?:@copilotkit\/(?:web-inspector|learning)|@tanstack\/devtools-event-client|phoenix|maplibre-gl|rehype-raw|react-markdown)\//.test(id)) {
              this.error(`Restricted assistant dependency in production chunk: ${id}`);
            }
          }
          output.code = "// Copyright 2026 Metrum AI\n// SPDX-License-Identifier: Apache-2.0\n" + output.code;
        }
      }
    },
  }],
  resolve: {
    alias: {
      "@jetbrains/websandbox": path.resolve(import.meta.dirname, "./src/sandbox/websandbox.ts"),
      "@copilotkit/learning": path.resolve(import.meta.dirname, "./src/lib/disabledCapture.ts"),
      "phoenix": path.resolve(import.meta.dirname, "./src/lib/disabledCapture.ts"),
      "@tanstack/devtools-event-client": path.resolve(import.meta.dirname, "./src/lib/disabledDevtools.ts"),
      "@": path.resolve(import.meta.dirname, "./src"),
    },
  },
  build: {
    license: { fileName: "static/assets/third-party-licenses.md" },
    outDir: "..",
    emptyOutDir: false,
    assetsDir: "assets",
    rolldownOptions: {
      output: {
        entryFileNames: "static/assets/admin-[hash].js",
        chunkFileNames: "static/assets/admin-[hash].js",
        assetFileNames: "static/assets/admin-[hash][extname]",
      },
    },
  },
});
