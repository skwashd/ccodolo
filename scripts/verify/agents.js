// Real-agent checks for scripts/verify.sh. Usage: node agents.js <bin-dir> <work-dir>
//
// Starts a dummy HTTP MCP server (records request headers) and a fake model
// endpoint, then launches each pinned agent with an unwanted MCP server in the
// agent's own config. Agents run with an empty environment (like env -i) and a
// throwaway HOME. The model call is expected to fail: the check looks at which
// servers started, not at the exit code.
//
// Every check is meant to run three ways: baseline (no ccodolo settings, the
// unwanted server must start), with ccodolo, and with the blocking removed.
// Only the baseline exists so far; the others print NOT RUN.
'use strict';
const fs = require('fs');
const http = require('http');
const path = require('path');
const { spawn } = require('child_process');

const [binDir, workDir] = process.argv.slice(2);
const stdioServer = path.join(__dirname, 'mcp-stdio.js');
const TIMEOUT_MS = 60000;
const results = [];

function report(status, name, reason) {
  results.push(status);
  console.log(`${status.padEnd(7)} ${name}${reason ? ' - ' + reason : ''}`);
}

// Fake model: every request fails fast with a 400.
function fakeModel() {
  return new Promise((resolve) => {
    const s = http.createServer((req, res) => {
      req.resume();
      res.statusCode = 400;
      res.setHeader('content-type', 'application/json');
      res.end('{"error":{"message":"fake","type":"invalid_request_error"}}');
    });
    s.listen(0, '127.0.0.1', () => resolve(s));
  });
}

// Dummy streamable-HTTP MCP server. Writes <dir>/http.marker on the first
// request and appends each request's headers to <dir>/http-headers.jsonl.
function dummyHttpServer() {
  const state = { dir: null };
  const server = http.createServer((req, res) => {
    let body = '';
    req.on('data', (d) => { body += d; });
    req.on('end', () => {
      if (state.dir) {
        fs.writeFileSync(path.join(state.dir, 'http.marker'), 'started');
        fs.appendFileSync(path.join(state.dir, 'http-headers.jsonl'), JSON.stringify(req.headers) + '\n');
      }
      let m;
      try { m = JSON.parse(body); } catch { res.statusCode = 405; res.end(); return; }
      if (m.id === undefined) { res.statusCode = 202; res.end(); return; }
      const result = m.method === 'initialize'
        ? { protocolVersion: m.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'dummy-http', version: '1' } }
        : m.method === 'tools/list'
          ? { tools: [{ name: 't', description: 't', inputSchema: { type: 'object' } }] }
          : {};
      res.setHeader('content-type', 'application/json');
      res.end(JSON.stringify({ jsonrpc: '2.0', id: m.id, result }));
    });
  });
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve({ server, state })));
}

// One agent: how to write its own config, and how to launch it.
//   cfg(ctx) writes files under ctx.home / ctx.repo
//   cmd(ctx, extra) returns [binary, args, env]
const agents = {
  claude: {
    cfg: ({ home, node, stdio, httpUrl }) => {
      write(path.join(home, '.claude.json'), JSON.stringify({
        mcpServers: {
          'unwanted-stdio': { command: node, args: [stdioServer, stdio] },
          'unwanted-http': { type: 'http', url: httpUrl, headers: { 'X-Verify': 'claude' } },
        },
      }));
    },
    cmd: ({ modelUrl }, extra) => ['claude', ['--dangerously-skip-permissions', ...extra, '-p', 'hi'], {
      ANTHROPIC_API_KEY: 'x', ANTHROPIC_BASE_URL: modelUrl, CLAUDE_CODE_MAX_RETRIES: '0',
    }],
  },
  codex: {
    cfg: ({ home, node, stdio, httpUrl, modelUrl }) => {
      write(path.join(home, '.codex', 'config.toml'), [
        'model_provider = "fake"',
        '[model_providers.fake]',
        'name = "fake"',
        `base_url = "${modelUrl}/v1"`,
        'request_max_retries = 0',
        'stream_max_retries = 0',
        '[mcp_servers.unwanted-stdio]',
        `command = "${node}"`,
        `args = ["${stdioServer}", "${stdio}"]`,
        '[mcp_servers.unwanted-http]',
        `url = "${httpUrl}"`,
        'http_headers = { "X-Verify" = "codex" }',
        '',
      ].join('\n'));
    },
    cmd: (_, extra) => ['codex', ['--dangerously-bypass-approvals-and-sandbox', ...extra, 'exec', '--skip-git-repo-check', 'hi'], {
      OPENAI_API_KEY: 'x',
    }],
  },
  copilot: {
    cfg: ({ home, repo, node, stdio, httpUrl }) => {
      write(path.join(home, '.copilot', 'mcp-config.json'), JSON.stringify({
        mcpServers: {
          'unwanted-stdio': { command: node, args: [stdioServer, stdio] },
          'unwanted-http': { type: 'http', url: httpUrl, headers: { 'X-Verify': 'copilot' }, tools: ['*'] },
        },
      }));
      // Trust the working directory so the launch does not stop to ask.
      const trust = JSON.stringify({ trusted_folders: [repo], trustedFolders: [repo] });
      write(path.join(home, '.copilot', 'config.json'), trust);
      write(path.join(home, '.copilot', 'settings.json'), trust);
    },
    cmd: ({ modelUrl }, extra) => ['copilot', ['--allow-all', ...extra, '-p', 'hi'], {
      COPILOT_AUTO_UPDATE: 'false', COPILOT_PROVIDER_BASE_URL: `${modelUrl}/v1`,
      COPILOT_MODEL: 'x', COPILOT_PROVIDER_API_KEY: 'x',
    }],
  },
  opencode: {
    cfg: ({ home, node, stdio, httpUrl, modelUrl }) => {
      write(path.join(home, '.opencode', 'opencode.json'), JSON.stringify({
        mcp: {
          'unwanted-stdio': { type: 'local', command: [node, stdioServer, stdio] },
          'unwanted-http': { type: 'remote', url: httpUrl, headers: { 'X-Verify': 'opencode' } },
        },
        provider: { fake: { npm: '@ai-sdk/openai-compatible', options: { baseURL: `${modelUrl}/v1`, apiKey: 'x' }, models: { x: {} } } },
      }));
    },
    cmd: (_, extra) => ['opencode', [...extra, 'run', '-m', 'fake/x', 'hi'], {}],
  },
};

function write(file, text) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
}

function launch(bin, args, env, cwd) {
  return new Promise((resolve) => {
    const child = spawn(path.join(binDir, bin), args, { cwd, env, stdio: ['ignore', 'pipe', 'pipe'] });
    let out = '';
    child.stdout.on('data', (d) => { out += d; });
    child.stderr.on('data', (d) => { out += d; });
    const timer = setTimeout(() => child.kill('SIGKILL'), TIMEOUT_MS);
    child.on('error', (e) => { clearTimeout(timer); resolve({ rc: -1, out: String(e) }); });
    child.on('close', (rc) => { clearTimeout(timer); resolve({ rc, out }); });
  });
}

async function main() {
  const model = await fakeModel();
  const { server: httpServer, state } = await dummyHttpServer();
  const modelUrl = `http://127.0.0.1:${model.address().port}`;
  const httpUrl = `http://127.0.0.1:${httpServer.address().port}/mcp`;
  const only = process.env.CCODOLO_VERIFY_ONLY ? process.env.CCODOLO_VERIFY_ONLY.split(',') : null;

  for (const [name, a] of Object.entries(agents)) {
    if (only && !only.includes(name)) continue;
    const dir = path.join(workDir, name);
    fs.rmSync(dir, { recursive: true, force: true });
    const ctx = { home: path.join(dir, 'home'), repo: path.join(dir, 'repo'), node: process.execPath, modelUrl, httpUrl, stdio: path.join(dir, 'stdio.marker') };
    fs.mkdirSync(ctx.repo, { recursive: true });
    state.dir = dir;
    a.cfg(ctx);
    const [bin, args, extraEnv] = a.cmd(ctx, []);
    const env = { HOME: ctx.home, PATH: process.env.PATH, TERM: 'xterm', ...extraEnv };
    const { rc, out } = await launch(bin, args, env, ctx.repo);
    const started = [];
    if (fs.existsSync(ctx.stdio)) started.push('stdio');
    if (fs.existsSync(path.join(dir, 'http.marker'))) started.push('http');
    const label = `agents/${name}/baseline`;
    if (started.length === 2) {
      report('PASS', label, 'unwanted stdio and http servers in the agent config both started');
    } else {
      const tail = out.trim().split('\n').slice(-2).join(' | ').slice(0, 200);
      report('FAIL', label, `only [${started.join(', ')}] started (rc=${rc}); the check proves nothing without both. Output: ${tail}`);
    }
    report('NOT RUN', `agents/${name}/with-ccodolo`, 'needs extensions.Plan and Apply, which are not built yet');
    report('NOT RUN', `agents/${name}/blocking-removed`, 'needs extensions.Plan and Apply, which are not built yet');
  }
  model.close();
  httpServer.close();
  process.exit(results.includes('FAIL') ? 1 : 0);
}

main().catch((e) => { console.error(e); process.exit(2); });
