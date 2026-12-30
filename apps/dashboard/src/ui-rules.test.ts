// @vitest-environment node
/**
 * The dashboard's copy and type rules, checked over every .svelte file and
 * every .ts file under src/lib. A failure here means a piece of text ran past
 * the word cap, unlabelled facts were chained with middle dots, src/lib built
 * a phrase outside errors and blockers, or markup used break-all or a type
 * style outside the scale. Cut the text, give each value a label or a column,
 * return structured fields, or move the explanation into Help. The limits are
 * part of the design; raise one only when the operator asks for it.
 *
 * `COPY_REPORT=1 make dashboard-test FILE=src/ui-rules.test.ts` prints the
 * words each page shows and the phrases left in src/lib; add
 * `COPY_LIST=stacks/add` or `COPY_LIST=lib/stacks` to list phrases.
 */
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { parse } from "svelte/compiler";
import ts from "typescript";
import { describe, expect, it } from "vitest";

/** The most words one piece of fixed text may have outside help. */
const MAX_WORDS = 16;
/** A piece of text this long is a phrase or a sentence, not a label. */
const PHRASE = 4;
/** A middle dot that separates two values. */
const DOT = "·";
/** Mono is for logs and the stack editor: a pre element, or one of these files. */
const MONO_FILES = /(LogViewer|CodeEditor|DiffView|FileList)\.svelte$/;
const SRC = resolve(import.meta.dirname);
const LIB = join(SRC, "lib");

/**
 * Error and blocker helpers in src/lib whose declaration names do not end in
 * Error, Problem, Blocked or Refusal. Only genuine errors and blockers belong
 * here.
 */
const LIB_ERROR_SYMBOLS = new Set([
  "lib/api/client.ts:describe",
  "lib/lsp.svelte.ts:NixLanguageServer",
]);

/**
 * Existing phrases in src/lib outside errors and blockers. This list may only
 * shrink: adding a new phrase fails, and removing one fails until its count is
 * lowered or its entry removed.
 */
const LIB_PHRASE_ALLOW: Record<string, number> = {};

/**
 * Existing break-all classes in .svelte files. This list may only shrink:
 * adding break-all anywhere fails, and removing one fails until its count is
 * lowered or its entry removed.
 */
const BREAK_ALL_ALLOW: Record<string, number> = {};

/**
 * Existing small buttons in section or page headers. This list may only
 * shrink: a header action uses .btn (and .btn-primary for the one main
 * action of the page or area), never .btn-sm.
 */
const HEADER_BTN_SM_ALLOW: Record<string, number> = {
  "lib/components/backups/RestoreStatusCard.svelte": 2,
  "lib/components/core/DeployCard.svelte": 1,
  "lib/components/host/DomainCard.svelte": 1,
  "lib/components/host/FirewallCard.svelte": 1,
  "lib/components/host/SshCard.svelte": 1,
  "lib/components/host/TailscaleCard.svelte": 2,
  "lib/components/host/VpnCard.svelte": 2,
  "lib/components/MarketplacesDialog.svelte": 1,
  "lib/components/NotificationsDialog.svelte": 1,
  "lib/components/StackEgress.svelte": 1,
  "lib/components/StackLinks.svelte": 1,
  "lib/components/storage/AppDataBox.svelte": 2,
  "lib/components/storage/SubvolumesBox.svelte": 1,
  "routes/+page.svelte": 1,
  "routes/stacks/[name]/access/+page.svelte": 1,
};

/** Existing .btn-primary.btn-sm header actions. This list may only shrink. */
const HEADER_PRIMARY_SM_ALLOW: Record<string, number> = {
  "lib/components/host/DomainCard.svelte": 1,
  "lib/components/host/VpnCard.svelte": 1,
  "lib/components/storage/AppDataBox.svelte": 1,
};

/**
 * Existing aria-pressed buttons used as pickers or toggles. This list may
 * only shrink: choose one of 2–4 values with SegmentedControl or radio
 * boxes, 5+ with a labelled select; a filter toggle is not a value chooser.
 */
const ARIA_PRESSED_ALLOW: Record<string, number> = {
  "lib/components/installer/DiskMap.svelte": 1,
  "lib/components/LogViewer.svelte": 1,
  "lib/components/Shell.svelte": 2,
  "lib/components/StackLinks.svelte": 1,
  "lib/components/StackMappings.svelte": 2,
  "routes/+page.svelte": 1,
  "routes/jobs/+page.svelte": 1,
  "routes/stacks/+page.svelte": 3,
};

/**
 * Existing hand-written settings section heading classes. This list may only
 * shrink: new sections use SettingsSection (HostCard uses it too).
 */
const SECTION_HEADING_ALLOW: Record<string, number> = {
  "lib/components/AccessChart.svelte": 1,
  "lib/components/core/ImageCard.svelte": 3,
  "lib/components/host/DomainCard.svelte": 1,
  "lib/components/host/StackKeysCard.svelte": 1,
  "lib/components/power-profile/CompareCard.svelte": 1,
  "lib/components/power-profile/IdleCard.svelte": 1,
  "lib/components/power-profile/MeterCard.svelte": 1,
  "lib/components/security/AuditReport.svelte": 2,
  "lib/components/settings/NotificationsSettings.svelte": 1,
  "lib/components/StackEgress.svelte": 1,
  "lib/components/StackGrants.svelte": 1,
  "lib/components/StackLinks.svelte": 1,
  "lib/components/StackMappings.svelte": 2,
  "routes/settings/domain/+page.svelte": 1,
  "routes/settings/proxy-rules/+page.svelte": 2,
  "routes/settings/system/+page.svelte": 3,
  "routes/settings/updates/+page.svelte": 1,
  "routes/stacks/[name]/+page.svelte": 3,
  "routes/stacks/[name]/access/+page.svelte": 1,
  "routes/stacks/[name]/settings/+page.svelte": 1,
};

/** Existing arbitrary spacing or radius utilities. This list may only shrink. */
const ARBITRARY_SPACING_ALLOW: Record<string, number> = {
  "lib/components/backups/RunStrip.svelte": 1,
  "routes/+layout.svelte": 1,
};

interface Run {
  words: number;
  text: string;
  line: number;
}
interface Scan {
  file: string;
  /** Fixed text on show, Help content left out. */
  runs: Run[];
  /** Fixed text inside a Modal in this file. */
  dialogRuns: Run[];
  /** Text built in the script: messages of which one shows at a time. Capped per piece, left out of the budgets. */
  messages: Run[];
  /** Mono outside a pre element. */
  mono: Run[];
  /** Font sizes written as arbitrary values. */
  sizes: Run[];
  /** Mid-word break classes (`break-all`) or `word-break: break-all` rules. */
  breakAll: Run[];
  /** Small buttons in a section or page header action area. */
  headerBtnSm: Run[];
  /** Primary small buttons in a header. */
  headerPrimarySm: Run[];
  /** Native buttons with aria-pressed. */
  ariaPressed: Run[];
  /** Duplicated settings section heading class strings. */
  headingClass: Run[];
  /** Arbitrary spacing or radius utilities (p-[, gap-[, mt-[, rounded-[, ...]). */
  spacing: Run[];
  /** Three or more values chained with middle dots, or a join of any length. */
  dotChains: Run[];
  details: number[];
  imports: string[];
}

interface LibPhrase extends Run {
  file: string;
  symbol: string;
  errorOrBlocker: boolean;
}

type Node = { type?: string; start?: number; [k: string]: unknown };

function files(dir: string, match: (name: string) => boolean): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) return files(p, match);
    return match(e.name) ? [p] : [];
  });
}

const svelteFiles = (dir: string) => files(dir, (n) => n.endsWith(".svelte") && !n.endsWith(".test.svelte"));
const libTsFiles = (dir: string) => files(dir, (n) => n.endsWith(".ts") && !n.endsWith(".test.ts") && !n.endsWith(".gen.ts"));
const cssFiles = (dir: string) => files(dir, (n) => n.endsWith(".css"));

const tokens = (s: string) => s.split(/\s+/).filter((t) => /[A-Za-z]/.test(t));
/** Prose, as opposed to a class list, a key or a format: mostly plain words. */
function prose(s: string): boolean {
  const t = tokens(s);
  if (t.length < 3) return false;
  return t.filter((w) => /^[("']?[A-Za-z][A-Za-z'’]*[)"'.,:;!?…]*$/.test(w)).length / t.length >= 0.7;
}

/** String literals in an expression or a script, joined per literal. */
function literals(node: unknown, out: { text: string; start: number }[]) {
  if (!node || typeof node !== "object") return;
  if (Array.isArray(node)) return node.forEach((n) => literals(n, out));
  const n = node as Node;
  if (n.type === "ImportDeclaration" || n.type === "TSTypeAnnotation" || n.type === "TSInterfaceDeclaration" || n.type === "TSTypeAliasDeclaration") return;
  if (n.type === "Literal" && typeof n.value === "string") out.push({ text: n.value, start: n.start ?? 0 });
  else if (n.type === "TemplateLiteral") {
    const quasis = (n.quasis as { value: { cooked: string } }[]).map((q) => q.value.cooked).join(" x ");
    out.push({ text: quasis, start: n.start ?? 0 });
    literals(n.expressions, out);
  } else for (const [k, v] of Object.entries(n)) if (k !== "loc" && k !== "leadingComments" && k !== "trailingComments") literals(v, out);
}

const HEADING_CLASS = "text-base font-semibold tracking-tight md:text-lg";
const ARBITRARY_SPACING =
  /(?:^|[\s:])(!?-?(?:p|px|py|pt|pb|pl|pr|m|mx|my|mt|mb|ml|mr|gap|gap-x|gap-y|space-x|space-y|rounded(?:-(?:t|r|b|l|s|e|tl|tr|br|bl|ss|se|ee|es))?)-\[[^\]]+\])/g;

/** Whether an element has a heading within a few levels; used to spot headers. */
function containsWithin(n: Node, want: (n: Node) => boolean, depth: number): boolean {
  if (!n || typeof n !== "object" || depth < 0) return false;
  if (want(n)) return true;
  if (n.type !== "RegularElement" && n.type !== "Component" && n.type !== "SvelteElement" && n.type !== "Fragment" && n.type !== "IfBlock" && n.type !== "EachBlock") return false;
  for (const [k, v] of Object.entries(n)) {
    if (k === "attributes" || k === "metadata" || k === "expression" || k === "test" || k === "context") continue;
    if (Array.isArray(v)) {
      if (v.some((c) => containsWithin(c as Node, want, depth - 1))) return true;
    } else if (v && typeof v === "object" && "type" in v && containsWithin(v as Node, want, depth - 1)) return true;
  }
  return false;
}
const isHeading = (n: Node) => n.type === "RegularElement" && (n.name === "h1" || n.name === "h2" || n.name === "h3");
const isButton = (n: Node) => n.type === "RegularElement" && (n.name === "button" || n.name === "a");

function scanSvelteSource(path: string, source: string, relFile = relative(SRC, path)): Scan {
  const ast = parse(source, { modern: true }) as unknown as { fragment: Node; instance?: { content: Node }; module?: { content: Node }; css?: { start?: number; end?: number } };
  const line = (pos: number) => source.slice(0, pos).split("\n").length;
  const s: Scan = {
    file: relFile,
    runs: [],
    dialogRuns: [],
    messages: [],
    mono: [],
    sizes: [],
    breakAll: [],
    headerBtnSm: [],
    headerPrimarySm: [],
    ariaPressed: [],
    headingClass: [],
    spacing: [],
    dotChains: [],
    details: [],
    imports: [],
  };

  for (const m of source.matchAll(/from\s+"([^"]+\.svelte)"/g)) {
    const spec = m[1]!;
    s.imports.push(spec.startsWith("#lib/") ? join(SRC, "lib", spec.slice(5)) : resolve(dirname(path), spec));
  }

  if (ast.css && typeof ast.css.start === "number" && typeof ast.css.end === "number") {
    const cssText = source.slice(ast.css.start, ast.css.end);
    for (const m of cssText.matchAll(/word-break\s*:\s*break-all/g)) {
      s.breakAll.push({ words: 0, text: m[0], line: line(ast.css.start + (m.index ?? 0)) });
    }
  }

  interface Ctx {
    help: boolean;
    dialog: boolean;
    headerDepth: number;
  }
  const add = (text: string, start: number, ctx: Ctx) => {
    const words = tokens(text).length;
    if (!words) return;
    const run = { words, text: text.trim().replace(/\s+/g, " "), line: line(start) };
    if (ctx.help) return;
    (ctx.dialog ? s.dialogRuns : s.runs).push(run);
  };

  const classOf = (n: Node, record = false): string => {
    const attrs = (n.attributes as Node[] | undefined) ?? [];
    const out: { text: string; start: number }[] = [];
    for (const a of attrs) {
      if (a.type !== "Attribute" || a.name !== "class") continue;
      const v = a.value;
      for (const part of Array.isArray(v) ? (v as Node[]) : v && typeof v === "object" ? [v as Node] : []) {
        if (part.type === "Text") out.push({ text: String(part.data), start: part.start ?? 0 });
        else literals(part.expression, out);
      }
    }
    if (record) {
      for (const o of out) {
        for (const m of o.text.matchAll(/text-\[[^\]]+\]/g)) s.sizes.push({ words: 0, text: m[0], line: line(o.start) });
        for (const m of o.text.matchAll(/(?:^|[\s:!])(break-all)(?=\s|$)/g)) s.breakAll.push({ words: 0, text: m[1]!, line: line(o.start) });
        for (const m of o.text.matchAll(ARBITRARY_SPACING)) s.spacing.push({ words: 0, text: m[1]!, line: line(o.start) });
      }
    }
    return out.map((o) => o.text).join(" ");
  };

  const walk = (n: Node, ctx: Ctx) => {
    if (!n || typeof n !== "object") return;
    switch (n.type) {
      case "Text":
        return add(String(n.data), n.start ?? 0, ctx);
      case "ExpressionTag": {
        const out: { text: string; start: number }[] = [];
        literals(n.expression, out);
        for (const o of out) if (prose(o.text)) add(o.text, o.start, ctx);
        return;
      }
      case "SvelteHead":
      case "Comment":
        return;
    }
    let next = ctx;
    let headerDepth = ctx.headerDepth > 0 ? ctx.headerDepth - 1 : 0;
    // A snippet named help... is help text: a fold's help, or what a label unfolds.
    // headerActions snippets and SettingsHead blocks are header action areas.
    if (n.type === "SnippetBlock") {
      const name = String((n.expression as Node | undefined)?.name);
      if (name.startsWith("help")) next = { ...next, help: true };
      if (name === "headerActions" || name === "actions") headerDepth = Math.max(headerDepth, 10);
    }
    if (n.type === "RegularElement" || n.type === "Component" || n.type === "SvelteElement") {
      const cls = classOf(n, true);
      if (
        ["text-base", "font-semibold", "tracking-tight", "md:text-lg"].every((token) => cls.split(/\s+/).includes(token))
      ) {
        s.headingClass.push({ words: 0, text: HEADING_CLASS, line: line(n.start ?? 0) });
      }
      if (n.name === "details") s.details.push(line(n.start ?? 0));
      if (n.name === "option") return;
      if (n.name === "Help") next = { ...next, help: true };
      if (typeof n.name === "string" && /(^Modal$|Dialog)/.test(n.name)) next = { ...next, dialog: true };
      if (/(^|\s)font-mono(\s|$)/.test(cls) && n.name !== "pre") s.mono.push({ words: 0, text: `<${String(n.name)}>`, line: line(n.start ?? 0) });
      if (n.type === "Component" && n.name === "SettingsHead") headerDepth = Math.max(headerDepth, 10);
      if (
        n.type === "RegularElement" &&
        (n.name === "div" || n.name === "header") &&
        /\bflex\b/.test(cls) &&
        containsWithin(n, isHeading, 4) &&
        containsWithin(n, isButton, 6)
      ) {
        headerDepth = Math.max(headerDepth, 10);
      }
      if ((n.name === "button" || n.name === "a") && ctx.headerDepth > 0 && /\bbtn-sm\b/.test(cls)) {
        const run = { words: 0, text: `<${String(n.name)} class="${cls.trim().replace(/\s+/g, " ")}">`, line: line(n.start ?? 0) };
        s.headerBtnSm.push(run);
        if (/\bbtn-primary\b/.test(cls)) s.headerPrimarySm.push(run);
      }
      if (n.name === "button" || n.type === "SvelteElement") {
        const pressed = ((n.attributes as Node[] | undefined) ?? []).some((a) => a.type === "Attribute" && a.name === "aria-pressed");
        if (pressed) s.ariaPressed.push({ words: 0, text: "<button aria-pressed>", line: line(n.start ?? 0) });
      }
      for (const a of (n.attributes as Node[] | undefined) ?? []) {
        if (a.type !== "Attribute" || (a.name !== "description" && a.name !== "title") || n.type !== "Component") continue;
        const v = a.value;
        const parts = Array.isArray(v) ? (v as Node[]) : v && typeof v === "object" ? [v as Node] : [];
        const text = parts.map((p) => (p.type === "Text" ? String(p.data) : " x ")).join("");
        if (a.name === "description") add(text, a.start ?? 0, next);
      }
    }
    next = { ...next, headerDepth };
    for (const [k, v] of Object.entries(n)) {
      if (k === "attributes" || k === "expression" || k === "test" || k === "context" || k === "key") continue;
      if (Array.isArray(v)) v.forEach((c) => walk(c as Node, next));
      else if (v && typeof v === "object" && "type" in v) walk(v as Node, next);
    }
  };
  walk(ast.fragment, { help: false, dialog: false, headerDepth: 0 });

  // Middle dots that separate values among one element's children. Blocks
  // ({#if}, {#each}) are transparent; a child element whose only text is a
  // dot counts as a separator; a dot inside {#each} chains any number.
  const dotsOf = (out: { text: string; start: number }[]) => out.reduce((n, o) => n + o.text.split(DOT).length - 1, 0);
  const textOnly = (n: Node): string => {
    const nodes = ((n.fragment as Node | undefined)?.nodes as Node[] | undefined) ?? [];
    return nodes.map((c) => (c.type === "Text" ? String(c.data) : c.type === "ExpressionTag" ? "x" : "x")).join("");
  };
  const separators = (nodes: Node[], inEach: boolean): number => {
    let count = 0;
    for (const c of nodes) {
      if (c.type === "Text") count += String(c.data).split(DOT).length - 1;
      else if (c.type === "ExpressionTag") {
        const out: { text: string; start: number }[] = [];
        literals(c.expression, out);
        count += dotsOf(out);
      } else if (c.type === "RegularElement" && textOnly(c).trim() === DOT) count += 1;
      else if (c.type === "IfBlock" || c.type === "KeyBlock" || c.type === "AwaitBlock") {
        // Alternatives show one at a time: count the branch with the most.
        const branches = [c.consequent, c.alternate, c.fragment, c.pending, c.then, c.catch].filter(Boolean) as Node[];
        count += Math.max(0, ...branches.map((b) => separators((b.nodes as Node[]) ?? [], inEach)));
      } else if (c.type === "EachBlock") {
        const inner = separators(((c.body as Node).nodes as Node[]) ?? [], true);
        if (inner) count += 2;
      }
    }
    return count;
  };
  const chains = (n: Node) => {
    if (!n || typeof n !== "object" || n.type === "SvelteHead") return;
    if (n.type === "Fragment" && Array.isArray(n.nodes) && separators(n.nodes as Node[], false) >= 2) {
      const first = (n.nodes as Node[]).find((c) => c.type !== "Text" || String(c.data).trim()) ?? (n.nodes as Node[])[0];
      const startPos = first?.start ?? 0;
      s.dotChains.push({ words: 0, text: source.slice(startPos, startPos + 90).replace(/\s+/g, " "), line: line(startPos) });
    }
    for (const [k, v] of Object.entries(n)) {
      if (k === "attributes" || k === "expression" || k === "metadata") continue;
      if (Array.isArray(v)) v.forEach((c) => chains(c as Node));
      else if (v && typeof v === "object" && "type" in v) chains(v as Node);
    }
  };
  chains(ast.fragment);
  for (const m of source.matchAll(/\.join\(\s*["'`]\s*·\s*["'`]\s*\)/g)) s.dotChains.push({ words: 0, text: m[0], line: line(m.index ?? 0) });

  for (const script of [ast.instance, ast.module]) {
    if (!script) continue;
    const out: { text: string; start: number }[] = [];
    literals(script.content, out);
    for (const o of out) if (prose(o.text)) s.messages.push({ words: tokens(o.text).length, text: o.text.trim().replace(/\s+/g, " "), line: line(o.start) });
  }
  return s;
}

const scan = (path: string) => scanSvelteSource(path, readFileSync(path, "utf8"));

const ERROR_DECL_NAME = /(?:Error|Problem|Blocked|Refusal|REFUSED)$|^refusal$/;
const SELECTOR_CALL = new Set(["querySelector", "querySelectorAll", "closest", "matches"]);
const CSS_FONT_STACK = /,\s*(?:ui-monospace|monospace|sans-serif|serif|system-ui)\b/;
const UNIT_QUASI = /^[\s,.:/·–-]*((?:ms|min|sec|hr|hrs|B|KB|MB|GB|TB|W|Hz|MHz|GHz|[smhd%])[\s,.:/·–-]*)*$/;

function topDeclName(sf: ts.SourceFile, node: ts.Node): string {
  let cur: ts.Node | undefined = node;
  let varDecl: ts.VariableDeclaration | undefined;
  let top: ts.Node | undefined;
  while (cur && cur !== sf) {
    if (ts.isVariableDeclaration(cur) && ts.isIdentifier(cur.name)) varDecl = cur;
    if (cur.parent === sf) {
      top = cur;
      break;
    }
    cur = cur.parent;
  }
  if (!top) return "<top>";
  if (ts.isFunctionDeclaration(top) && top.name) return top.name.text;
  if (ts.isClassDeclaration(top) && top.name) return top.name.text;
  if (ts.isVariableStatement(top)) {
    if (varDecl && ts.isIdentifier(varDecl.name)) return varDecl.name.text;
    const first = top.declarationList.declarations[0];
    if (first && ts.isIdentifier(first.name)) return first.name.text;
  }
  if (ts.isExportAssignment(top)) return "default";
  return "<top>";
}

function isErrorOrBlocker(relFile: string, declName: string, node: ts.Node): boolean {
  if (ERROR_DECL_NAME.test(declName) || LIB_ERROR_SYMBOLS.has(`${relFile}:${declName}`)) return true;
  let cur: ts.Node | undefined = node.parent;
  while (cur) {
    if (ts.isThrowStatement(cur)) return true;
    if (ts.isNewExpression(cur) && ts.isIdentifier(cur.expression) && cur.expression.text.endsWith("Error")) return true;
    if (
      ts.isBinaryExpression(cur) &&
      cur.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      ts.isPropertyAccessExpression(cur.left) &&
      cur.left.name.text === "error"
    ) {
      return true;
    }
    if (ts.isFunctionLike(cur) || ts.isClassLike(cur)) break;
    cur = cur.parent;
  }
  return false;
}

function isSelectorArg(node: ts.Node): boolean {
  const p = node.parent;
  return (
    !!p &&
    ts.isCallExpression(p) &&
    ts.isPropertyAccessExpression(p.expression) &&
    SELECTOR_CALL.has(p.expression.name.text) &&
    p.arguments.includes(node as ts.Expression)
  );
}

function flattenPlus(node: ts.BinaryExpression): ts.Expression[] {
  const left = ts.isBinaryExpression(node.left) && node.left.operatorToken.kind === ts.SyntaxKind.PlusToken ? flattenPlus(node.left) : [node.left];
  const right = ts.isBinaryExpression(node.right) && node.right.operatorToken.kind === ts.SyntaxKind.PlusToken ? flattenPlus(node.right) : [node.right];
  return [...left, ...right];
}

function scanLibSource(relFile: string, source: string): LibPhrase[] {
  const sf = ts.createSourceFile(relFile, source, ts.ScriptTarget.Latest, true);
  const out: LibPhrase[] = [];
  const handled = new Set<ts.Node>();

  const record = (node: ts.Node, text: string) => {
    const words = tokens(text).length;
    if (words < PHRASE || !prose(text)) return;
    if (CSS_FONT_STACK.test(text) || isSelectorArg(node)) return;
    const decl = topDeclName(sf, node);
    const { line } = sf.getLineAndCharacterOfPosition(node.getStart(sf));
    out.push({
      file: relFile,
      symbol: `${relFile}:${decl}`,
      errorOrBlocker: isErrorOrBlocker(relFile, decl, node),
      words,
      text: text.trim().replace(/\s+/g, " "),
      line: line + 1,
    });
  };

  const visit = (node: ts.Node) => {
    if (
      ts.isImportDeclaration(node) ||
      ts.isExportDeclaration(node) ||
      ts.isInterfaceDeclaration(node) ||
      ts.isTypeAliasDeclaration(node) ||
      ts.isTypeNode(node)
    ) {
      return;
    }

    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.PlusToken &&
      !(ts.isBinaryExpression(node.parent) && node.parent.operatorToken.kind === ts.SyntaxKind.PlusToken)
    ) {
      const parts = flattenPlus(node);
      const lits = parts.filter((p) => ts.isStringLiteral(p) || ts.isNoSubstitutionTemplateLiteral(p));
      if (lits.length > 0) {
        const joined = parts.map((p) => (ts.isStringLiteral(p) || ts.isNoSubstitutionTemplateLiteral(p) ? p.text : "x")).join("");
        const litWords = tokens(lits.map((p) => p.text).join(" ")).length;
        if (litWords >= 1 && !lits.every((p) => UNIT_QUASI.test(p.text))) {
          record(node, joined);
        }
        for (const p of lits) handled.add(p);
      }
    } else if (!handled.has(node) && (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node))) {
      record(node, node.text);
    } else if (ts.isTemplateExpression(node)) {
      const quasis = [node.head.text, ...node.templateSpans.map((sp) => sp.literal.text)];
      const litWords = tokens(quasis.join(" ")).length;
      if (litWords >= 1 && !quasis.every((q) => UNIT_QUASI.test(q))) {
        record(node, quasis.join("x"));
      }
    }

    ts.forEachChild(node, visit);
  };
  visit(sf);
  return out;
}

function diffAllowList(actual: Map<string, number>, allowed: Record<string, number>): { extra: string[]; stale: string[] } {
  const extra: string[] = [];
  const stale: string[] = [];
  for (const [key, count] of [...actual.entries()].sort(([a], [b]) => a.localeCompare(b))) {
    const limit = allowed[key] ?? 0;
    if (count > limit) extra.push(`${key}: ${count} (allowed ${limit})`);
  }
  for (const [key, limit] of Object.entries(allowed).sort(([a], [b]) => a.localeCompare(b))) {
    const count = actual.get(key) ?? 0;
    if (count < limit) stale.push(`${key}: ${count} (allow list has ${limit})`);
  }
  return { extra, stale };
}

const scans = new Map(svelteFiles(SRC).map((f) => [f, scan(f)]));
const all = scans;
const libPhrases = libTsFiles(LIB).flatMap((f) => scanLibSource(relative(SRC, f), readFileSync(f, "utf8")));
const nonErrorLibPhrases = libPhrases.filter((p) => !p.errorOrBlocker);
const cssBreakAll = cssFiles(SRC).flatMap((f) => {
  const src = readFileSync(f, "utf8");
  const rel = relative(SRC, f);
  return [...src.matchAll(/word-break\s*:\s*break-all/g)].map((m) => `${rel}:${src.slice(0, m.index ?? 0).split("\n").length} ${m[0]}`);
});

const sum = (runs: Run[]) => runs.reduce((n, r) => n + (r.words >= PHRASE ? r.words : 0), 0);
const isDialog = (f: string) => /(Dialog|Form)\.svelte$/.test(f);

/** A page's own files: the route and the components it shows inline, dialogs and forms left out. */
function closure(route: string): string[] {
  const seen = new Set<string>();
  const visit = (f: string) => {
    if (seen.has(f) || !scans.has(f)) return;
    seen.add(f);
    for (const i of scans.get(f)!.imports) if (!isDialog(i) && !/\/(Shell|Modal)\.svelte$/.test(i)) visit(i);
  };
  visit(route);
  return [...seen];
}

const routes = [...scans.keys()].filter((f) => f.endsWith("+page.svelte"));
const at = (s: Scan, r: Run) => `${s.file}:${r.line} (${r.words} words) ${r.text.slice(0, 90)}`;
const atLib = (p: LibPhrase) => `${p.symbol}:${p.line} (${p.words} words) ${p.text.slice(0, 90)}`;

function countBy<T>(items: T[], keyOf: (item: T) => string): Map<string, number> {
  const counts = new Map<string, number>();
  for (const item of items) {
    const k = keyOf(item);
    counts.set(k, (counts.get(k) ?? 0) + 1);
  }
  return counts;
}

describe("copy and type rules", () => {
  const libCounts = countBy(nonErrorLibPhrases, (p) => p.symbol);
  const breakAllCounts = countBy(
    [...scans.values()].flatMap((s) => s.breakAll.map((r) => ({ file: s.file, r }))),
    (x) => x.file,
  );

  if (process.env.COPY_REPORT) {
    const rows = routes.map((r) => ({ page: relative(SRC, r), words: sum(closure(r).flatMap((f) => scans.get(f)!.runs)) }));
    for (const [f, s] of scans) if (isDialog(f) || s.dialogRuns.length) rows.push({ page: `dialog ${s.file}`, words: sum([...s.dialogRuns, ...(isDialog(f) ? s.runs : [])]) });
    console.table(rows.sort((a, b) => b.words - a.words));
    console.log("total words on show", sum([...scans.values()].flatMap((s) => [...s.runs, ...s.dialogRuns])));
    const libRows = [...libCounts.entries()]
      .map(([symbol, phrases]) => ({ symbol, phrases }))
      .sort((a, b) => b.phrases - a.phrases || a.symbol.localeCompare(b.symbol));
    if (libRows.length) console.table(libRows);
    else console.log("src/lib phrases outside errors and blockers: 0");
  }

  // COPY_LIST=<part of a route's or lib file's path> prints every matching phrase.
  if (process.env.COPY_LIST) {
    for (const r of routes.filter((r) => r.includes(process.env.COPY_LIST!)))
      for (const f of closure(r)) for (const run of all.get(f)!.runs.filter((x) => x.words >= PHRASE)) console.log(at(all.get(f)!, run));
    for (const p of nonErrorLibPhrases.filter((p) => p.file.includes(process.env.COPY_LIST!))) console.log(atLib(p));
  }

  it(`no fixed text runs past ${MAX_WORDS} words outside help`, () => {
    const longSvelte = [...scans.values()].flatMap((s) => [...s.runs, ...s.dialogRuns, ...s.messages].filter((r) => r.words > MAX_WORDS).map((r) => at(s, r)));
    const longLibErrors = libPhrases.filter((p) => p.errorOrBlocker && p.words > MAX_WORDS).map(atLib);
    expect([...longSvelte, ...longLibErrors], "shorten these, or move the explanation into Help").toEqual([]);
  });

  it("no chain of three or more values joined by middle dots", () => {
    const found = [...scans.values()].flatMap((s) => s.dotChains.map((r) => `${s.file}:${r.line} ${r.text}`));
    const libJoins = libTsFiles(LIB).flatMap((f) => {
      const src = readFileSync(f, "utf8");
      return [...src.matchAll(/\.join\(\s*["'`]\s*·\s*["'`]\s*\)/g)].map((m) => `${relative(SRC, f)}:${src.slice(0, m.index ?? 0).split("\n").length} ${m[0]}`);
    });
    expect([...found, ...libJoins], "give each value a label or a column; a dot joins only a pair that reads without labels").toEqual([]);
  });

  it("src/lib does not build phrases outside errors and blockers", () => {
    const { extra, stale } = diffAllowList(libCounts, LIB_PHRASE_ALLOW);
    const extraDetails = extra.flatMap((entry) => {
      const sym = entry.slice(0, entry.indexOf(": "));
      return [entry, ...nonErrorLibPhrases.filter((p) => p.symbol === sym).map((p) => `  ${atLib(p)}`)];
    });
    expect(extraDetails, "return fields, codes or enums from src/lib and put labels in the component").toEqual([]);
    expect(stale, "lower or remove fixed entries from LIB_PHRASE_ALLOW so the allow list only shrinks").toEqual([]);
    const errorSymbolsSeen = new Set(libPhrases.filter((p) => p.errorOrBlocker).map((p) => p.symbol));
    const staleErrors = [...LIB_ERROR_SYMBOLS].filter((sym) => !errorSymbolsSeen.has(sym));
    expect(staleErrors, "remove unused entries from LIB_ERROR_SYMBOLS").toEqual([]);
  });

  it("no mid-word breaks (break-all)", () => {
    expect(cssBreakAll, "do not use word-break: break-all in CSS").toEqual([]);
    const { extra, stale } = diffAllowList(breakAllCounts, BREAK_ALL_ALLOW);
    const extraDetails = extra.flatMap((entry) => {
      const file = entry.slice(0, entry.indexOf(": "));
      const s = [...scans.values()].find((x) => x.file === file);
      return [entry, ...(s ? s.breakAll.map((r) => `  ${s.file}:${r.line} ${r.text}`) : [])];
    });
    expect(extraDetails, "truncate long tokens with a title or wrap on separators instead of break-all").toEqual([]);
    expect(stale, "lower or remove fixed entries from BREAK_ALL_ALLOW so the allow list only shrinks").toEqual([]);
  });

  it("font sizes come from the scale, not arbitrary values", () => {
    const found = [...scans.values()].flatMap((s) => s.sizes.map((r) => `${s.file}:${r.line} ${r.text}`));
    expect(found, "use the body size, text-xs or .label").toEqual([]);
  });

  it("mono is for logs and the stack editor only", () => {
    const found = [...scans.values()].filter((s) => !MONO_FILES.test(s.file)).flatMap((s) => s.mono.map((r) => `${s.file}:${r.line} ${r.text}`));
    expect(found, "set values in the body font; mono belongs on a pre element").toEqual([]);
  });

  it("things fold with Disclosure, not a raw details element", () => {
    const found = [...scans.values()].filter((s) => !s.file.endsWith("Disclosure.svelte")).flatMap((s) => s.details.map((l) => `${s.file}:${l}`));
    expect(found).toEqual([]);
  });
});

describe("copy rule scanner", () => {
  it("catches phrases built in src/lib and allows errors, blockers and unit formats", () => {
    const sample = `
      export function grantLine(name: string, port: number) {
        return \`the value of \${name} on host port \${port}\`;
      }
      export function joinedLine(name: string, port: number) {
        return "published as " + name + " on port " + port;
      }
      export function plainSentence() {
        return "This stack runs on the host network.";
      }
      export function shortLabel(n: number) {
        return \`\${n} routes\`;
      }
      export function duration(m: number, s: number) {
        return \`\${m} min \${s} s\`;
      }
      export function nameProblem(v: string) {
        return v ? "" : "Enter a valid stack name.";
      }
      export function removeBlocked() {
        return "It is the pool's only disk.";
      }
      export function fail() {
        throw new Error("The daemon closed the stream early.");
      }
      export class Runner {
        error = "";
        run() {
          this.error = "The answer stopped before it finished.";
        }
      }
      export function strip(doc: Document) {
        doc.querySelectorAll("script, style, iframe, object, embed, link, meta, form");
      }
    `;
    const found = scanLibSource("lib/sample.ts", sample);
    expect(found.filter((p) => !p.errorOrBlocker).map((p) => p.symbol)).toEqual([
      "lib/sample.ts:grantLine",
      "lib/sample.ts:joinedLine",
      "lib/sample.ts:plainSentence",
    ]);
    expect(found.filter((p) => p.errorOrBlocker).map((p) => p.symbol)).toEqual([
      "lib/sample.ts:nameProblem",
      "lib/sample.ts:removeBlocked",
      "lib/sample.ts:fail",
      "lib/sample.ts:Runner",
    ]);
  });

  it("catches break-all classes and CSS rules in svelte files", () => {
    const sample = `
      <span class="min-w-0 break-all">x</span>
      <Help label="x" class="sm:break-all">help</Help>
      <span class="break-words">ok</span>
      <style>.x { word-break: break-all; }</style>
    `;
    const s = scanSvelteSource("/tmp/Sample.svelte", sample, "Sample.svelte");
    expect(s.breakAll.map((r) => r.text)).toEqual(["word-break: break-all", "break-all", "break-all"]);
  });

  it("catches chains of three or more values joined by middle dots", () => {
    const sample = `
      <p>{name} · {version} · {built}</p>
      <p>{a}{#if b}<span aria-hidden="true">·</span>{b}{/if}{#if c}{" · "}{c}{/if}</p>
      <p>{#each xs as x}<span>{x}</span> · {/each}</p>
      <p>{used} · {share}</p>
      <p>{#if a}{x} · {y}{:else}{z} · {w}{/if}</p>
      <span>{[a, b].join(" · ")}</span>
    `;
    const s = scanSvelteSource("/tmp/Sample.svelte", sample, "Sample.svelte");
    expect(s.dotChains.map((r) => r.line)).toEqual([2, 3, 4, 7]);
  });

  it("allow list diff catches both new violations and stale entries", () => {
    const actual = new Map([
      ["a", 2],
      ["b", 1],
    ]);
    expect(diffAllowList(actual, { a: 1, b: 2, c: 1 })).toEqual({
      extra: ["a: 2 (allowed 1)"],
      stale: ["b: 1 (allow list has 2)", "c: 0 (allow list has 1)"],
    });
  });
});

function tokenBlock(css: string, selector: ":root" | ".dark"): Record<string, string> {
  const escaped = selector.replace(".", "\\.");
  const m = css.match(new RegExp(`(?:^|\\n)${escaped}\\s*\\{([^}]*)\\}`));
  if (!m) throw new Error(`missing ${selector} block in app.css`);
  const out: Record<string, string> = {};
  for (const t of m[1]!.matchAll(/--([a-z0-9-]+)\s*:\s*([^;]+);/g)) out[t[1]!] = t[2]!.trim().toLowerCase();
  return out;
}

describe("design rules", () => {
  const runsBy = (pick: (s: Scan) => Run[]) =>
    countBy(
      [...scans.values()].flatMap((s) => pick(s).map((r) => ({ file: s.file, r }))),
      (x) => x.file,
    );
  const detailsBy = (rows: { file: string; r: Run }[], counts: Map<string, number>, allowed: Record<string, number>) =>
    diffAllowList(counts, allowed).extra.flatMap((entry) => {
      const file = entry.slice(0, entry.indexOf(": "));
      return [entry, ...rows.filter((r) => r.file === file).map(({ file: f, r }) => `  ${f}:${r.line} ${r.text}`)];
    });
  const headerButtons = [...scans.values()].flatMap((s) => s.headerBtnSm.map((r) => ({ file: s.file, r })));
  const headerPrimary = [...scans.values()].flatMap((s) => s.headerPrimarySm.map((r) => ({ file: s.file, r })));
  const pressed = [...scans.values()].flatMap((s) => s.ariaPressed.map((r) => ({ file: s.file, r })));
  const headingOwner = (file: string) =>
    file === "lib/components/settings/SettingsSection.svelte" || file === "lib/components/host/HostCard.svelte";
  const headings = [...scans.values()]
    .filter((s) => !headingOwner(s.file))
    .flatMap((s) => s.headingClass.map((r) => ({ file: s.file, r })));
  const spacing = [...scans.values()].flatMap((s) => s.spacing.map((r) => ({ file: s.file, r })));

  it("no .btn-sm in a section or page header action area", () => {
    const counts = runsBy((s) => s.headerBtnSm);
    const { extra, stale } = diffAllowList(counts, HEADER_BTN_SM_ALLOW);
    expect(detailsBy(headerButtons, counts, HEADER_BTN_SM_ALLOW), "header actions use .btn; .btn-sm is for inline or row actions").toEqual([]);
    expect(stale, "lower or remove fixed entries from HEADER_BTN_SM_ALLOW so the allow list only shrinks").toEqual([]);
  });

  it("no .btn-primary.btn-sm in a header", () => {
    const counts = runsBy((s) => s.headerPrimarySm);
    const { extra, stale } = diffAllowList(counts, HEADER_PRIMARY_SM_ALLOW);
    expect(detailsBy(headerPrimary, counts, HEADER_PRIMARY_SM_ALLOW), "a header's default action uses .btn (or one .btn-primary for the area)").toEqual([]);
    expect(stale, "lower or remove fixed entries from HEADER_PRIMARY_SM_ALLOW so the allow list only shrinks").toEqual([]);
  });

  it("no new aria-pressed button pickers", () => {
    const counts = runsBy((s) => s.ariaPressed);
    const { extra, stale } = diffAllowList(counts, ARIA_PRESSED_ALLOW);
    expect(detailsBy(pressed, counts, ARIA_PRESSED_ALLOW), "choose a value with SegmentedControl, radio boxes or a labelled select; keep intentional filter toggles in the allow list").toEqual([]);
    expect(stale, "lower or remove fixed entries from ARIA_PRESSED_ALLOW so the allow list only shrinks").toEqual([]);
  });

  it("settings section headings use SettingsSection", () => {
    const counts = countBy(headings, (x) => x.file);
    const { extra, stale } = diffAllowList(counts, SECTION_HEADING_ALLOW);
    expect(detailsBy(headings, counts, SECTION_HEADING_ALLOW), "render the section through SettingsSection instead of copying its heading classes").toEqual([]);
    expect(stale, "lower or remove fixed entries from SECTION_HEADING_ALLOW so the allow list only shrinks").toEqual([]);
  });

  it("spacing and radius come from the scale, not arbitrary values", () => {
    const counts = runsBy((s) => s.spacing);
    const { extra, stale } = diffAllowList(counts, ARBITRARY_SPACING_ALLOW);
    expect(detailsBy(spacing, counts, ARBITRARY_SPACING_ALLOW), "use the spacing and radius scale instead of p-[...], gap-[...], mt-[...] or rounded-[...]").toEqual([]);
    expect(stale, "lower or remove fixed entries from ARBITRARY_SPACING_ALLOW so the allow list only shrinks").toEqual([]);
  });

  it("design.json matches the current font and color tokens", () => {
    const css = readFileSync(join(SRC, "app.css"), "utf8");
    const design = JSON.parse(readFileSync(join(SRC, "..", ".impeccable", "design.json"), "utf8")) as {
      extensions?: { colorMeta?: Record<string, { canonical?: string; dark?: string }> };
    };
    const light = tokenBlock(css, ":root");
    const dark = tokenBlock(css, ".dark");
    const colorMeta = design.extensions?.colorMeta ?? {};
    const problems: string[] = [];
    if (!/--font-sans:\s*"Inter Variable"/.test(css)) problems.push("app.css --font-sans is not Inter Variable");
    const text = JSON.stringify(design);
    if (!text.includes("Inter Variable")) problems.push("design.json does not name Inter Variable");
    if (/Archivo/.test(text)) problems.push("design.json still names Archivo");
    for (const name of ["accent", "accent-soft", "bg", "surface"]) {
      if (!colorMeta[name]) problems.push(`design.json colorMeta is missing ${name}`);
    }
    for (const name of new Set([...Object.keys(light), ...Object.keys(dark)])) {
      if (!colorMeta[name]) problems.push(`design.json colorMeta is missing token ${name}`);
    }
    for (const [name, color] of Object.entries(colorMeta)) {
      if (light[name] && (color.canonical ?? "").toLowerCase() !== light[name]) {
        problems.push(`colorMeta.${name}.canonical is ${color.canonical}, app.css has ${light[name]}`);
      }
      if (dark[name] && (color.dark ?? "").toLowerCase() !== dark[name]) {
        problems.push(`colorMeta.${name}.dark is ${color.dark}, app.css has ${dark[name]}`);
      }
    }
    expect(problems, "regenerate apps/dashboard/.impeccable/design.json from app.css and knowledge/DESIGN.md").toEqual([]);
  });
});

describe("design rule scanner", () => {
  it("spots header buttons, aria-pressed pickers, copied heading classes and arbitrary spacing", () => {
    const sample = `
      <div class="flex justify-between">
        <h2 class="text-base font-semibold tracking-tight md:text-lg">Title</h2>
        <button type="button" class="btn btn-primary btn-sm">Add</button>
      </div>
      <div class="p-[13px] gap-[3px] rounded-[4px]">
        <button type="button" class="btn" aria-pressed={on}>Pick</button>
      </div>
    `;
    const s = scanSvelteSource("/tmp/Sample.svelte", sample, "Sample.svelte");
    expect(s.headerBtnSm.length).toBe(1);
    expect(s.headerPrimarySm.length).toBe(1);
    expect(s.ariaPressed.length).toBe(1);
    expect(s.headingClass.length).toBe(1);
    expect(s.spacing.map((r) => r.text)).toEqual(expect.arrayContaining(["p-[13px]", "gap-[3px]", "rounded-[4px]"]));
  });
});
