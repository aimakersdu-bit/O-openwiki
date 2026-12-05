import { spawn } from "node:child_process";
import { open as fsOpen, readdir, readFile, stat } from "node:fs/promises";
import path from "node:path";
import {
  LocalShellBackend,
  type DeleteResult,
  type EditResult,
  type ExecuteResponse,
  type FileDownloadResponse,
  type FileUploadResponse,
  type GlobResult,
  type GrepResult,
  type LocalShellBackendOptions,
  type LsResult,
  type ReadRawResult,
  type ReadResult,
  type WriteResult,
} from "deepagents";
import { OPEN_WIKI_DIR } from "../config/constants.js";
import {
  compileGlobPattern,
  OPENWIKI_IGNORE_FILE,
  OpenWikiIgnore,
} from "./openwiki-ignore.js";
import type { OpenWikiOutputMode } from "./types.js";

/**
 * ToolMessage metadata key under which a successful mutation records the path it wrote.
 */
export const MUTATION_PATH_METADATA_KEY = "openwikiMutationPath";

/**
 * Options for {@link OpenWikiLocalShellBackend}, extending the deepagents shell backend options.
 */
type OpenWikiBackendOptions = LocalShellBackendOptions & {
  /**
   * Confine writes to the `openwiki/` docs tree; always enforced in repository mode.
   *
   * @default true in repository mode
   */
  docsOnly?: boolean;

  /**
   * Rules that exclude paths from all agent filesystem/shell access.
   *
   * @default an inactive ruleset (no exclusions)
   */
  openWikiIgnore?: OpenWikiIgnore;

  /**
   * The doc-generation output target, which relaxes the docs-only write check
   * for `local-wiki` runs.
   *
   * @default "repository"
   */
  outputMode?: OpenWikiOutputMode;

  /**
   * Maximum file size in MB scanned by `grepWalkFallback`.
   *
   * @default 10
   */
  maxFileSizeMb?: number;

  /**
   * Directory names pruned during `ls`/`glob`/`grep` traversal for performance.
   */
  scanExcludeDirs?: readonly string[];

  /**
   * Exact generated pages this backend may mutate in repository docs-only mode.
   *
   * `undefined` preserves the existing repository writer behavior. An empty
   * array creates a read-only generated-docs backend.
   */
  writableWikiPages?: readonly string[];
};

/**
 * Shell commands the agent may run.
 *
 * This is a deliberate allowlist, not a denylist. `LocalShellBackend` runs
 * commands directly on the host, so its `rootDir` and `virtualMode` options do
 * not confine shell execution. We cannot statically prove an arbitrary shell
 * command is workspace-safe (variable expansion, command substitution,
 * `find -exec`, `cd` + relative paths, and so on all defeat naive command
 * scanning). Permit only the few commands that the agent workflow needs and
 * that cannot read outside the workspace. Each entry is fully anchored
 * (`^...$`) so it cannot be prefixed or chained with a second command.
 * Discovery and reads must instead go through the gated filesystem tools. See
 * {@link isAllowedShellCommand}.
 */
const allowedShellCommands = [
  /^pwd$/u,
  /^git[ \t]+(?:--no-pager[ \t]+)?rev-parse[ \t]+HEAD$/u,
];

/**
 * Determine whether a glob attempts unbounded discovery from the repository
 * root. OpenWiki prompts already prohibit this shape because it is expensive;
 * rejecting it in the backend also avoids upstream traversal of a worktree's
 * file-backed `.git` pointer as though it were a directory.
 *
 * @param pattern - Glob pattern supplied by the agent.
 * @param searchPath - Optional virtual search root.
 *
 * @returns Whether the request is an unbounded repository-root glob.
 */
function isBroadRootGlob(pattern: string, searchPath?: string): boolean {
  const searchesRoot =
    searchPath === undefined || searchPath === "" || searchPath === "/";
  const normalizedPattern = pattern.replace(/^\/+|\/+$/gu, "");

  return searchesRoot && ["**", "**/*", "**/**"].includes(normalizedPattern);
}

/**
 * Determine whether a glob explicitly targets Git's private metadata.
 *
 * @param pattern - Glob pattern supplied by the agent.
 * @param searchPath - Optional virtual search root.
 *
 * @returns Whether either input names a `.git` path component.
 */
function targetsGitMetadata(pattern: string, searchPath?: string): boolean {
  return [pattern, searchPath ?? ""].some((value) =>
    /(?:^|[\\/])\.git(?:[\\/]|$)/u.test(value),
  );
}

/**
 * Recognize the upstream worktree failure raised when a glob tries to scan the
 * file-backed `.git` pointer as a directory.
 *
 * @param error - Unknown failure raised by the underlying shell backend.
 *
 * @returns Whether the error is the specific recoverable worktree mismatch.
 */
function isWorktreeGitScandirError(error: unknown): boolean {
  const candidate = error as NodeJS.ErrnoException;

  return (
    candidate?.code === "ENOTDIR" &&
    typeof candidate.path === "string" &&
    /(?:^|[\\/])\.git$/u.test(candidate.path)
  );
}

/**
 * Determines whether a shell command explicitly references repository Claims state.
 *
 * This is defense in depth for state already hidden from filesystem discovery,
 * not a general-purpose shell parser.
 *
 * @param command - Shell command requested by the model.
 * @returns Whether the command names the OpenWiki Claims directory.
 */
function referencesClaimsState(command: string): boolean {
  const normalized = command.replaceAll("\\", "/").toLowerCase();

  return /(?:^|[/\s'"`=;|&()])openwiki\/\.claims(?:\/|[\s'"`=;|&()]|$)/u.test(
    normalized,
  );
}

/**
 * Process-local serialization of file operations, keyed by host path.
 *
 * LangChain runs every tool call of one model turn concurrently, and the
 * upstream filesystem backend neither locks nor writes atomically: `write`
 * truncates before writing and `edit` is a read-modify-write. Overlapping
 * operations on one page can leave a stale tail, drop an edit, or let a read
 * see the page empty between truncate and write. The queue is module-level
 * because page workers and the code-owned lifecycle each build their own
 * backend over the same files.
 */
const pathOperations = new Map<string, Promise<void>>();

/**
 * Runs one file operation after every earlier operation on the same file.
 *
 * Callers must call this before their first `await` so operations issued
 * together run in the order they were issued.
 *
 * @param rootDir - Absolute backend root the virtual path resolves under.
 * @param filePath - Virtual path the operation reads or writes.
 * @param operation - File operation to run once it holds the file.
 * @returns The operation's result.
 */
async function withPathOperation<T>(
  rootDir: string,
  filePath: string,
  operation: () => Promise<T>,
): Promise<T> {
  const hostPath = path.join(rootDir, normalizeVirtualPath(filePath));
  const previous = pathOperations.get(hostPath) ?? Promise.resolve();
  let release: () => void = () => undefined;
  const current = new Promise<void>((resolve) => {
    release = resolve;
  });
  pathOperations.set(hostPath, current);
  await previous;
  try {
    return await operation();
  } finally {
    release();
    if (pathOperations.get(hostPath) === current) {
      pathOperations.delete(hostPath);
    }
  }
}

/**
 * Filesystem/shell backend that enforces OpenWiki's access boundaries for the
 * doc-generation agent.
 *
 * It wraps the deepagents `LocalShellBackend` and layers on five independent
 * constraints:
 *
 * 1. Shell confinement: shell `execute` is restricted to a small allowlist because
 *    the upstream local shell backend otherwise runs commands directly on the host.
 * 2. `.openwikiignore` exclusion: reads/writes/edits of an ignored path are hard
 *    denied with an error; discovery tools (`ls`/`glob`/`grep`) silently drop
 *    ignored entries; and uploads/downloads reject ignored paths.
 * 3. Docs-only confinement (`docsOnly`): in repository mode, writes are limited
 *    to the `openwiki/` tree via {@link isOpenWikiDocsPath}.
 * 4. Claims ownership: repository `.claims` sidecars are hidden from generic
 *    tools and may only be accessed by OpenWiki's direct persistence layer.
 * 5. Personal mode: shell execution is always denied, including delegated calls.
 *
 * These boundaries constrain an agent that may be prompt-injected via
 * untrusted repository content, so path checks canonicalize before matching.
 *
 * Reads and mutations of one file are also serialized across every instance,
 * so concurrent tool calls on a page apply in order (see
 * {@link withPathOperation}).
 */
export class OpenWikiLocalShellBackend extends LocalShellBackend {
  /**
   * Whether writes are confined to the `openwiki/` docs tree (repository mode).
   */
  private readonly docsOnly: boolean;

  /**
   * The active `.openwikiignore` ruleset gating every path this backend touches.
   */
  private readonly openWikiIgnore: OpenWikiIgnore;

  /**
   * The doc-generation output target; `local-wiki` relaxes the docs-only write check.
   */
  private readonly outputMode: OpenWikiOutputMode;

  /**
   * Canonical generated pages this worker may mutate, when explicitly scoped.
   */
  private readonly writableWikiPages?: ReadonlySet<string>;
  private readonly rootDirPath: string;
  private readonly isVirtualMode: boolean;
  private readonly maxScanFileBytes: number;
  private readonly scanExcludeDirSet: ReadonlySet<string>;

  constructor(options: OpenWikiBackendOptions) {
    super(options);
    this.openWikiIgnore = options.openWikiIgnore ?? new OpenWikiIgnore([]);
    this.outputMode = options.outputMode ?? "repository";
    this.docsOnly =
      this.outputMode === "repository" || options.docsOnly === true;
    this.writableWikiPages = options.writableWikiPages
      ? new Set(options.writableWikiPages.map(normalizeVirtualPath))
      : undefined;
    this.rootDirPath = options.rootDir
      ? path.resolve(options.rootDir)
      : process.cwd();
    this.isVirtualMode = options.virtualMode === true;
    this.maxScanFileBytes = (options.maxFileSizeMb ?? 10) * 1024 * 1024;
    this.scanExcludeDirSet = new Set(
      (options.scanExcludeDirs ?? [])
        .map((dir) => dir.trim().replace(/^\/+|\/+$/gu, "").toLowerCase())
        .filter((dir) => dir.length > 0),
    );
  }

  /**
   * Read a file, hard-denying the read if the path is excluded by `.openwikiignore`.
   */
  override async read(
    filePath: string,
    offset?: number,
    limit?: number,
  ): Promise<ReadResult> {
    const error =
      this.getIgnoredPathError(filePath) ??
      this.getClaimsOwnershipError(filePath);

    if (error) {
      return { error };
    }

    return withPathOperation(this.cwd, filePath, () =>
      super.read(filePath, offset, limit),
    );
  }

  /**
   * Read raw bytes, hard-denying the read if the path is excluded by `.openwikiignore`.
   */
  override async readRaw(filePath: string): Promise<ReadRawResult> {
    const error =
      this.getIgnoredPathError(filePath) ??
      this.getClaimsOwnershipError(filePath);

    if (error) {
      return { error };
    }

    return withPathOperation(this.cwd, filePath, () => super.readRaw(filePath));
  }

  /**
   * Write a file, denying if the path is excluded by `.openwikiignore` or falls
   * outside the docs tree in docs-only mode. On success, records the mutated
   * path in the result metadata for the validator.
   */
  override async write(
    filePath: string,
    content: string,
  ): Promise<WriteResult> {
    const normalizedPath = normalizeVirtualPath(filePath);
    const error =
      this.getIgnoredPathError(filePath) ??
      this.getClaimsOwnershipError(filePath) ??
      this.getDocsOnlyWriteError(filePath);

    if (error) {
      return { error };
    }

    return withPathOperation(this.cwd, normalizedPath, async () =>
      markMutation(await super.write(normalizedPath, content), normalizedPath),
    );
  }

  /**
   * Edit a file in place, applying the same `.openwikiignore` and docs-only
   * checks as {@link write} and recording the mutated path on success.
   */
  override async edit(
    filePath: string,
    oldString: string,
    newString: string,
    replaceAll?: boolean,
  ): Promise<EditResult> {
    const normalizedPath = normalizeVirtualPath(filePath);
    const error =
      this.getIgnoredPathError(filePath) ??
      this.getClaimsOwnershipError(filePath) ??
      this.getDocsOnlyWriteError(filePath);

    if (error) {
      return { error };
    }

    return withPathOperation(this.cwd, normalizedPath, async () =>
      markMutation(
        await super.edit(normalizedPath, oldString, newString, replaceAll),
        normalizedPath,
      ),
    );
  }

  /**
   * Deletes a generated file while enforcing ignore, ownership, and docs-only rules.
   *
   * @param filePath - Virtual file path to delete.
   * @returns Backend deletion result with mutation metadata on success.
   */
  override async delete(filePath: string): Promise<DeleteResult> {
    const normalizedPath = normalizeVirtualPath(filePath);
    const error =
      this.getIgnoredPathError(filePath) ??
      this.getClaimsOwnershipError(filePath) ??
      this.getDocsOnlyWriteError(filePath);
    if (error) {
      return { error };
    }
    return withPathOperation(this.cwd, normalizedPath, async () =>
      markMutation(await super.delete(normalizedPath), normalizedPath),
    );
  }

  /**
   * List a directory, denying if the directory itself is excluded and otherwise
   * filtering out any ignored entries so they never surface to the agent.
   */
  override async ls(dirPath: string): Promise<LsResult> {
    const error =
      this.getIgnoredPathError(dirPath, true) ??
      this.getClaimsOwnershipError(dirPath);

    if (error) {
      return { error };
    }

    const result = await super.ls(dirPath);

    return {
      ...result,
      files: result.files?.filter((file) => {
        if (
          this.openWikiIgnore.ignores(file.path, file.is_dir === true) ||
          this.isClaimsPath(file.path)
        ) {
          return false;
        }
        if (file.is_dir === true) {
          const dirName = path.posix.basename(file.path.replace(/\/+$/u, ""));
          if (this.isScanExcludedDirName(dirName)) {
            return false;
          }
        }
        return true;
      }),
    };
  }

  /**
   * Search file contents, short-circuiting to no matches if the search root is
   * an ignored directory and pruning excluded directories during traversal.
   */
  override async grep(
    pattern: string,
    dirPath?: string | null,
    glob?: string | null,
  ): Promise<GrepResult> {
    const targetDir = dirPath || "/";
    if (
      this.openWikiIgnore.ignores(targetDir, true) ||
      this.isClaimsPath(targetDir) ||
      this.isAnySegmentScanExcluded(targetDir)
    ) {
      return { matches: [] };
    }

    let resolvedBase: string;
    try {
      resolvedBase = this.resolveScanBasePath(targetDir);
      await stat(resolvedBase);
    } catch {
      return { matches: [] };
    }

    const rgMatches = await this.grepWithRipgrepPruned(
      pattern,
      resolvedBase,
      glob ?? null,
    );
    const rawMatches =
      rgMatches ??
      (await this.grepWalkFallback(pattern, resolvedBase, glob ?? null));

    return {
      matches: rawMatches.filter(
        (match) =>
          !this.openWikiIgnore.ignores(match.path) &&
          !this.isClaimsPath(match.path),
      ),
    };
  }

  /**
   * Expand a glob, preserving v0.9.0 root-glob/git/claims guards while pruning
   * `scanExcludeDirs` and non-negated `.openwikiignore` directories during walk.
   */
  override async glob(
    pattern: string,
    searchPath = "/",
  ): Promise<GlobResult> {
    if (isBroadRootGlob(pattern, searchPath)) {
      return {
        error:
          "Unbounded root globbing is disabled. Use ls at the repository root, then targeted glob or grep calls by directory and extension.",
      };
    }

    if (targetsGitMetadata(pattern, searchPath)) {
      return {
        error:
          "Git metadata is private repository state and is unavailable to glob. Use `git rev-parse HEAD` when the current commit is needed.",
      };
    }

    if (
      searchPath &&
      (this.isClaimsPath(searchPath) ||
        this.openWikiIgnore.ignores(searchPath, true) ||
        this.isAnySegmentScanExcluded(searchPath))
    ) {
      return { files: [] };
    }

    let resolvedSearchPath: string;
    try {
      resolvedSearchPath = this.resolveScanBasePath(searchPath || "/");
      const baseStat = await stat(resolvedSearchPath);
      if (!baseStat.isDirectory()) {
        return { files: [] };
      }
    } catch (error) {
      if (isWorktreeGitScandirError(error)) {
        return {
          error:
            "Glob could not traverse this Git worktree safely. Use ls at the repository root, then search a specific source directory.",
        };
      }
      return { files: [] };
    }

    const normalizedPattern = pattern.startsWith("/")
      ? pattern.slice(1)
      : pattern;
    const matcher = compileGlobPattern(normalizedPattern);
    const walked = await this.walkPrunedFiles(resolvedSearchPath);
    const files = walked
      .filter((item) => matcher.test(item.relToStart))
      .map((item) => ({
        path: this.isVirtualMode ? `/${item.relToStart}` : item.absPath,
        is_dir: false,
        size: item.size,
        modified_at: item.mtimeIso,
      }))
      .filter(
        (file) => !this.isClaimsDiscoveryPath(file.path, searchPath),
      )
      .sort((a, b) => a.path.localeCompare(b.path));

    return { files };
  }

  /**
   * Upload files, returning `permission_denied` for any path that is excluded by
   * `.openwikiignore` or (in docs-only mode) falls outside the `openwiki/` tree,
   * while still uploading the allowed ones. As a write path, this enforces the
   * same docs-only confinement as {@link write}/{@link edit}. Results are
   * returned in the original input order.
   */
  override async uploadFiles(
    files: Array<[string, Uint8Array]>,
  ): Promise<FileUploadResponse[]> {
    const allowedFiles = files.filter(
      ([filePath]) => !this.isWriteBlocked(filePath),
    );

    if (allowedFiles.length === files.length) {
      return super.uploadFiles(files);
    }

    const allowedResults = await super.uploadFiles(allowedFiles);
    const resultsByPath = new Map(
      allowedResults.map((result) => [result.path, result]),
    );

    return files.map(([filePath]) => {
      if (this.isWriteBlocked(filePath)) {
        return { error: "permission_denied", path: filePath };
      }

      return (
        resultsByPath.get(filePath) ?? { error: "invalid_path", path: filePath }
      );
    });
  }

  /**
   * Download files, returning `permission_denied` for any ignored path while
   * still downloading the allowed ones. Results preserve the input order.
   */
  override async downloadFiles(
    paths: string[],
  ): Promise<FileDownloadResponse[]> {
    const allowedPaths = paths.filter(
      (filePath) =>
        !this.openWikiIgnore.ignores(filePath) && !this.isClaimsPath(filePath),
    );

    if (allowedPaths.length === paths.length) {
      return super.downloadFiles(paths);
    }

    const allowedResults = await super.downloadFiles(allowedPaths);
    const resultsByPath = new Map(
      allowedResults.map((result) => [result.path, result]),
    );

    return paths.map((filePath) => {
      if (
        this.openWikiIgnore.ignores(filePath) ||
        this.isClaimsPath(filePath)
      ) {
        return { content: null, error: "permission_denied", path: filePath };
      }

      return (
        resultsByPath.get(filePath) ?? {
          content: null,
          error: "invalid_path",
          path: filePath,
        }
      );
    });
  }

  /**
   * Refuse shell execution in personal mode. Repository runs allow only narrow
   * maintenance commands because the underlying backend executes on the host.
   */
  override async execute(command: string): Promise<ExecuteResponse> {
    // Personal agents consume untrusted connector content, including during
    // unattended ingestion. Enforce this at the backend as well as the tool
    // surface so delegated or stale tool calls cannot reach the host shell.
    if (this.outputMode === "local-wiki") {
      return {
        exitCode: 1,
        output:
          "Shell execution is disabled in personal mode. Use wiki filesystem tools and openwiki_read_raw_item for connector evidence.",
        truncated: false,
      };
    }

    if (this.outputMode === "repository" && referencesClaimsState(command)) {
      return {
        exitCode: 1,
        output:
          "OpenWiki Claims state is implementation-owned and unavailable to shell execute.",
        truncated: false,
      };
    }

    if (!isAllowedShellCommand(command)) {
      return {
        exitCode: 1,
        output: `Shell execute is restricted because it cannot be confined to the OpenWiki workspace. Use the file tools instead (read_file, ls, glob, grep).${this.openWikiIgnore.isActive ? ` ${OPENWIKI_IGNORE_FILE} rules also remain enforced there.` : ""}`,
        truncated: false,
      };
    }

    return super.execute(command);
  }

  /**
   * Return a refusal message when a write escapes the docs tree in docs-only
   * mode, or `null` if the write is allowed. Always allows in `local-wiki` mode
   * or when the path is under `openwiki/`.
   */
  private getDocsOnlyWriteError(filePath: string): string | null {
    if (!this.docsOnly || this.outputMode === "local-wiki") {
      return null;
    }

    if (!isOpenWikiDocsPath(filePath)) {
      return `OpenWiki repository runs may only write under /${OPEN_WIKI_DIR}/. Refused path: ${filePath}`;
    }

    if (
      this.writableWikiPages !== undefined &&
      !this.writableWikiPages.has(normalizeVirtualPath(filePath))
    ) {
      return `This OpenWiki worker may not modify ${filePath}.`;
    }

    return null;
  }

  /**
   * Return a refusal message when a path is excluded by `.openwikiignore`, or
   * `null` if it is allowed.
   */
  private getIgnoredPathError(
    filePath: string,
    isDirectory = false,
  ): string | null {
    if (!this.openWikiIgnore.ignores(filePath, isDirectory)) {
      return null;
    }

    return `Path is excluded by ${OPENWIKI_IGNORE_FILE}: ${filePath}`;
  }

  /**
   * Returns a refusal when a repository path resolves inside Claims state.
   *
   * @param filePath - Candidate virtual repository path.
   * @returns Ownership error, or `null` when generic access is allowed.
   */
  private getClaimsOwnershipError(filePath: string): string | null {
    if (!this.isClaimsPath(filePath)) {
      return null;
    }

    return `OpenWiki Claims state is implementation-owned: ${filePath}`;
  }

  private isScanExcludedDirName(dirName: string): boolean {
    return this.scanExcludeDirSet.has(dirName.toLowerCase());
  }

  private shouldPruneDirectory(relPath: string, dirName: string): boolean {
    return (
      this.isScanExcludedDirName(dirName) ||
      this.openWikiIgnore.canPruneDirectory(relPath)
    );
  }

  private isAnySegmentScanExcluded(relPath: string): boolean {
    const segments = relPath.split("/").filter(Boolean);
    return segments.some((seg) => this.isScanExcludedDirName(seg));
  }

  private resolveScanBasePath(key: string): string {
    if (this.isVirtualMode) {
      const vpath = key.startsWith("/") ? key : `/${key}`;
      if (vpath.includes("..") || vpath.startsWith("~")) {
        throw new Error("Path traversal not allowed");
      }
      const full = path.resolve(this.rootDirPath, vpath.slice(1));
      const rel = path.relative(this.rootDirPath, full);
      if (rel.startsWith("..") || path.isAbsolute(rel)) {
        throw new Error(`Path '${key}' resolves outside root directory`);
      }
      return full;
    }
    return path.isAbsolute(key) ? key : path.resolve(this.rootDirPath, key);
  }

  private toResultPath(absPath: string): string {
    if (!this.isVirtualMode) {
      return absPath;
    }
    const rel = path
      .relative(this.rootDirPath, absPath)
      .split(path.sep)
      .join("/");
    return `/${rel}`;
  }

  private async walkPrunedFiles(startAbsDir: string): Promise<
    Array<{
      absPath: string;
      relToRoot: string;
      relToStart: string;
      size: number;
      mtimeIso: string;
    }>
  > {
    const results: Array<{
      absPath: string;
      relToRoot: string;
      relToStart: string;
      size: number;
      mtimeIso: string;
    }> = [];
    const stack: string[] = [startAbsDir];

    while (stack.length > 0) {
      const currentDir = stack.pop()!;
      let entries;
      try {
        entries = await readdir(currentDir, { withFileTypes: true });
      } catch {
        continue;
      }

      for (const entry of entries) {
        if (entry.isSymbolicLink()) {
          continue;
        }
        const absPath = path.join(currentDir, entry.name);
        const relToRoot = path
          .relative(this.rootDirPath, absPath)
          .split(path.sep)
          .join("/");

        if (entry.isDirectory()) {
          if (this.shouldPruneDirectory(relToRoot, entry.name)) {
            continue;
          }
          stack.push(absPath);
          continue;
        }

        if (!entry.isFile()) {
          continue;
        }
        if (this.openWikiIgnore.ignores(relToRoot, false)) {
          continue;
        }

        try {
          const fileStat = await stat(absPath);
          if (!fileStat.isFile()) {
            continue;
          }
          const relToStart = path
            .relative(startAbsDir, absPath)
            .split(path.sep)
            .join("/");
          results.push({
            absPath,
            relToRoot,
            relToStart,
            size: fileStat.size,
            mtimeIso: fileStat.mtime.toISOString(),
          });
        } catch {
          continue;
        }
      }
    }

    return results;
  }

  private grepWithRipgrepPruned(
    pattern: string,
    baseFull: string,
    includeGlob: string | null,
  ): Promise<Array<{ path: string; line: number; text: string }> | null> {
    return new Promise((resolve) => {
      const args = ["--json", "-F"];
      for (const dir of this.scanExcludeDirSet) {
        args.push("--glob", `!**/${dir}/**`);
      }
      if (includeGlob) {
        args.push("--glob", includeGlob);
      }
      args.push("--", pattern, baseFull);

      const proc = spawn("rg", args, { timeout: 30_000 });
      let output = "";
      proc.stdout.on("data", (chunk: Buffer) => {
        output += chunk.toString("utf8");
      });
      proc.on("error", () => resolve(null));
      proc.on("close", (code) => {
        if (code !== 0 && code !== 1) {
          resolve(null);
          return;
        }
        const matches: Array<{ path: string; line: number; text: string }> =
          [];
        for (const line of output.split("\n")) {
          if (!line.trim()) continue;
          try {
            const parsed = JSON.parse(line) as {
              type?: string;
              data?: {
                path?: { text?: string };
                line_number?: number;
                lines?: { text?: string };
              };
            };
            if (parsed.type !== "match") continue;
            const fileText = parsed.data?.path?.text;
            const lineNum = parsed.data?.line_number;
            if (!fileText || lineNum === undefined) continue;
            const resolvedFile = path.resolve(fileText);
            const rel = path.relative(this.rootDirPath, resolvedFile);
            if (rel.startsWith("..") || path.isAbsolute(rel)) continue;
            matches.push({
              path: this.toResultPath(resolvedFile),
              line: lineNum,
              text: parsed.data?.lines?.text?.replace(/\n$/u, "") ?? "",
            });
          } catch {
            continue;
          }
        }
        resolve(matches);
      });
    });
  }

  private async grepWalkFallback(
    pattern: string,
    baseFull: string,
    includeGlob: string | null,
  ): Promise<Array<{ path: string; line: number; text: string }>> {
    const baseStat = await stat(baseFull);
    const files = baseStat.isDirectory()
      ? await this.walkPrunedFiles(baseFull)
      : [
          {
            absPath: baseFull,
            relToRoot: path
              .relative(this.rootDirPath, baseFull)
              .split(path.sep)
              .join("/"),
            relToStart: path.basename(baseFull),
            size: baseStat.size,
            mtimeIso: baseStat.mtime.toISOString(),
          },
        ];
    const globMatcher = includeGlob ? compileGlobPattern(includeGlob) : null;
    const matches: Array<{ path: string; line: number; text: string }> = [];

    for (const file of files) {
      if (file.size > this.maxScanFileBytes) continue;
      if (
        globMatcher &&
        !globMatcher.test(path.basename(file.absPath)) &&
        !globMatcher.test(file.relToStart)
      ) {
        continue;
      }
      try {
        const handle = await fsOpen(file.absPath, "r");
        try {
          const probe = Buffer.alloc(Math.min(512, file.size));
          if (probe.length > 0) {
            await handle.read(probe, 0, probe.length, 0);
            if (probe.includes(0)) continue;
          }
        } finally {
          await handle.close();
        }
        const content = await readFile(file.absPath, "utf8");
        const lines = content.split("\n");
        const resultPath = this.toResultPath(file.absPath);
        for (let i = 0; i < lines.length; i += 1) {
          if (lines[i].includes(pattern)) {
            matches.push({ path: resultPath, line: i + 1, text: lines[i] });
          }
        }
      } catch {
        continue;
      }
    }

    return matches;
  }

  /**
   * Determines whether a path is reserved Claims state for this output mode.
   *
   * @param filePath - Candidate virtual path.
   * @returns Whether the repository Claims boundary applies.
   */
  private isClaimsPath(filePath: string): boolean {
    return this.outputMode === "repository" && isClaimsStatePath(filePath);
  }

  /**
   * Resolves search-relative glob results before checking Claims ownership.
   *
   * @param filePath - Path returned by the underlying discovery operation.
   * @param searchPath - Virtual discovery root.
   * @returns Whether the discovered entry belongs to Claims state.
   */
  private isClaimsDiscoveryPath(
    filePath: string,
    searchPath?: string,
  ): boolean {
    if (this.isClaimsPath(filePath)) {
      return true;
    }
    if (!searchPath || searchPath === "/") {
      return false;
    }

    return this.isClaimsPath(
      path.posix.join(searchPath.replaceAll("\\", "/"), filePath),
    );
  }

  /**
   * Whether writing to a path is disallowed, combining the `.openwikiignore`
   * exclusion and the docs-only confinement checks that {@link write} and
   * {@link edit} apply. Used by batch write paths that cannot short-circuit on a
   * single error message.
   */
  private isWriteBlocked(filePath: string): boolean {
    return (
      this.openWikiIgnore.ignores(filePath) ||
      this.isClaimsPath(filePath) ||
      this.getDocsOnlyWriteError(filePath) !== null
    );
  }
}

/**
 * Carries a successful mutation's file path into the ToolMessage metadata used by the validator.
 */
function markMutation<Result extends WriteResult | EditResult | DeleteResult>(
  result: Result,
  filePath: string,
): Result {
  const mutableResult = result as Result & {
    metadata?: Record<string, unknown>;
  };
  if (!result.error) {
    mutableResult.metadata = {
      ...mutableResult.metadata,
      [MUTATION_PATH_METADATA_KEY]: result.path ?? filePath,
    };
  }
  return mutableResult;
}

/**
 * Determines whether a virtual path resolves inside OpenWiki-owned Claims state.
 *
 * @param filePath - Candidate virtual repository path.
 * @returns Whether the normalized path is the Claims directory or its descendant.
 */
export function isClaimsStatePath(filePath: string): boolean {
  const normalized = path.posix
    .normalize(filePath.replaceAll("\\", "/"))
    .toLowerCase();
  const absolute = normalized.startsWith("/") ? normalized : `/${normalized}`;

  return (
    absolute === "/openwiki/.claims" ||
    absolute.startsWith("/openwiki/.claims/")
  );
}

/**
 * Whether a path resolves to somewhere inside the `openwiki/` docs tree.
 *
 * The path is canonicalized (backslashes, leading slashes, and `.`/`..`
 * segments collapsed) before the prefix check so a path such as
 * `/openwiki/../AGENTS.md` cannot escape the confinement.
 */
export function isOpenWikiDocsPath(filePath: string): boolean {
  const slashed = filePath.trim().replace(/\\/gu, "/");
  // Collapse `..`/`.` segments before the prefix check so a path like
  // "/openwiki/../AGENTS.md" cannot escape the openwiki/ confinement.
  const normalized = path.posix.normalize(`/${slashed.replace(/^\/+/u, "")}`);
  const virtualPath = normalized.replace(/^\/+/u, "");

  return (
    virtualPath === OPEN_WIKI_DIR || virtualPath.startsWith(`${OPEN_WIKI_DIR}/`)
  );
}

/**
 * Converts a model-facing path into one canonical absolute virtual path.
 *
 * @param filePath - Relative, absolute, or backslash-separated virtual path.
 * @returns Canonical absolute POSIX virtual path.
 */
function normalizeVirtualPath(filePath: string): string {
  const slashed = filePath.trim().replaceAll("\\", "/");
  return path.posix.normalize(`/${slashed.replace(/^\/+/, "")}`);
}

/**
 * Whether a shell command is on the {@link allowedShellCommands} allowlist.
 */
function isAllowedShellCommand(command: string): boolean {
  const trimmedCommand = command.trim();

  return allowedShellCommands.some((allowedCommand) =>
    allowedCommand.test(trimmedCommand),
  );
}
