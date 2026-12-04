// Minifies the hand-written page scripts (static/*.js) into static/min/,
// which ui/static.go embeds. The readable sources stay the checked-in truth;
// static/min/ is a gitignored build artifact like static/dist and static/css.
// Runs as part of `bun run build` (so `mage ui build` and the Dockerfile).
//
// Each output starts with a /*src:<digest>*/ line naming the source it was
// built from. package ui serves the minified copy only when that digest
// matches the embedded source, so a stale artifact (a source edited without
// rerunning the build) falls back to the readable source instead of shipping
// old behavior.
import { createHash } from "node:crypto";
import { readdirSync, readFileSync, writeFileSync, mkdirSync, rmSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { transformWithEsbuild } from "vite";

const root = dirname(dirname(fileURLToPath(import.meta.url)));
const srcDir = join(root, "static");
const outDir = join(root, "static", "min");
mkdirSync(outDir, { recursive: true });
for (const f of readdirSync(outDir)) {
  if (f.endsWith(".js")) rmSync(join(outDir, f));
}

let before = 0;
let after = 0;
for (const name of readdirSync(srcDir).filter((f) => f.endsWith(".js"))) {
  const src = readFileSync(join(srcDir, name), "utf8");
  // Classic (non-module) scripts: with no output format set, esbuild keeps
  // top-level names, which other scripts and templates may reference as
  // globals. The target matches vite's default browser baseline.
  const { code } = await transformWithEsbuild(src, name, {
    loader: "js",
    minify: true,
    target: ["es2020", "edge88", "firefox78", "chrome87", "safari14"],
  });
  const digest = createHash("sha256").update(src).digest("hex").slice(0, 16);
  writeFileSync(join(outDir, name), `/*src:${digest}*/\n${code}`);
  before += src.length;
  after += code.length;
}
console.log(`minified page scripts: ${before} -> ${after} bytes`);
