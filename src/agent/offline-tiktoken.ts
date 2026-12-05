import { createRequire } from "node:module";
import { pathToFileURL } from "node:url";

const TIKTOKEN_REMOTE_PREFIX = "https://tiktoken.pages.dev/js/";
const ALLOWED_ENCODINGS = new Set([
  "cl100k_base",
  "o200k_base",
  "p50k_base",
  "p50k_edit",
  "r50k_base",
  "gpt2",
]);

let installed = false;
const localRankCache = new Map<string, string>();

function extractUrl(input: Parameters<typeof fetch>[0]): string | null {
  if (typeof input === "string") {
    return input;
  }
  if (input instanceof URL) {
    return input.href;
  }
  if (typeof Request !== "undefined" && input instanceof Request) {
    return input.url;
  }
  return null;
}

function parseTiktokenEncodingFromUrl(url: string): string | null {
  if (!url.startsWith(TIKTOKEN_REMOTE_PREFIX) || !url.endsWith(".json")) {
    return null;
  }
  const encoding = url.slice(
    TIKTOKEN_REMOTE_PREFIX.length,
    url.length - ".json".length,
  );
  return ALLOWED_ENCODINGS.has(encoding) ? encoding : null;
}

async function loadLocalTiktokenRankJson(
  encoding: string,
): Promise<string | null> {
  const cached = localRankCache.get(encoding);
  if (cached !== undefined) {
    return cached;
  }

  try {
    const localRequire = createRequire(import.meta.url);
    const coreEntry = localRequire.resolve("@langchain/core");
    const coreRequire = createRequire(coreEntry);
    const rankPath = coreRequire.resolve(`js-tiktoken/ranks/${encoding}`);
    const mod = (await import(pathToFileURL(rankPath).href)) as {
      default?: unknown;
    };
    const payload = mod.default ?? mod;
    const serialized = JSON.stringify(payload);
    localRankCache.set(encoding, serialized);
    return serialized;
  } catch {
    return null;
  }
}

/**
 * Intercepts `@langchain/core`'s remote `https://tiktoken.pages.dev/js/*.json`
 * fetches and serves the BPE rank tables directly from the local `js-tiktoken`
 * package bundled in `node_modules`.
 *
 * In air-gapped or intranet ECS environments, those remote fetches otherwise
 * stall ~90s per LLM turn waiting for `ETIMEDOUT` before falling back to
 * approximate counting.
 */
export function installOfflineTiktokenFetch(): void {
  if (installed || typeof globalThis.fetch !== "function") {
    return;
  }
  installed = true;

  const baseFetch = globalThis.fetch;
  globalThis.fetch = async (
    input: Parameters<typeof fetch>[0],
    init?: Parameters<typeof fetch>[1],
  ): Promise<Response> => {
    const url = extractUrl(input);
    const encoding = url ? parseTiktokenEncodingFromUrl(url) : null;
    if (encoding) {
      const jsonBody = await loadLocalTiktokenRankJson(encoding);
      if (jsonBody !== null) {
        return new Response(jsonBody, {
          status: 200,
          headers: { "content-type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ error: "offline rank not found" }), {
        status: 404,
        headers: { "content-type": "application/json" },
      });
    }
    return baseFetch(input, init);
  };
}

