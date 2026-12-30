import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { brotliCompressSync, constants, gzipSync } from "node:zlib";

import react from "@vitejs/plugin-react";
import type { Plugin } from "vite";
import { defineConfig } from "vitest/config";

function gzip(raw: Buffer): Buffer {
  const data = gzipSync(raw, { level: 9 });
  data[9] = 255;
  return data;
}

function precompress(): Plugin {
  return {
    name: "kubehenge-precompress",
    apply: "build",
    async writeBundle({ dir }, bundle) {
      if (dir === undefined) {
        throw new Error("precompress needs the build's output directory");
      }
      const text = Object.keys(bundle).filter((name) => /\.(?:html|js|css|svg|json)$/u.test(name));
      await Promise.all(
        text.map(async (name) => {
          const raw = await readFile(join(dir, name));
          const forms = {
            br: brotliCompressSync(raw, {
              params: {
                [constants.BROTLI_PARAM_QUALITY]: constants.BROTLI_MAX_QUALITY,
                [constants.BROTLI_PARAM_SIZE_HINT]: raw.length,
              },
            }),
            gz: gzip(raw),
          };
          const smaller = Object.entries(forms).filter(([, data]) => data.length < raw.length);
          await Promise.all(smaller.map(([suffix, data]) => writeFile(join(dir, `${name}.${suffix}`), data)));
        }),
      );
    },
  };
}

export default defineConfig({
  plugins: [react(), precompress()],
  build: {
    outDir: "../pkg/ui/dist",
    emptyOutDir: true,
    assetsInlineLimit: 0,
    reportCompressedSize: false,
    rolldownOptions: {
      onLog(level, log, handle) {
        if (log.code === "INEFFECTIVE_DYNAMIC_IMPORT") {
          throw new Error(log.message);
        }
        handle(level, log);
      },
    },
  },
  server: {
    proxy: { "/api": { target: "https://localhost:8443", secure: false } },
  },
  test: {
    environment: "happy-dom",
    setupFiles: ["src/test-setup.ts"],
    testTimeout: 20_000,
  },
});
