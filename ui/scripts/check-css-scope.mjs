// Refuses bare short class names at the root of a selector in ui/styles.
//
// app.css, review.css and site.css each bundle many pages' styles, so a
// root class is global: the contribution chart's `.cc { border; ... }`
// also matched the homepage hero's `.hm-code .cc` diff cells and boxed
// every line. Short names are the ones that collide, so a selector may
// only start at a class of 1-3 characters when an ancestor scopes it
// (`.hm-code .cc`) or it is nested inside another rule. Name a root
// class after its family instead (`.cc-card`, `.hs-hero`).
//
// Run by `bun run lint:css` (mage lint, CI). Exits 1 and lists each
// offending selector as file:line.
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const MAX_SHORT = 3;

// bareShortRoots returns {line, selector} for every top-level selector in
// css whose first compound carries a class and only short classes.
export function bareShortRoots(css) {
  const src = css.replace(/\/\*[\s\S]*?\*\//g, (c) => c.replace(/[^\n]/g, " "));
  const found = [];
  // Each open block is "at" (an at-rule, whose body holds rules) or
  // "rule" (a style rule, whose nested rules are scoped by it).
  const stack = [];
  let start = 0;
  for (let i = 0; i < src.length; i++) {
    const ch = src[i];
    if (ch === "{") {
      const prelude = src.slice(start, i).trim();
      const isAt = prelude.startsWith("@");
      if (!isAt && !stack.includes("rule")) {
        const line = src.slice(0, start + src.slice(start, i).search(/\S/)).split("\n").length;
        for (const sel of splitTop(prelude, ",")) {
          if (startsAtShortClass(sel)) found.push({ line, selector: sel.trim() });
        }
      }
      stack.push(isAt ? "at" : "rule");
      start = i + 1;
    } else if (ch === "}") {
      stack.pop();
      start = i + 1;
    } else if (ch === ";") {
      start = i + 1;
    }
  }
  return found;
}

// startsAtShortClass reports whether a complex selector's first compound
// that names a class names only short ones. Leading compounds with no
// class (`[data-theme="light"]`, `:root`, `html`) are theme or document
// scoping, not an ancestor that keeps the class local.
function startsAtShortClass(sel) {
  for (const compound of splitTop(sel.trim(), " >+~")) {
    const classes = [...stripGroups(compound).matchAll(/\.(-?[_a-zA-Z][\w-]*)/g)].map((m) => m[1]);
    if (classes.length === 0) continue;
    return classes.every((c) => c.length <= MAX_SHORT);
  }
  return false;
}

// splitTop splits s on any of seps outside (), [] and quotes, dropping
// empty pieces.
function splitTop(s, seps) {
  const out = [];
  let depth = 0;
  let quote = "";
  let cur = "";
  for (const ch of s) {
    if (quote) {
      if (ch === quote) quote = "";
    } else if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === "(" || ch === "[") {
      depth++;
    } else if (ch === ")" || ch === "]") {
      depth--;
    } else if (depth === 0 && seps.includes(ch)) {
      if (cur.trim()) out.push(cur);
      cur = "";
      continue;
    }
    cur += ch;
  }
  if (cur.trim()) out.push(cur);
  return out;
}

// stripGroups drops (...) and [...] so classes inside :not(.x) or an
// attribute value don't count as the compound's own.
function stripGroups(s) {
  let prev;
  do {
    prev = s;
    s = s.replace(/\([^()]*\)|\[[^[\]]*\]/g, "");
  } while (s !== prev);
  return s;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const ui = dirname(dirname(fileURLToPath(import.meta.url)));
  const dir = join(ui, "styles");
  let bad = 0;
  for (const name of readdirSync(dir)
    .filter((f) => f.endsWith(".css"))
    .sort()) {
    const file = join(dir, name);
    for (const { line, selector } of bareShortRoots(readFileSync(file, "utf8"))) {
      console.error(`${relative(ui, file)}:${line}: ${selector}`);
      bad++;
    }
  }
  if (bad > 0) {
    console.error(
      `\ncheck-css-scope: ${bad} selector(s) start at a bare class of ${MAX_SHORT} characters or fewer.\n` +
        "Every page shares these stylesheets, so a short root class leaks onto any element\n" +
        "elsewhere with the same name. Scope it under its component (.hm-code .cc) or give\n" +
        "the root a family name (.cc-card).",
    );
    process.exit(1);
  }
  console.log("check-css-scope: no bare short root classes");
}
