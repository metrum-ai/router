// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { tokenizer } from "acorn";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";
import path from "node:path";

export default defineConfig({
  base: "./",
  plugins: [react(), {
    name: "metrum-copyright",
    // Include the post-minification formatting policy in content-addressed asset names.
    augmentChunkHash: () => "scan-readable-ternaries-v1",
    generateBundle(_options, bundle) {
      for (const output of Object.values(bundle)) {
        if (output.type === "chunk") {
          // Keep a ternary before a leading decimal distinct from optional chaining.
          // Tokenization leaves strings, regexps and template text untouched.
          const source = output.code;
          const parts: string[] = [];
          let start = 0;
          for (const token of tokenizer(source, { ecmaVersion: "latest", sourceType: "module" })) {
            if (token.type.label === "?" && /^\.\d/.test(source.slice(token.end, token.end + 2))) {
              parts.push(source.slice(start, token.end), " ");
              start = token.end;
            }
          }
          output.code = "// Copyright 2026 Metrum AI\n// SPDX-License-Identifier: Apache-2.0\n" + parts.join("") + source.slice(start);
        }
      }
    },
  }],
  resolve: {
    alias: {
      "@": path.resolve(import.meta.dirname, "./src"),
    },
  },
  build: {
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
