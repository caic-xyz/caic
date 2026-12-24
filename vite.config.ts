// Vite configuration for the SolidJS frontend: plugins, path aliases, and the
// production build policy shared with the other caic frontends.

import { realpathSync } from "fs";
import { resolve } from "path";
import { defineConfig, type Plugin, type Rolldown } from "vite";
import solidPlugin from "vite-plugin-solid";
import solidSVG from "vite-solid-svg";

// occt-import-js ships Emscripten's default loader, which requires these Node
// builtins only inside ENVIRONMENT_IS_NODE branches that the STEP worker never
// runs. Resolve them to an empty module rather than Vite's browser-external stub
// and its build warning; other importers keep the warning. Frontend tests run
// the package under Node outside Vite and keep the real modules.
function occtNodeBuiltins(): Plugin {
  const stub = "\0occt-node-builtin";
  return {
    name: "caic:occt-node-builtins",
    enforce: "pre",
    resolveId: {
      filter: { id: /^(?:crypto|fs|path)$/ },
      handler(id, importer) {
        return importer?.includes("/node_modules/occt-import-js/") ? stub : null;
      },
    },
    load: {
      filter: { id: /^\0occt-node-builtin$/ },
      handler() {
        return "module.exports = {};";
      },
    },
  };
}

// pnpm installs a GitHub dependency under a store directory named after its
// commit. Vite adds the source path of each lazily imported chunk, such as Go
// Mode's BrowserVoiceRuntime, to the hash of the chunk importing it
// (getChunkImportMapKeySignatures in vite/src/node/plugins/importAnalysisBuild.ts),
// so every Go Mode roll renamed the entry chunk and rewrote index.html even when
// no code changed. Resolve Go Mode modules through the stable node_modules
// symlink instead, and resolve their own imports from the package's real
// directory, where pnpm links Go Mode's dependencies. resolve.dedupe keeps
// the shared Solid packages single.
function stableGomodeIds(): Plugin {
  const link = resolve(import.meta.dirname, "node_modules/@gomodedev/gomode");
  const real = realpathSync(link);
  return {
    name: "caic:stable-gomode-ids",
    enforce: "pre",
    async resolveId(source, importer, options) {
      const realImporter = importer?.startsWith(`${link}/`) ? real + importer.slice(link.length) : undefined;
      if (!source.startsWith("@gomodedev/gomode") && realImporter === undefined) return null;
      const r = await this.resolve(source, realImporter ?? importer, { ...options, skipSelf: true });
      if (r === null || r.external || !r.id.startsWith(`${real}/`)) return r;
      return { ...r, id: link + r.id.slice(real.length) };
    },
  };
}

// build.chunkImportMap writes the import map into index.html and also emits it
// as importmap.json, which nothing loads. Drop the copy once index.html has it.
function dropImportMapAsset(): Plugin {
  return {
    name: "caic:drop-import-map-asset",
    enforce: "post",
    generateBundle: {
      order: "post",
      handler(_options, bundle) {
        delete bundle["importmap.json"];
      },
    },
  };
}

// startupChunks lays out the modules index.tsx loads before the first render
// as three chunks that the entry chunk imports directly: gomode (the Go Mode
// shell, renamed by each roll), vendor (other npm code, renamed by dependency
// updates), and app (caic code, renamed by most changes). Automatic splitting
// otherwise gives each module that the startup path shares with a lazy
// feature its own file, down to 200-byte icons, and the browser discovers
// those nested imports one round trip at a time. Lazy features keep their
// automatic chunks.
function startupChunks(): Rolldown.CodeSplittingOptions {
  const entry = resolve(import.meta.dirname, "frontend/src/index.tsx");
  // The module graph is fixed within one chunking pass, which reuses each
  // ModuleInfo; key the startup set on the entry's.
  const sets = new WeakMap<Rolldown.ModuleInfo, Set<string>>();
  const startup = (ctx: Rolldown.ChunkingContext): Set<string> => {
    const root = ctx.getModuleInfo(entry);
    if (root === null) throw new Error(`startupChunks: ${entry} is not in the module graph`);
    let set = sets.get(root);
    if (set === undefined) {
      set = new Set();
      for (const stack = [entry]; stack.length > 0;) {
        const id = stack.pop()!;
        if (set.has(id)) continue;
        set.add(id);
        stack.push(...(ctx.getModuleInfo(id)?.importedIds ?? []));
      }
      sets.set(root, set);
    }
    return set;
  };
  const group = (name: string, priority: number, match: (id: string) => boolean): Rolldown.CodeSplittingGroup => ({
    name: (id: string, ctx: Rolldown.ChunkingContext) => (match(id) && startup(ctx).has(id) ? name : null),
    debugName: name,
    priority,
  });
  const isGomode = (id: string) => id.includes("/node_modules/@gomodedev/gomode/");
  return {
    groups: [
      // A group also takes the dependencies of its modules that no group with
      // a higher priority has taken. vendor goes first so that solid-js and
      // @solidjs/router, which Go Mode imports too, stay out of the gomode
      // chunk that each Go Mode roll renames.
      group("vendor", 3, (id) => id.includes("/node_modules/") && !isGomode(id)),
      group("gomode", 2, isGomode),
      // The entry stays its own chunk: when a group absorbs it, Vite drops
      // index.html from its manifest and leaves a dangling import map entry.
      group("app", 1, (id) => id !== entry),
    ],
  };
}

export default defineConfig({
  root: "frontend",
  logLevel: "warn",
  plugins: [stableGomodeIds(), solidPlugin(), solidSVG(), dropImportMapAsset()],
  resolve: {
    // Linked hosts share signals and router contexts with the application.
    dedupe: ["@solidjs/router", "solid-js"],
    alias: {
      "@sdk": resolve(import.meta.dirname, "sdk/caic/ts/v2"),
    },
  },
  build: {
    // The startup budget walks Vite's static imports and CSS dependencies.
    // Keep this build-only metadata in .vite, which go:embed and git exclude.
    manifest: true,
    // Matches the browsers Vite 8 supports by default; pinned so a Vite upgrade
    // cannot silently move the floor.
    target: "baseline-widely-available",
    // Chunks import each other through stable keys that an import map in
    // index.html resolves to hashed names, so a changed chunk renames only
    // itself rather than every chunk that imports it, directly or not. Every
    // browser of the target above supports import maps. The service worker
    // never caches index.html, so the map always matches the deployed chunks.
    // The STEP worker is bundled into one file and imports no chunk.
    chunkImportMap: true,
    rolldownOptions: {
      output: {
        codeSplitting: startupChunks(),
      },
    },
    minify: "oxc",
    cssMinify: "lightningcss",
    outDir: "../backend/frontend/dist",
    emptyOutDir: true,
    reportCompressedSize: false,
    // The largest chunks, CAD (three.js) and PdfPreview (pdfjs-dist), load only
    // on demand; scripts/startup_budget.mjs gates the initial payload. This
    // limit only catches a heavy dependency landing in one chunk by accident.
    chunkSizeWarningLimit: 800,
    // The bundle is brotli-compressed into the Go binary, so a source map would
    // be embedded as dead weight. Debug against the dev server instead.
    sourcemap: false,
  },
  worker: {
    plugins: () => [occtNodeBuiltins()],
  },
  server: {
    proxy: {
      "/api": "http://localhost:2242",
    },
  },
});
