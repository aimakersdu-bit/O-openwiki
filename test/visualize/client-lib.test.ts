import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, test } from "vitest";
import { buildGraph } from "../../src/visualize/graph.js";
import {
  buildPageQuestionPrompt,
  extractHeadingsToc,
  findCustomPageIdByDocPath,
  parseWikiTargetFromPath,
  resolveUiEdition,
} from "../../src/visualize/client-lib.js";

const tmpDirs: string[] = [];
afterEach(async () => {
  while (tmpDirs.length) {
    await rm(tmpDirs.pop()!, { recursive: true, force: true });
  }
});

describe("visualize v2 enhancements", () => {
  test("extractHeadingsToc extracts H2/H3 anchors in order", () => {
    const md = "# Title\n\n## 资金清算\n\ntext\n\n### 异常冲正\n";
    expect(extractHeadingsToc(md)).toEqual([
      { level: 2, text: "资金清算", anchor: "资金清算" },
      { level: 3, text: "异常冲正", anchor: "异常冲正" },
    ]);
  });

  test("resolveUiEdition respects ?ui= param over stored preference and defaults to v2", () => {
    expect(resolveUiEdition("?ui=classic", "v2")).toBe("classic");
    expect(resolveUiEdition("?ui=v2", "classic")).toBe("v2");
    expect(resolveUiEdition("", "classic")).toBe("classic");
    expect(resolveUiEdition("", null)).toBe("v2");
  });

  test("buildGraph extracts deduplicated sources from .claims sidecar and owner from frontmatter", async () => {
    const wikiDir = await mkdtemp(path.join(os.tmpdir(), "ow-vis-"));
    tmpDirs.push(wikiDir);
    await mkdir(path.join(wikiDir, "architecture"), { recursive: true });
    await mkdir(path.join(wikiDir, ".claims", "architecture"), { recursive: true });
    await writeFile(
      path.join(wikiDir, "architecture", "settle.md"),
      "---\ntitle: 资金清算\nowner: fin-ops\nreviewed_at: 2026-12-06\n---\n\n# 资金清算\n",
      "utf8",
    );
    await writeFile(
      path.join(wikiDir, ".claims", "architecture", "settle.json"),
      JSON.stringify({
        claims: [
          {
            evidence: [
              { resource: "src/clearing/settle.go#L10-L40" },
              { resource: "src/clearing/settle.go#L50-L70" },
            ],
          },
          { evidence: [{ resource: "src/reconcile/ledger.go" }] },
        ],
      }),
      "utf8",
    );

    const graph = await buildGraph(wikiDir);
    const node = graph.nodes.find((n) => n.id === "architecture/settle");
    expect(node?.sources).toEqual(["src/clearing/settle.go", "src/reconcile/ledger.go"]);
    expect(node?.owner).toBe("fin-ops");
    expect(node?.reviewedAt).toBe("2026-12-06");
  });

  test("parseWikiTargetFromPath handles single repo and project hub paths", () => {
    expect(parseWikiTargetFromPath("/wiki/bxbank/payment-core/index.html")).toEqual({
      kind: "repo",
      id: "bxbank/payment-core",
    });
    expect(parseWikiTargetFromPath("/wiki/projects/proj-f2d67620/index.html")).toEqual({
      kind: "project",
      id: "proj-f2d67620",
    });
  });

  test("buildPageQuestionPrompt includes page path and selected text", () => {
    const prompt = buildPageQuestionPrompt("architecture/settle.md", "T+1 日终核销", "幂等键是什么？");
    expect(prompt).toContain("architecture/settle.md");
    expect(prompt).toContain("T+1 日终核销");
    expect(prompt).toContain("幂等键是什么？");
  });

  test("findCustomPageIdByDocPath maps node id to DB integer id", () => {
    const pages = [
      { id: 12, doc_path: "workflows/clearing.md", kind: "ai_dynamic" },
      { id: 15, doc_path: "ops/billing-sop.md", kind: "human_static" },
    ];
    expect(findCustomPageIdByDocPath("workflows/clearing", pages)).toEqual(pages[0]);
    expect(findCustomPageIdByDocPath("knowledge/ops/billing-sop", pages)).toEqual(pages[1]);
  });
});

