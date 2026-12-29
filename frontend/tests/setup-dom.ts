// Installs shared Solid/router runtimes, jsdom globals, TSX transforms, and asset stubs for frontend tests.
// Loaded via `node --test --import ./frontend/tests/setup-dom.ts` so every test-file child
// process gets a DOM before module evaluation, like vitest's environment: "jsdom".
// jsdom rather than happy-dom serves the select `value` fixup and the Markdown sanitizer.
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { createRequire, registerHooks } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { JSDOM, VirtualConsole } from "jsdom";
import { afterEach } from "node:test";

declare global {
  interface Window {
    gomodeAuth?: {
      onmessage?: ((event: { data: string }) => void) | null;
      postMessage(message: string): void;
    };
  }
}

// Load the assertion facade FIRST, before the jsdom globals are installed below: chai 6
// subclasses the global `Event` at module-evaluation time for its plugin events, so it must
// capture Node's native Event. Everything evaluated after the globals block (components,
// tests) sees jsdom's Event, matching vitest's jsdom environment.
await import("@tests/expect");

// Drop jsdom's "Not implemented" reports (navigation, scrollBy): tests do not
// depend on those browser features, and each report would print to stderr.
const virtualConsole = new VirtualConsole().forwardTo(console, { jsdomErrors: "none" });
virtualConsole.on("jsdomError", (error: Error & { type?: string }) => {
  if (error.type !== "not-implemented") console.error(error);
});
const dom = new JSDOM('<!doctype html><html><body id="root"></body></html>', {
  url: "http://localhost:3000/",
  pretendToBeVisual: true,
  virtualConsole,
});

const globals = dom.window as unknown as Record<string, unknown>;
const globalTarget = globalThis as unknown as Record<string, unknown>;
for (const key of [
  "document",
  "HTMLElement",
  "HTMLMediaElement",
  "HTMLInputElement",
  "HTMLSelectElement",
  "HTMLTextAreaElement",
  "HTMLHeadElement",
  "HTMLBodyElement",
  "HTMLHtmlElement",
  "HTMLAnchorElement",
  "HTMLButtonElement",
  "HTMLIFrameElement",
  "SVGElement",
  "Element",
  "Node",
  "DOMParser",
  "XMLSerializer",
  "NodeFilter",
  "DOMRect",
  "DOMRectReadOnly",
  "Event",
  "EventTarget",
  "CustomEvent",
  "KeyboardEvent",
  "MouseEvent",
  "getComputedStyle",
  "localStorage",
  "sessionStorage",
  "CSSStyleSheet",
]) {
  const value = globals[key];
  if (value !== undefined) globalTarget[key] = value;
}
globalTarget["window"] = dom.window;
Object.defineProperty(globalTarget, "navigator", { value: dom.window.navigator, configurable: true });

// Delegate the timer family from the jsdom window to globalThis so node:test's fake
// timers (which replace the globals) govern `window.setTimeout` calls too. Late-bound:
// reads the current global at call time so fake-timer swaps are honored.
for (const timer of [
  "setTimeout",
  "setInterval",
  "clearTimeout",
  "clearInterval",
  "setImmediate",
  "clearImmediate",
  "queueMicrotask",
]) {
  if (globalTarget[timer] !== undefined) {
    Object.defineProperty(dom.window, timer, {
      configurable: true,
      value: (...args: unknown[]) => {
        const fn = (globalThis as unknown as Record<string, (...args: unknown[]) => unknown>)[timer];
        if (!fn) throw new Error(`Missing global timer: ${timer}`);
        return fn(...args);
      },
    });
  }
}

// Stateless rAF shim over globalThis.setTimeout so node:test fake-timer resets
// cannot leave jsdom's internal interval counter wedged for later tests.
let nextFrameId = 0;
const pendingFrames = new Map<number, ReturnType<typeof setTimeout>>();
globalTarget["requestAnimationFrame"] = (callback: FrameRequestCallback): number => {
  const id = ++nextFrameId;
  const handle = globalThis.setTimeout(() => {
    pendingFrames.delete(id);
    callback(performance.now());
  }, 16);
  pendingFrames.set(id, handle);
  return id;
};
globalTarget["cancelAnimationFrame"] = (id: number): void => {
  const handle = pendingFrames.get(id);
  if (handle === undefined) return;
  pendingFrames.delete(id);
  globalThis.clearTimeout(handle);
};
Object.defineProperty(dom.window, "requestAnimationFrame", {
  configurable: true,
  value: (callback: FrameRequestCallback) => globalThis.requestAnimationFrame(callback),
});
Object.defineProperty(dom.window, "cancelAnimationFrame", {
  configurable: true,
  value: (id: number) => globalThis.cancelAnimationFrame(id),
});

globalTarget["matchMedia"] = dom.window.matchMedia.bind(dom.window);

// Component code reads DOM constructors from the global scope, where jsdom
// exposes them only on its window. ResizeObserver is absent entirely, so stub
// the methods components call.
globalTarget["MutationObserver"] = dom.window.MutationObserver;
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
globalTarget["ResizeObserver"] = ResizeObserverStub as unknown as typeof ResizeObserver;

// jsdom does not implement window scrolling, and components scroll on mount;
// stub it as a no-op.
globalTarget["scrollTo"] = () => {};
dom.window.scrollTo = () => {};

// jsdom does not implement element scrolling; components may use it to keep a
// selected item visible without needing browser layout in unit tests.
const HTMLElementCtor = globalTarget["HTMLElement"] as unknown as { prototype: Record<string, unknown> };
if (!HTMLElementCtor.prototype.scrollIntoView) {
  Object.defineProperty(HTMLElementCtor.prototype, "scrollIntoView", {
    configurable: true,
    value: () => {},
  });
}

// jsdom does not implement SVG getBBox; stub it so SVG renderers like mermaid
// can measure elements in unit tests.
const SVGElementCtor = globalTarget["SVGElement"] as unknown as { prototype: Record<string, unknown> };
if (SVGElementCtor && !SVGElementCtor.prototype.getBBox) {
  Object.defineProperty(SVGElementCtor.prototype, "getBBox", {
    configurable: true,
    value: () => ({ x: 0, y: 0, width: 100, height: 100, top: 0, left: 0, right: 100, bottom: 100, toJSON: () => {} }),
  });
}

// jsdom does not implement HTMLDialogElement.showModal / close; stub them so
// components using native <dialog> (CloneRepoDialog, CameraCapture) don't
// throw when calling showModal in onMount.
const dialogCtor = Object.getPrototypeOf(dom.window.document.createElement("dialog")) as {
  constructor: unknown;
  prototype?: undefined;
} & Record<string, unknown>;
if (dialogCtor && !dialogCtor.showModal) {
  dialogCtor.showModal = function showModal(this: HTMLDialogElement) {
    this.setAttribute("open", "");
  };
  dialogCtor.close = function close(this: HTMLDialogElement) {
    this.removeAttribute("open");
    this.dispatchEvent(new Event("close"));
  };
}

// Now that the DOM exists, register jest-dom matchers (imports @testing-library/dom, whose
// `screen` binds document.body at module-evaluation time) and the testing-library cleanup hook.
const { registerDomMatchers } = await import("@tests/expect");
await registerDomMatchers();
const { cleanup, configure } = await import("@solidjs/testing-library");
// Guard waitFor / findBy* against >1 s CPU preemption pauses on contended CI runners.
configure({ asyncUtilTimeout: 4000 });
afterEach(cleanup);

// CSS modules, SVG components (?solid via vite-solid-svg), ?url assets, and ?raw text
// imports are build-time transforms the node runner does not perform; stub them here.
const STUB_SUFFIXES = [".css", ".png", ".jpg", ".jpeg", ".woff", ".woff2"];

const isStubbedSpecifier = (specifier: string): boolean => {
  const path = specifier.split("?")[0]!;
  if (specifier.includes("?url") || specifier.includes("?solid") || specifier.includes("?raw")) return true;
  return STUB_SUFFIXES.some((suffix) => path.endsWith(suffix));
};

// Solid TSX must go through babel-preset-solid (the vite-plugin-solid transform);
// esbuild cannot compile Solid's JSX, and solid-js ships no jsx-runtime functions.
const loadModule = createRequire(import.meta.url);

// Each test file runs in its own process and most import the same components, so
// the processes share compiled TSX on disk, one entry per source file. An entry
// starts with a hash of everything its code depends on: this file holds the Babel
// options, and the lockfile pins Babel and its presets.
const root = path.resolve(import.meta.dirname, "../..");
const cacheDir = path.join(root, "node_modules/.cache/solid-tsx");
const compilerKey = createHash("sha256")
  .update(readFileSync(import.meta.filename))
  .update(readFileSync(path.join(root, "pnpm-lock.yaml")))
  .digest("hex");

function compileTSX(filePath: string): string {
  const source = readFileSync(filePath, "utf8");
  const header = `// ${createHash("sha256").update(compilerKey).update(source).digest("hex")}\n`;
  const entry = path.join(cacheDir, `${createHash("sha256").update(filePath).digest("hex")}.js`);
  try {
    const cached = readFileSync(entry, "utf8");
    if (cached.startsWith(header)) return cached;
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code !== "ENOENT") throw err;
  }
  // Neither pure TypeScript tests nor cached components need the Babel dependency
  // graph, so load it only here.
  const babel = loadModule("@babel/core") as typeof import("@babel/core");
  const result = babel.transformSync(source, {
    filename: filePath,
    sourceType: "module",
    presets: [
      [loadModule.resolve("babel-preset-solid"), { moduleName: "solid-js/web", generate: "dom", hydratable: false }],
      [loadModule.resolve("@babel/preset-typescript"), { isTSX: true, allExtensions: true }],
    ],
  });
  const code = header + (result?.code ?? "");
  // Rename so a concurrent test process never reads a partial entry.
  mkdirSync(cacheDir, { recursive: true });
  const staged = `${entry}.${process.pid}`;
  writeFileSync(staged, code);
  renameSync(staged, entry);
  return code;
}

registerHooks({
  resolve(specifier, context, nextResolve) {
    // Match Vite's runtime deduplication when gomode is linked from a sibling checkout.
    if (specifier === "@solidjs/router" || specifier === "solid-js" || specifier.startsWith("solid-js/")) {
      return nextResolve(specifier, { ...context, parentURL: import.meta.url });
    }
    if (specifier.includes("?raw")) {
      // ?raw keeps its real file: resolve the stripped specifier, then mark the URL so
      // the load hook below can serve the file's text as the module's default export.
      const resolved = nextResolve(specifier.split("?")[0]!, context);
      return { url: `${resolved.url}?raw`, shortCircuit: true };
    }
    if (isStubbedSpecifier(specifier)) {
      return { url: `test-asset:${specifier}`, shortCircuit: true };
    }
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (url.startsWith("test-asset:")) {
      const specifier = url.slice("test-asset:".length);
      if (specifier.includes("?solid")) {
        // Solid components expect a component function returning a DOM node; forward the
        // props (data-testid, class, ...) as attributes so queries keep working.
        return {
          format: "module",
          shortCircuit: true,
          source:
            `export default (props) => {\n` +
            `  const el = globalThis.document.createElement("span");\n` +
            `  for (const key of Object.keys(props)) {\n` +
            `    if (key !== "children") el.setAttribute(key, String(props[key]));\n` +
            `  }\n` +
            `  return el;\n` +
            `};`,
        };
      }
      if (specifier.includes("?url")) {
        return { format: "module", shortCircuit: true, source: `export default ${JSON.stringify(specifier)};` };
      }
      if (specifier.endsWith(".css")) {
        // CSS modules: class names are scoped per module with a stable hash, mirroring
        // vitest's default so substring class assertions stay exact.
        let hash = 5381;
        for (const ch of specifier) hash = ((hash << 5) + hash + ch.charCodeAt(0)) >>> 0;
        return {
          format: "module",
          shortCircuit: true,
          source: `const styles = new Proxy({}, { get: (_target, key) => typeof key === "string" ? \`_\${key}_${hash.toString(36)}\` : key }); export default styles;`,
        };
      }
      // Images and fonts: a stable URL string.
      return { format: "module", shortCircuit: true, source: `export default ${JSON.stringify(specifier)};` };
    }
    if (url.endsWith("?raw")) {
      const filePath = fileURLToPath(url.slice(0, -"?raw".length));
      return {
        format: "module",
        shortCircuit: true,
        source: `export default ${JSON.stringify(readFileSync(filePath, "utf8"))};`,
      };
    }
    if (/\.tsx$/.test(url.split("?")[0]!)) {
      return { format: "module", shortCircuit: true, source: compileTSX(fileURLToPath(url.split("?")[0]!)) };
    }
    return nextLoad(url, context);
  },
});
