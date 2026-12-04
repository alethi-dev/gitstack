// Copies the pinned htmx build out of node_modules into static/vendor so the
// server self-hosts it instead of depending on unpkg at runtime. Runs as part
// of `bun run build` (and the Dockerfile's bun run build).
import { copyFileSync, mkdirSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = dirname(dirname(fileURLToPath(import.meta.url)));
const src = join(root, "node_modules", "htmx.org", "dist", "htmx.min.js");
const dst = join(root, "static", "vendor", "htmx.min.js");
mkdirSync(dirname(dst), { recursive: true });
copyFileSync(src, dst);
console.log("vendored", dst);
