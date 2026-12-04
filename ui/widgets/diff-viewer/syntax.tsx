import type { JSX } from "solid-js";

type TokenKind =
  | "keyword"
  | "string"
  | "comment"
  | "number"
  | "function"
  | "tag"
  | "attr"
  | "punct";

export interface SyntaxToken {
  text: string;
  kind?: TokenKind;
}

const tsKeywords = new Set([
  "as",
  "async",
  "await",
  "break",
  "case",
  "catch",
  "class",
  "const",
  "continue",
  "debugger",
  "declare",
  "default",
  "delete",
  "do",
  "else",
  "enum",
  "export",
  "extends",
  "false",
  "finally",
  "for",
  "from",
  "function",
  "get",
  "if",
  "implements",
  "import",
  "in",
  "interface",
  "instanceof",
  "let",
  "new",
  "null",
  "of",
  "private",
  "protected",
  "public",
  "readonly",
  "return",
  "set",
  "static",
  "super",
  "switch",
  "this",
  "throw",
  "true",
  "try",
  "type",
  "typeof",
  "undefined",
  "var",
  "void",
  "while",
  "with",
  "yield",
]);

// maxHighlightLineLength caps the line length we will tokenize or inject
// highlight HTML for. Minified/generated one-liners (a 123KB single-line
// app.css) explode into tens of thousands of spans in a single diff row and
// freeze the page laying them out; past the cap the line renders as one plain
// text node. Mirrors the server cap (diffHighlightMaxLineBytes in
// ui/server/highlight_lines.go), and also shields against oversized fragments
// from stale server caches.
const maxHighlightLineLength = 2048;

export function syntaxTokens(filePath: string, line: string): SyntaxToken[] {
  if (line.length > maxHighlightLineLength) return [{ text: line }];
  const lang = languageForPath(filePath);
  if (lang === "html") return htmlTokens(line);
  if (lang === "ts") return tsTokens(line);
  return [{ text: line }];
}

export function HighlightedCode(props: {
  path: string;
  content: string;
  html?: string;
}): JSX.Element {
  // Prefer the server's tree-sitter rendering (same engine as the blob view).
  // It arrives as already-escaped, per-line balanced HTML, so it is safe to
  // inject directly. Fall back to the lightweight client tokenizer when the
  // server didn't highlight this line (unsupported language / large blob).
  if (props.html != null && props.html !== "" && props.content.length <= maxHighlightLineLength) {
    return <span class="diff-hl" innerHTML={props.html} />;
  }
  return (
    <>
      {syntaxTokens(props.path, props.content).map((token) =>
        token.kind ? <span class={`diff-syntax-${token.kind}`}>{token.text}</span> : token.text,
      )}
    </>
  );
}

function languageForPath(filePath: string): "html" | "ts" | "" {
  const lower = filePath.toLowerCase();
  if (/\.(html?|svelte|vue)$/.test(lower)) return "html";
  if (/\.(tsx?|jsx?|mjs|cjs)$/.test(lower)) return "ts";
  return "";
}

function htmlTokens(line: string): SyntaxToken[] {
  const out: SyntaxToken[] = [];
  let i = 0;
  while (i < line.length) {
    if (line.startsWith("<!--", i)) {
      const end = line.indexOf("-->", i + 4);
      const next = end < 0 ? line.length : end + 3;
      out.push({ text: line.slice(i, next), kind: "comment" });
      i = next;
      continue;
    }
    if (line[i] === "<") {
      const end = line.indexOf(">", i + 1);
      const next = end < 0 ? line.length : end + 1;
      out.push(...htmlTagTokens(line.slice(i, next)));
      i = next;
      continue;
    }
    const nextTag = line.indexOf("<", i);
    const next = nextTag < 0 ? line.length : nextTag;
    out.push({ text: line.slice(i, next) });
    i = next;
  }
  return mergePlainTokens(out);
}

function htmlTagTokens(tag: string): SyntaxToken[] {
  const out: SyntaxToken[] = [];
  let i = 0;
  const pushPunct = (n = 1) => {
    out.push({ text: tag.slice(i, i + n), kind: "punct" });
    i += n;
  };

  if (tag.startsWith("</")) pushPunct(2);
  else if (tag.startsWith("<")) pushPunct(1);

  const tagName = /^[A-Za-z][\w:-]*/.exec(tag.slice(i));
  if (tagName) {
    out.push({ text: tagName[0], kind: "tag" });
    i += tagName[0].length;
  }

  while (i < tag.length) {
    const ch = tag[i];
    if (/\s/.test(ch)) {
      const start = i;
      while (i < tag.length && /\s/.test(tag[i])) i++;
      out.push({ text: tag.slice(start, i) });
      continue;
    }
    if (ch === '"' || ch === "'") {
      const quote = ch;
      const start = i++;
      while (i < tag.length) {
        if (tag[i] === "\\" && i + 1 < tag.length) {
          i += 2;
          continue;
        }
        if (tag[i] === quote) {
          i++;
          break;
        }
        i++;
      }
      out.push({ text: tag.slice(start, i), kind: "string" });
      continue;
    }
    if (/[=/>]/.test(ch)) {
      pushPunct(tag.startsWith("/>", i) ? 2 : 1);
      continue;
    }
    const name = /^[^\s=/>]+/.exec(tag.slice(i));
    if (name) {
      out.push({ text: name[0], kind: "attr" });
      i += name[0].length;
      continue;
    }
    out.push({ text: ch });
    i++;
  }
  return out;
}

function tsTokens(line: string): SyntaxToken[] {
  const out: SyntaxToken[] = [];
  let i = 0;
  while (i < line.length) {
    if (line.startsWith("//", i)) {
      out.push({ text: line.slice(i), kind: "comment" });
      break;
    }
    if (line.startsWith("/*", i)) {
      const end = line.indexOf("*/", i + 2);
      const next = end < 0 ? line.length : end + 2;
      out.push({ text: line.slice(i, next), kind: "comment" });
      i = next;
      continue;
    }
    const ch = line[i];
    if (ch === '"' || ch === "'" || ch === "`") {
      const quote = ch;
      const start = i++;
      while (i < line.length) {
        if (line[i] === "\\" && i + 1 < line.length) {
          i += 2;
          continue;
        }
        if (line[i] === quote) {
          i++;
          break;
        }
        i++;
      }
      out.push({ text: line.slice(start, i), kind: "string" });
      continue;
    }
    if (/\d/.test(ch)) {
      const match = /^(?:0x[\da-f]+|\d+(?:\.\d+)?)/i.exec(line.slice(i));
      if (match) {
        out.push({ text: match[0], kind: "number" });
        i += match[0].length;
        continue;
      }
    }
    if (/[A-Za-z_$]/.test(ch)) {
      const match = /^[A-Za-z_$][\w$]*/.exec(line.slice(i));
      if (match) {
        const word = match[0];
        const rest = line.slice(i + word.length);
        const nextNonSpace = rest.match(/\S/)?.[0] ?? "";
        const kind: TokenKind | undefined = tsKeywords.has(word)
          ? "keyword"
          : nextNonSpace === "("
            ? "function"
            : undefined;
        out.push({ text: word, kind });
        i += word.length;
        continue;
      }
    }
    out.push({ text: ch, kind: /[{}()[\].,:;=+\-*\/%<>!&|?]/.test(ch) ? "punct" : undefined });
    i++;
  }
  return mergePlainTokens(out);
}

function mergePlainTokens(tokens: SyntaxToken[]): SyntaxToken[] {
  const out: SyntaxToken[] = [];
  for (const token of tokens) {
    const prev = out[out.length - 1];
    if (!token.kind && prev && !prev.kind) {
      prev.text += token.text;
    } else if (token.text !== "") {
      out.push({ ...token });
    }
  }
  return out;
}
