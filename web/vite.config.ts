import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { build, type Plugin, type Rolldown } from "vite";
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// The build writes straight into the directory the Go binary embeds. The
// directory keeps one committed placeholder (.gitkeep) so `go build` works on
// a fresh clone with no UI built; Vite empties the directory, so put it back.
const outDir = fileURLToPath(new URL("../internal/web/dist", import.meta.url));

function keepPlaceholder(): Plugin {
  return {
    name: "keep-dist-placeholder",
    apply: "build",
    closeBundle() {
      mkdirSync(outDir, { recursive: true });
      writeFileSync(`${outDir}/.gitkeep`, "");
    },
  };
}

// The npm packages whose code is in the bundle, as the bundler saw it: a module
// under node_modules belongs to the package it is in, and a helper a build tool
// injects ("\0vite/...", "\0rolldown/...") to that tool's package. The list is
// written to bundled-packages.json (committed), which THIRD_PARTY_NOTICES is
// generated from (internal/noticegen): when the bundle gains or loses a package,
// or a version changes, the build changes the file, so the tree is no longer
// clean after a build and the Go test of the notices fails. A module that
// belongs to no package found here fails the build.
const webDir = fileURLToPath(new URL(".", import.meta.url));

function recordBundledPackages(): Plugin {
  return {
    name: "record-bundled-packages",
    apply: "build",
    generateBundle(_options, bundle) {
      const found = new Map<string, string>();
      for (const out of Object.values(bundle)) {
        if (out.type !== "chunk") continue;
        for (const id of Object.keys(out.modules)) {
          const path = id.replaceAll("\\", "/");
          const inModules = path.match(/^(.*\/node_modules\/((?:@[^/]+\/)?[^/]+))\//);
          const injected = path.match(/^\0((?:@[^/]+\/)?[^/]+)\//);
          let dir: string;
          if (inModules?.[1]) dir = inModules[1];
          else if (injected?.[1]) dir = `${webDir}node_modules/${injected[1]}`;
          else if (path.startsWith(webDir.replaceAll("\\", "/")) && !path.includes("/node_modules/")) continue;
          else throw new Error(`bundled module ${JSON.stringify(id)} belongs to no known package`);
          const pkg = JSON.parse(readFileSync(`${dir}/package.json`, "utf8")) as { name: string; version: string };
          found.set(pkg.name, pkg.version);
        }
      }
      const list = [...found].sort(([a], [b]) => (a < b ? -1 : 1)).map(([name, version]) => ({ name, version }));
      writeFileSync(`${webDir}bundled-packages.json`, JSON.stringify(list, null, 2) + "\n");
    },
  };
}

// The service worker (src/sw/sw.ts) is built after the app, as /sw.js: a fixed name (a browser finds its worker by
// URL), one classic script (no module worker, no shared chunk with the app) made only of this repository's own code.
// It must stay that small: a module from a package fails the build here.
const swEntry = fileURLToPath(new URL("src/sw/sw.ts", import.meta.url));

function serviceWorker(): Plugin {
  return {
    name: "service-worker",
    apply: "build",
    async closeBundle() {
      const result = await build({
        configFile: false,
        logLevel: "warn",
        publicDir: false,
        build: {
          outDir,
          emptyOutDir: false,
          copyPublicDir: false,
          sourcemap: false,
          target: "es2022",
          lib: { entry: swEntry, formats: ["iife"], name: "cockpitServiceWorker", fileName: () => "sw.js" },
        },
      });
      const outputs = (Array.isArray(result) ? result : [result]) as Rolldown.RolldownOutput[];
      for (const o of outputs) {
        for (const chunk of o.output) {
          if (chunk.type !== "chunk") continue;
          for (const id of Object.keys(chunk.modules)) {
            const path = id.replaceAll("\\", "/");
            if (!path.startsWith(webDir.replaceAll("\\", "/") + "src/") || path.includes("/node_modules/")) {
              throw new Error(`the service worker bundles ${JSON.stringify(id)}: it may use only web/src code`);
            }
          }
        }
      }
    },
  };
}

export default defineConfig({
  plugins: [react(), keepPlaceholder(), recordBundledPackages(), serviceWorker()],
  build: {
    outDir,
    emptyOutDir: true,
    sourcemap: false,
    assetsInlineLimit: 0, // never inline an asset as a data: URI
    cssCodeSplit: false,
    modulePreload: { polyfill: false }, // no injected helper script
    target: "es2022",
  },
  server: { proxy: { "/v1": "http://127.0.0.1:8740" } },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}", "tests/**/*.test.{ts,tsx}"],
    setupFiles: ["./src/test/setup.ts"],
    css: false,
    restoreMocks: true,
  },
});
