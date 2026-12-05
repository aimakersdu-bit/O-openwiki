import { chmod, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, test } from "vitest";
import { OpenWikiLocalShellBackend } from "../../src/agent/docs-only-backend.ts";
import { OpenWikiIgnore } from "../../src/agent/openwiki-ignore.ts";

const tempDirs: string[] = [];

afterEach(async () => {
  for (const dir of tempDirs.splice(0)) {
    await chmod(path.join(dir, "node_modules"), 0o755).catch(() => {});
    await chmod(path.join(dir, "secrets"), 0o755).catch(() => {});
    await rm(dir, { recursive: true, force: true });
  }
});

describe("OpenWikiLocalShellBackend traversal pruning", () => {
  test("never descends into scanExcludeDirs during glob, grep, or ls and keeps shell execute unlocked", async () => {
    const repo = await mkdtemp(path.join(os.tmpdir(), "openwiki-prune-"));
    tempDirs.push(repo);

    await mkdir(path.join(repo, "src"), { recursive: true });
    await mkdir(path.join(repo, "node_modules", "pkg"), { recursive: true });
    await writeFile(path.join(repo, "src", "app.ts"), "export const needle = 1;\n");
    await writeFile(
      path.join(repo, "node_modules", "pkg", "index.js"),
      "export const needle = 2;\n",
    );
    await chmod(path.join(repo, "node_modules"), 0o000);

    const backend = new OpenWikiLocalShellBackend({
      rootDir: repo,
      virtualMode: true,
      scanExcludeDirs: ["node_modules", ".git"],
    });

    const globRes = await backend.glob("**/*", "/src");
    expect(globRes.error).toBeUndefined();
    expect(globRes.files?.map((f) => f.path)).toEqual(["/app.ts"]);

    const grepRes = await backend.grep("needle", "/");
    expect(grepRes.error).toBeUndefined();
    expect(grepRes.matches).toEqual([
      { path: "/src/app.ts", line: 1, text: "export const needle = 1;" },
    ]);

    const lsRes = await backend.ls("/");
    expect(lsRes.files?.map((f) => f.path)).toEqual(["/src/"]);

    const execRes = await backend.execute("pwd");
    expect(execRes.exitCode).toBe(0);
    expect(execRes.output.trim()).toBeTruthy();
  });

  test("prunes non-negated .openwikiignore directories during traversal", async () => {
    const repo = await mkdtemp(path.join(os.tmpdir(), "openwiki-prune-ignore-"));
    tempDirs.push(repo);

    await mkdir(path.join(repo, "src"), { recursive: true });
    await mkdir(path.join(repo, "secrets", "nested"), { recursive: true });
    await writeFile(path.join(repo, "src", "main.ts"), "const ok = true;\n");
    await writeFile(
      path.join(repo, "secrets", "nested", "key.txt"),
      "super-secret\n",
    );
    await chmod(path.join(repo, "secrets"), 0o000);

    const backend = new OpenWikiLocalShellBackend({
      rootDir: repo,
      virtualMode: true,
      openWikiIgnore: OpenWikiIgnore.parse("secrets/\n"),
    });

    const globRes = await backend.glob("**/*", "/src");
    expect(globRes.files?.map((f) => f.path)).toEqual(["/main.ts"]);

    const grepRes = await backend.grep("super-secret", "/");
    expect(grepRes.matches).toEqual([]);
  });

  test("preserves negated .openwikiignore re-inclusions while still pruning scanExcludeDirs", async () => {
    const repo = await mkdtemp(path.join(os.tmpdir(), "openwiki-prune-neg-"));
    tempDirs.push(repo);

    await mkdir(path.join(repo, "logs"), { recursive: true });
    await mkdir(path.join(repo, "node_modules"), { recursive: true });
    await writeFile(path.join(repo, "logs", "debug.log"), "debug\n");
    await writeFile(path.join(repo, "logs", "keep.log"), "keep\n");
    await writeFile(path.join(repo, "node_modules", "a.js"), "ignored\n");

    const backend = new OpenWikiLocalShellBackend({
      rootDir: repo,
      virtualMode: true,
      scanExcludeDirs: ["node_modules"],
      openWikiIgnore: OpenWikiIgnore.parse("*.log\n!logs/keep.log\n"),
    });

    const globRes = await backend.glob("**/*", "/logs");
    expect(globRes.files?.map((f) => f.path)).toEqual(["/keep.log"]);
  });
});

