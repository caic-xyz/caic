// Tests that committed dist chunks import each other through the import map, so a changed chunk renames only itself.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { brotliDecompressSync } from "node:zlib";

const dist = join(import.meta.dirname, "../backend/frontend/dist");
const read = (path) => brotliDecompressSync(readFileSync(join(dist, `${path}.br`))).toString("utf8");

test("dist chunks import each other through the import map", () => {
  const files = new Set(
    readdirSync(join(dist, "assets"))
      .filter((f) => f.endsWith(".br"))
      .map((f) => `/assets/${f.slice(0, -3)}`),
  );
  const maps = [...read("index.html").matchAll(/<script type="importmap">(.*?)<\/script>/gs)];
  assert.equal(maps.length, 1, "index.html holds one import map");
  const { imports } = JSON.parse(maps[0][1]);
  const mapped = new Set(Object.values(imports));
  for (const [key, file] of Object.entries(imports)) assert.ok(files.has(file), `${key} maps to missing ${file}`);

  for (const chunk of [...files].filter((f) => f.endsWith(".js"))) {
    const source = read(chunk.slice(1));
    for (const [ref] of source.matchAll(/\/?assets\/[\w-]+\.(?:js|css)/g)) {
      const path = ref.startsWith("/") ? ref : `/${ref}`;
      if (path === chunk || path in imports) continue;
      // A hashed name in a chunk ties its hash to the referenced file's
      // content: one changed chunk would rename every chunk above it. Only a
      // file outside the map, such as a worker script, may be named directly.
      assert.ok(!mapped.has(path), `${chunk} names ${path} directly instead of its import map key`);
      assert.ok(files.has(path), `${chunk} references missing ${path}`);
    }
  }
});
