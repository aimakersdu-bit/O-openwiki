import { describe, expect, test } from "vitest";
import {
  DEFAULT_RECURSION_LIMIT,
  DEFAULT_SCAN_EXCLUDE_DIRS,
  DEFAULT_SUMMARY_KEEP_TOKENS,
  DEFAULT_SUMMARY_TRIGGER_TOKENS,
  OPENWIKI_CONTEXT_MAX_TOKENS_ENV_KEY,
  OPENWIKI_RECURSION_LIMIT_ENV_KEY,
  OPENWIKI_SCAN_EXCLUDE_DIRS_ENV_KEY,
  OPENWIKI_SUMMARY_KEEP_TOKENS_ENV_KEY,
  OPENWIKI_SUMMARY_TRIGGER_TOKENS_ENV_KEY,
  resolveContextMaxTokens,
  resolveRecursionLimit,
  resolveScanExcludeDirs,
  resolveSummaryKeepTokens,
  resolveSummaryTriggerTokens,
} from "../../src/config/constants.ts";
import { MANAGED_ENV_KEYS } from "../../src/config/env.ts";

describe("stability guardrail config", () => {
  test("exports expected env keys and sensible defaults", () => {
    expect(DEFAULT_SUMMARY_TRIGGER_TOKENS).toBe(75_000);
    expect(DEFAULT_SUMMARY_KEEP_TOKENS).toBe(15_000);
    expect(DEFAULT_RECURSION_LIMIT).toBe(400);
    expect(DEFAULT_SCAN_EXCLUDE_DIRS).toEqual([
      ".git",
      "node_modules",
      ".pnpm-store",
      ".hg",
      ".svn",
    ]);

    expect(MANAGED_ENV_KEYS).toContain(OPENWIKI_CONTEXT_MAX_TOKENS_ENV_KEY);
    expect(MANAGED_ENV_KEYS).toContain(OPENWIKI_SUMMARY_TRIGGER_TOKENS_ENV_KEY);
    expect(MANAGED_ENV_KEYS).toContain(OPENWIKI_SUMMARY_KEEP_TOKENS_ENV_KEY);
    expect(MANAGED_ENV_KEYS).toContain(OPENWIKI_RECURSION_LIMIT_ENV_KEY);
    expect(MANAGED_ENV_KEYS).toContain(OPENWIKI_SCAN_EXCLUDE_DIRS_ENV_KEY);
  });

  test("resolves optional token limits and rejects invalid integers", () => {
    expect(resolveContextMaxTokens({})).toBeUndefined();
    expect(resolveSummaryTriggerTokens({})).toBeUndefined();
    expect(resolveSummaryKeepTokens({})).toBeUndefined();

    expect(
      resolveContextMaxTokens({ OPENWIKI_CONTEXT_MAX_TOKENS: "128000" }),
    ).toBe(128_000);
    expect(
      resolveSummaryTriggerTokens({
        OPENWIKI_SUMMARY_TRIGGER_TOKENS: "64000",
      }),
    ).toBe(64_000);
    expect(
      resolveSummaryKeepTokens({ OPENWIKI_SUMMARY_KEEP_TOKENS: "12000" }),
    ).toBe(12_000);

    expect(() =>
      resolveContextMaxTokens({ OPENWIKI_CONTEXT_MAX_TOKENS: "0" }),
    ).toThrow(/OPENWIKI_CONTEXT_MAX_TOKENS/u);
    expect(() =>
      resolveSummaryTriggerTokens({ OPENWIKI_SUMMARY_TRIGGER_TOKENS: "-1" }),
    ).toThrow(/OPENWIKI_SUMMARY_TRIGGER_TOKENS/u);
    expect(() =>
      resolveSummaryKeepTokens({ OPENWIKI_SUMMARY_KEEP_TOKENS: "abc" }),
    ).toThrow(/OPENWIKI_SUMMARY_KEEP_TOKENS/u);
  });

  test("resolves recursion limit with default fallback", () => {
    expect(resolveRecursionLimit({})).toBe(400);
    expect(resolveRecursionLimit({ OPENWIKI_RECURSION_LIMIT: "250" })).toBe(
      250,
    );
    expect(() =>
      resolveRecursionLimit({ OPENWIKI_RECURSION_LIMIT: "0" }),
    ).toThrow(/OPENWIKI_RECURSION_LIMIT/u);
  });

  test("resolves scan exclude dirs from env with deduplication and empty opt-out", () => {
    expect(resolveScanExcludeDirs({})).toEqual([...DEFAULT_SCAN_EXCLUDE_DIRS]);
    expect(
      resolveScanExcludeDirs({
        OPENWIKI_SCAN_EXCLUDE_DIRS: " node_modules, deploy/, dist , node_modules ",
      }),
    ).toEqual(["node_modules", "deploy", "dist"]);
    expect(
      resolveScanExcludeDirs({ OPENWIKI_SCAN_EXCLUDE_DIRS: "   " }),
    ).toEqual([]);
  });
});

