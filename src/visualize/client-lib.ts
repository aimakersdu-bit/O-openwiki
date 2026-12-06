import type { WikiGraph } from "./graph-types.js";

/**
 * The minimal node shape the search/type filter needs. Both the raw wiki nodes
 * from /api/graph and the force-graph render objects satisfy it structurally.
 */
export interface FilterableNode {
  /**
   * Stable page id (path relative to the wiki root, without .md).
   */
  id: string;

  /**
   * Display title.
   */
  title: string;

  /**
   * Page kind, matched against the active type filter.
   */
  type: string;

  /**
   * Topic tags, folded into the free-text search haystack.
   *
   * @default undefined - treated as no tags.
   */
  tags?: readonly string[];
}

/**
 * Node sphere colors, keyed by draw order. Saturated enough to hold their hue as
 * lit 3D spheres (pale pastels blow out to white under the scene lighting); the
 * legend swatches reuse these same values.
 */
export const PALETTE: readonly string[] = [
  "#4FA8F0",
  "#B6DE3E",
  "#D96FA6",
  "#A97FE0",
  "#D98A6B",
  "#3FBFA0",
  "#E0A63E",
  "#6E8FF0",
];

/**
 * HTML-escape the five characters that could break out of text or an attribute
 * value, so wiki-sourced strings are safe to assign to innerHTML.
 */
const HTML_ESCAPES: Record<string, string> = {
  "&": "&amp;",
  "<": "&lt;",
  ">": "&gt;",
  '"': "&quot;",
};

/**
 * Escape the HTML-significant characters in a string before it is inserted into
 * the DOM. This is the sole XSS gate for wiki-sourced text.
 */
export function escapeHtml(value: string): string {
  return value.replace(/[&<>"]/g, (char) => HTML_ESCAPES[char] ?? char);
}

/**
 * Map each distinct node type to a palette color by its position in the list, so
 * the graph and legend agree on colors and they stay stable across reloads.
 */
export function colorsForTypes(
  types: readonly string[],
  palette: readonly string[] = PALETTE,
): Record<string, string> {
  const colors: Record<string, string> = {};
  types.forEach((type, i) => {
    colors[type] = palette[i % palette.length];
  });
  return colors;
}

/**
 * Convert a `#RRGGBB` hex color plus an alpha into an `rgba(...)` string, for
 * canvas glow fills and dimming. A non-6-digit input is returned unchanged.
 */
export function hexA(hex: string, alpha: number): string {
  const c = (hex || "").replace("#", "");
  if (c.length !== 6) return hex;
  const channel = (i: number): number => parseInt(c.slice(i, i + 2), 16);
  return `rgba(${channel(0)}, ${channel(2)}, ${channel(4)}, ${alpha})`;
}

/**
 * Node circle radius in graph units, scaled by page length and capped, with a
 * bonus for the entry (anchor) page so it reads as the starting point.
 */
export function nodeRadius(size: number, isAnchor: boolean): number {
  return 4 + Math.min(7, (size || 0) / 480) + (isAnchor ? 4 : 0);
}

/**
 * Interaction context used to decide whether a node label should be painted on
 * the graph canvas.
 */
export interface NodeLabelContext {
  /**
   * The selected page id, or null when the user has not selected a graph node.
   */
  selectedId: string | null;

  /**
   * The hovered page id, or null when no graph node is under the pointer.
   */
  hoveredId: string | null;

  /**
   * Whether this node is part of the selected node's immediate neighbourhood.
   */
  isInSelectedNeighborhood: boolean;
}

/**
 * Keep graph labels contextual: hover reveals only the hovered node, while a
 * selected node reveals itself plus its immediate neighbours.
 */
export function shouldShowNodeLabel(
  node: Pick<FilterableNode, "id">,
  context: NodeLabelContext,
): boolean {
  if (context.selectedId) {
    return node.id === context.selectedId || context.isInSelectedNeighborhood;
  }
  return node.id === context.hoveredId;
}

/**
 * Whether a node survives the active search text and type filter. An empty query
 * or empty type matches everything.
 */
export function matchesFilter(
  node: FilterableNode,
  query: string,
  type: string,
): boolean {
  const haystack = `${node.title} ${node.id} ${(node.tags ?? []).join(" ")}`;
  const matchesQuery = !query || haystack.toLowerCase().includes(query);
  const matchesType = !type || node.type === type;
  return matchesQuery && matchesType;
}

/**
 * A stable fingerprint of the graph's topology (its node ids and directed edges).
 * When it is unchanged across a reload, the scene can be left untouched so the
 * layout and viewport do not snap.
 */
export function signature(graph: Pick<WikiGraph, "nodes" | "edges">): string {
  const nodes = graph.nodes
    .map((node) => node.id)
    .sort()
    .join("|");
  const edges = graph.edges
    .map((edge) => `${edge.source}>${edge.target}`)
    .sort()
    .join("|");
  return `${nodes}::${edges}`;
}

/**
 * Strip a leading YAML frontmatter block from a markdown body before it is
 * rendered in the reader. A body without frontmatter is returned unchanged.
 */
export function stripFrontmatter(body: string): string {
  if (!body.startsWith("---")) return body;
  const end = body.indexOf("\n---", 3);
  return end === -1 ? body : body.slice(body.indexOf("\n", end + 1) + 1);
}

/**
 * Resolve a relative link (`rel`) against a page's directory (`baseDir`) into a
 * normalized wiki path, collapsing `.` and `..` segments. Used to turn in-page
 * markdown links into node ids for in-app navigation.
 */
export function normalize(baseDir: string, rel: string): string {
  const parts = (baseDir ? baseDir.split("/") : []).concat(rel.split("/"));
  const out: string[] = [];
  for (const part of parts) {
    if (part === "" || part === ".") continue;
    if (part === "..") out.pop();
    else out.push(part);
  }
  return out.join("/");
}

export interface TocEntry {
  level: 2 | 3;
  text: string;
  anchor: string;
}

/**
 * Extract H2/H3 headings in document order for the in-page Table of Contents.
 */
export function extractHeadingsToc(markdown: string): TocEntry[] {
  const body = stripFrontmatter(markdown);
  const toc: TocEntry[] = [];
  for (const line of body.split(/\r?\n/)) {
    const match = line.match(/^(#{2,3})\s+(.+?)\s*#*$/);
    if (!match) continue;
    const level = match[1].length as 2 | 3;
    const text = match[2].trim();
    if (!text) continue;
    toc.push({ level, text, anchor: text });
  }
  return toc;
}

/**
 * Resolve the UI edition ("classic" vs "v2") from URL query string and stored preference.
 */
export function resolveUiEdition(
  search: string,
  stored: string | null,
): "classic" | "v2" {
  const param = new URLSearchParams(search).get("ui");
  if (param === "classic" || param === "v2") {
    return param;
  }
  if (stored === "classic" || stored === "v2") {
    return stored;
  }
  return "v2";
}

export interface WikiTargetRef {
  kind: "repo" | "project";
  id: string;
}

/**
 * Parse `/wiki/<repoID>/...` or `/wiki/projects/<projID>/...` into target kind & id.
 */
export function parseWikiTargetFromPath(pathname: string): WikiTargetRef | null {
  const clean = pathname.replace(/^\/+/, "");
  if (!clean.startsWith("wiki/")) return null;
  let rest = clean.slice("wiki/".length);
  if (rest.endsWith("/index.html")) {
    rest = rest.slice(0, -"/index.html".length);
  } else if (rest.endsWith(".html")) {
    rest = rest.slice(0, rest.lastIndexOf("/"));
  }
  rest = rest.replace(/\/+$/, "");
  if (!rest) return null;
  if (rest.startsWith("projects/")) {
    const id = rest.slice("projects/".length);
    return id ? { kind: "project", id } : null;
  }
  return { kind: "repo", id: rest };
}

/**
 * Build a context-rich question for `POST /api/chat` with current page & optional selection.
 */
export function buildPageQuestionPrompt(
  pagePath: string,
  selection: string,
  question: string,
): string {
  const sel = selection.trim();
  const q = question.trim();
  if (sel) {
    return `[当前阅读页面: ${pagePath} | 选中片段: "${sel.slice(0, 400)}"]\n${q}`;
  }
  return `[当前阅读页面: ${pagePath}]\n${q}`;
}

export interface CustomPageRef {
  id: number;
  doc_path: string;
  kind?: string;
}

/**
 * Match a visualizer node id (e.g. `workflows/clearing` or `knowledge/ops/billing-sop`)
 * to a DB `repo_custom_pages` / `project_custom_docs` record.
 */
export function findCustomPageIdByDocPath<T extends CustomPageRef>(
  nodeId: string,
  pages: readonly T[],
): T | undefined {
  const cleanId = nodeId.replace(/^\/+/, "").replace(/\.md$/i, "");
  const withoutKnowledge = cleanId.startsWith("knowledge/")
    ? cleanId.slice("knowledge/".length)
    : cleanId;
  return pages.find((p) => {
    const dp = p.doc_path.replace(/^\/+/, "").replace(/\.md$/i, "");
    return dp === cleanId || dp === withoutKnowledge;
  });
}
