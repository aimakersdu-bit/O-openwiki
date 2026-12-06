#!/usr/bin/env node
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const distDir = process.env.OPENWIKI_DIST_DIR || path.resolve(__dirname, "../../../dist");
const { searchWiki, readWikiSections } = await import(path.join(distDir, "retrieval", "wiki.js"));

const chunks = [];
for await (const c of process.stdin) chunks.push(c);
const req = JSON.parse(Buffer.concat(chunks).toString("utf8"));

if (req.action === "search") {
  const searchReq = {
    query: req.query,
    limit: req.limit || 8,
    ...(req.workspace ? { workspace: req.workspace } : {}),
  };
  const result = await searchWiki(req.root, searchReq);
  process.stdout.write(JSON.stringify(result));
} else if (req.action === "read") {
  const readReq = {
    page: req.page,
    sections: Array.isArray(req.sections) ? req.sections : [],
    ...(req.wiki ? { wiki: req.wiki } : {}),
    ...(req.includeProvenance ? { includeProvenance: true } : {}),
  };
  const result = await readWikiSections(req.root, readReq);
  process.stdout.write(JSON.stringify(result));
} else if (req.action === "search_multi") {
  const targets = Array.isArray(req.targets) ? req.targets : [];
  const perLimit = Math.max(2, Math.min(8, req.limit || 6));
  const combined = [];
  for (const t of targets) {
    try {
      const searchReq = {
        query: req.query,
        limit: perLimit,
        ...(t.workspace ? { workspace: t.workspace } : {}),
      };
      const res = await searchWiki(t.root, searchReq);
      for (const item of res?.results || []) {
        combined.push({
          target_type: t.type,
          target_id: t.id,
          target_name: t.name,
          ref: item.ref,
          content: item.content,
          wiki: item.wiki,
        });
      }
    } catch {
      // Skip individual unbuilt/invalid roots without failing the whole batch
    }
  }
  process.stdout.write(JSON.stringify({ results: combined.slice(0, req.limit || 12) }));
} else {
  throw new Error(`Unsupported action: ${req.action}`);
}

