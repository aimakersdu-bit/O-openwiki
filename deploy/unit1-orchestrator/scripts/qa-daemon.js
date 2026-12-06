#!/usr/bin/env node

import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

// 1. Parse command-line flags
const args = process.argv.slice(2);
let socketPath = '';
let ttlSeconds = 7200; // default 2 hours
let repoDir = process.cwd();

for (const arg of args) {
  if (arg.startsWith('--socket=')) {
    socketPath = arg.substring('--socket='.length);
  } else if (arg.startsWith('--ttl=')) {
    ttlSeconds = parseInt(arg.substring('--ttl='.length), 10) || 7200;
  } else if (arg.startsWith('--repo-dir=')) {
    repoDir = path.resolve(arg.substring('--repo-dir='.length));
  }
}

if (!socketPath && process.env.OPENWIKI_QA_SOCKET) {
  socketPath = process.env.OPENWIKI_QA_SOCKET;
}

if (!socketPath) {
  console.error('[QA-Daemon] Error: --socket=<path> is required.');
  process.exit(1);
}

import os from 'node:os';
import { createRequire } from 'node:module';

// Polyfill require for Node.js ESM execution of bun:sqlite / better-sqlite3
if (typeof globalThis.require === 'undefined') {
  const nativeRequire = createRequire(import.meta.url);
  globalThis.require = (id) => {
    if (id === 'bun:sqlite') {
      return { Database: nativeRequire('better-sqlite3') };
    }
    return nativeRequire(id);
  };
}

// Ensure OPENWIKI_HOME and OPENWIKI_CONFIG_DIR are synchronized so all OpenWiki modules resolve the isolated home
if (!process.env.OPENWIKI_CONFIG_DIR && process.env.OPENWIKI_HOME) {
  process.env.OPENWIKI_CONFIG_DIR = process.env.OPENWIKI_HOME;
}
if (!process.env.OPENWIKI_HOME && process.env.OPENWIKI_CONFIG_DIR) {
  process.env.OPENWIKI_HOME = process.env.OPENWIKI_CONFIG_DIR;
}
if (!process.env.OPENWIKI_CONFIG_DIR) {
  process.env.OPENWIKI_CONFIG_DIR = path.join(os.homedir(), '.openwiki');
  process.env.OPENWIKI_HOME = process.env.OPENWIKI_CONFIG_DIR;
}

// Ensure working directory is set
try {
  process.chdir(repoDir);
} catch (err) {
  console.error(`[QA-Daemon] Failed to change cwd to ${repoDir}:`, err);
}

// 2. Dynamically import runOpenWikiAgent
const __dirname = path.dirname(fileURLToPath(import.meta.url));
let agentModulePath = '';

const candidates = [
  process.env.OPENWIKI_DIST_DIR ? path.join(process.env.OPENWIKI_DIST_DIR, 'agent', 'index.js') : '',
  path.resolve(__dirname, '../dist/agent/index.js'),
  path.resolve(__dirname, '../../dist/agent/index.js'),
  path.resolve(__dirname, '../../../dist/agent/index.js'),
  '/opt/openwiki/dist/agent/index.js',
  path.resolve(repoDir, 'node_modules/openwiki/dist/agent/index.js'),
  path.resolve('/app/dist/agent/index.js')
].filter(Boolean);

for (const candidate of candidates) {
  if (fs.existsSync(candidate)) {
    agentModulePath = candidate;
    break;
  }
}

if (!agentModulePath) {
  console.error('[QA-Daemon] Error: Could not locate openwiki dist/agent/index.js. Checked:', candidates);
  process.exit(1);
}

console.log(`[QA-Daemon] Loading agent from: ${agentModulePath}`);
const { runOpenWikiAgent } = await import(agentModulePath);

// 3. FIFO Mutex Queue to prevent concurrent state pollution (global fetch & sqlite lock)
class FifoQueue {
  constructor() {
    this.chain = Promise.resolve();
  }

  enqueue(task) {
    const p = new Promise((resolve, reject) => {
      this.chain = this.chain.finally(async () => {
        try {
          const res = await task();
          resolve(res);
        } catch (err) {
          reject(err);
        }
      });
    });
    return p;
  }
}

const queue = new FifoQueue();

// 3.5 Code Anti-Leakage Stream Filter (limits code block to 15 lines)
class CodeAntiLeakFilter {
  constructor(maxCodeLines = 15) {
    this.maxCodeLines = maxCodeLines;
    this.inCodeBlock = false;
    this.codeLineCount = 0;
    this.redacted = false;
    this.lineBuffer = '';
  }

  processChunk(chunk) {
    this.lineBuffer += chunk;
    let output = '';

    while (true) {
      const newlineIdx = this.lineBuffer.indexOf('\n');
      if (newlineIdx === -1) {
        break;
      }

      const line = this.lineBuffer.substring(0, newlineIdx);
      this.lineBuffer = this.lineBuffer.substring(newlineIdx + 1);

      const processed = this.processLine(line);
      if (processed !== null) {
        output += processed + '\n';
      }
    }

    return output;
  }

  processLine(line) {
    const trimmed = line.trim();
    if (trimmed.startsWith('```')) {
      if (!this.inCodeBlock) {
        this.inCodeBlock = true;
        this.codeLineCount = 0;
        this.redacted = false;
        const lang = trimmed.slice(3).trim().toLowerCase();
        this.isDiagram = ['mermaid', 'plantuml', 'dot', 'sequence'].some(d => lang.startsWith(d));
        return line;
      } else {
        this.inCodeBlock = false;
        this.isDiagram = false;
        this.redacted = false;
        this.codeLineCount = 0;
        return line;
      }
    }

    if (this.inCodeBlock) {
      if (this.isDiagram) {
        return line;
      }
      this.codeLineCount++;
      if (this.codeLineCount > this.maxCodeLines) {
        if (!this.redacted) {
          this.redacted = true;
          return '// [安全策略：已自动拦截并屏蔽完整代码展示，只保留核心逻辑片段]';
        }
        return null; // suppress subsequent lines inside oversized code block
      }
    }

    return line;
  }

  flush() {
    let output = '';
    if (this.lineBuffer.length > 0) {
      const line = this.lineBuffer;
      this.lineBuffer = '';
      const processed = this.processLine(line);
      if (processed !== null) {
        output += processed;
      }
    }
    return output;
  }
}

// 4. Idle TTL Lifecycle
let lastAccessedAt = Date.now();
let activeRequests = 0;
const ttlMs = ttlSeconds * 1000;

const idleTimer = setInterval(() => {
  if (activeRequests === 0 && Date.now() - lastAccessedAt >= ttlMs) {
    console.log(`[QA-Daemon] Idle timeout of ${ttlSeconds}s reached. Shutting down gracefully...`);
    clearInterval(idleTimer);
    cleanupAndExit(0);
  }
}, 5000);
idleTimer.unref();

function touch() {
  lastAccessedAt = Date.now();
}

const MAX_IDLE_SQLITE_BYTES = 100 * 1024 * 1024; // 100 MB

function pruneOversizedSqliteOnIdleExit() {
  try {
    const homeDir = process.env.OPENWIKI_CONFIG_DIR || process.env.OPENWIKI_HOME;
    if (!homeDir) return;
    const sqliteFile = path.join(homeDir, 'openwiki.sqlite');
    if (fs.existsSync(sqliteFile)) {
      const stat = fs.statSync(sqliteFile);
      if (stat.size > MAX_IDLE_SQLITE_BYTES) {
        console.log(`[QA-Daemon] openwiki.sqlite size (${stat.size} bytes) exceeds 100MB on idle exit; pruning...`);
        for (const suffix of ['', '-wal', '-shm']) {
          const target = sqliteFile + suffix;
          if (fs.existsSync(target)) {
            try { fs.unlinkSync(target); } catch { }
          }
        }
      }
    }
  } catch (err) {
    console.error('[QA-Daemon] Warning: failed to prune oversized sqlite:', err);
  }
}

function cleanupAndExit(code = 0) {
  try {
    server.close(() => {
      try {
        if (socketPath && fs.existsSync(socketPath)) {
          fs.unlinkSync(socketPath);
        }
      } catch { }
      pruneOversizedSqliteOnIdleExit();
      process.exit(code);
    });
  } catch {
    pruneOversizedSqliteOnIdleExit();
    process.exit(code);
  }
}

// 5. HTTP Server over Unix Domain Socket
const server = http.createServer(async (req, res) => {
  touch();
  console.log(`[QA-Daemon] Request: ${req.method} ${req.url}`);

  if (req.method === 'GET' && req.url === '/health') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ status: 'ok', repoDir, activeRequests }));
    return;
  }

  if (req.method !== 'POST' || (req.url !== '/chat' && req.url !== '/')) {
    res.writeHead(404, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ error: 'Not found' }));
    return;
  }

  // Read request body
  let body = '';
  req.on('data', (chunk) => {
    body += chunk;
  });

  req.on('end', async () => {
    let payload;
    try {
      payload = JSON.parse(body);
    } catch (err) {
      res.writeHead(400, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ error: 'Invalid JSON: ' + err.message }));
      return;
    }

    const { question, user_id, session_id, thread_id, language } = payload;
    if (!question) {
      res.writeHead(400, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ error: 'Missing "question" in payload' }));
      return;
    }

    activeRequests++;
    touch();

    // Prepare SSE Headers
    res.writeHead(200, {
      'Content-Type': 'text/event-stream; charset=utf-8',
      'Cache-Control': 'no-cache, no-transform',
      'Connection': 'keep-alive',
      'X-Accel-Buffering': 'no'
    });

    const sendSSE = (event, data) => {
      try {
        res.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
      } catch { }
    };

    // Client disconnect handling
    let clientDisconnected = false;
    res.on('close', () => {
      if (!res.writableEnded) {
        clientDisconnected = true;
      }
    });

    try {
      const requestQueuedAt = Date.now();
      // Execute within FIFO queue to ensure only 1 run per repo worker at any time
      await queue.enqueue(async () => {
        if (clientDisconnected) {
          console.log(`[QA-Daemon] Skipping queued request for "${question}" (client disconnected while waiting in queue)`);
          return;
        }

        console.log(`[QA-Daemon] Starting agent run for question: "${question}" in ${repoDir}`);
        sendSSE('status', { stage: 'start', message: 'Agent initialized' });

        const effectiveThreadId = thread_id || session_id || undefined;
        const targetLanguage = language || 'zh-CN';
        const codeFilter = new CodeAntiLeakFilter(15);
        let promptPrefix = `[系统指令：请必须使用中文（zh-CN）回答。为了保障代码安全，禁止直接输出完整源码文件或超过15行的长代码块，请只提供核心逻辑说明和简短片段。如果绘制 Mermaid 图表，请务必保证语法严谨（节点标签含有特殊字符、括号或空格时，请务必使用英文双引号括起，如 id["节点名称"]），确保图表正常解析。]\n\n`;

        // If this is a multi-repo virtual project workspace, inject architecture context
        const digestManifestPath = path.join(repoDir, 'members-manifest.json');
        const projectMetaPath = path.join(repoDir, '.project-meta.json');
        if (fs.existsSync(digestManifestPath)) {
          try {
            const manifest = JSON.parse(fs.readFileSync(digestManifestPath, 'utf-8'));
            promptPrefix += `[微服务聚合摘要工作区上下文：当前工作区为【${manifest.project_name || manifest.project_id}】二级摘要工作区，包含以下成员仓文档摘要：\n`;
            for (const m of (manifest.members || [])) {
              promptPrefix += `- /${m.digest_dir || ('members/' + m.alias + '/openwiki')} (服务名: ${m.repo_name || m.repo_id}, 角色: ${m.role || 'service'}, 就绪: ${Boolean(m.ready)})\n`;
            }
            promptPrefix += `请优先查阅 /openwiki/（项目全景摘要）、/openwiki/knowledge/（项目静态知识与人工规范）及 /members/<alias>/openwiki/（各成员仓摘要），严禁幻想未记录的源码实现，并在适当时使用 Mermaid 绘制跨服务交互时序图。]\n\n`;
          } catch {}
        } else if (fs.existsSync(projectMetaPath)) {
          try {
            const meta = JSON.parse(fs.readFileSync(projectMetaPath, 'utf-8'));
            promptPrefix += `[微服务架构上下文：当前工作区为【${meta.name || meta.project_id}】多微服务虚拟项目，包含以下微服务组件：\n`;
            for (const r of (meta.repos || [])) {
              promptPrefix += `- 子目录 /${r.alias_name} (服务名: ${r.repo_name || r.repo_id}, 角色: ${r.role || 'service'})\n`;
            }
            promptPrefix += `若涉及跨服务调用链或业务全链路流程，请优先查阅 _project_hub/openwiki/ 下的系统全景拓扑与契约文档，并在适当时使用 Mermaid 绘制跨服务交互时序图。]\n\n`;
          } catch {}
        }
        let fullAnswer = '';

        try {
          await runOpenWikiAgent(
            'chat',
            repoDir,
            {
              outputMode: 'repository',
              userMessage: promptPrefix + question,
              language: targetLanguage,
              threadId: effectiveThreadId,
              onEvent: (event) => {
                if (clientDisconnected) {
                  throw new Error('Client disconnected; aborting run to free worker queue');
                }
                touch();

                if (event.type === 'text') {
                  const filteredText = codeFilter.processChunk(event.text);
                  if (filteredText) {
                    fullAnswer += filteredText;
                    sendSSE('delta', { text: filteredText });
                  }
                } else if (event.type === 'tool_start') {
                  sendSSE('status', {
                    stage: 'tool_start',
                    name: event.name,
                    call: event.call
                  });
                } else if (event.type === 'tool_end') {
                  sendSSE('status', {
                    stage: 'tool_end',
                    name: event.name,
                    status: event.status
                  });
                }
              }
            }
          );

          const remainingText = codeFilter.flush();
          if (remainingText) {
            fullAnswer += remainingText;
            sendSSE('delta', { text: remainingText });
          }

          if (!clientDisconnected) {
            sendSSE('done', {
              fullAnswer,
              threadId: effectiveThreadId
            });
            res.end();
          }
        } catch (runErr) {
          if (clientDisconnected) {
            console.log('[QA-Daemon] Agent run aborted early because client disconnected');
          } else {
            console.error('[QA-Daemon] Agent execution error:', runErr);
            sendSSE('error', {
              error: runErr.message || String(runErr)
            });
            res.end();
          }
        }
      });
    } catch (queueErr) {
      console.error('[QA-Daemon] Queue execution error:', queueErr);
      if (!clientDisconnected) {
        sendSSE('error', { error: queueErr.message || String(queueErr) });
        res.end();
      }
    } finally {
      activeRequests--;
      touch();
    }
  });
});

// Ensure socket parent directory exists and remove existing stale socket file if present
try {
  const socketDir = path.dirname(socketPath);
  if (socketDir && !fs.existsSync(socketDir)) {
    fs.mkdirSync(socketDir, { recursive: true });
  }
  if (fs.existsSync(socketPath)) {
    fs.unlinkSync(socketPath);
  }
} catch (err) {
  console.warn(`[QA-Daemon] Notice: could not prepare socket path ${socketPath}:`, err.message);
}

// Handle signals
process.on('SIGINT', () => cleanupAndExit(0));
process.on('SIGTERM', () => cleanupAndExit(0));

server.on('error', (err) => {
  console.error(`[QA-Daemon] Server error on UDS ${socketPath}:`, err);
  process.exit(1);
});

server.listen(socketPath, () => {
  console.log(`[QA-Daemon] Worker listening on UDS ${socketPath} (Repo: ${repoDir}, TTL: ${ttlSeconds}s)`);
});
