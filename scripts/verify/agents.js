// Real-agent checks for scripts/verify.sh. Usage: node agents.js <bin-dir> <work-dir>
//
// Starts a dummy HTTP MCP server (records request headers) and a fake model
// endpoint, then launches each pinned agent with an unwanted MCP server in the
// agent's own config. Agents run with an empty environment (like env -i) and a
// throwaway HOME. The model call is expected to fail: the check looks at which
// servers started, not at the exit code.
//
// Every check runs three ways: baseline (no ccodolo settings, the unwanted
// servers must start), with ccodolo (the real extensions.Plan and Apply, run
// through the plan helper), and with the blocking arguments removed (the check
// must then fail). Only Claude Code has the last two so far; the others print
// NOT RUN.
'use strict';
const fs = require('fs');
const http = require('http');
const path = require('path');
const { spawn, spawnSync } = require('child_process');

const [binDir, workDir] = process.argv.slice(2);
const stdioServer = path.join(__dirname, 'mcp-stdio.js');
const TIMEOUT_MS = 60000;
const results = [];
const planBin = process.argv[4];
const VERIFY_TOKEN = 'verify-token-' + process.pid;
const PROMPT = 'ccodolo-verify-prompt';

function report(status, name, reason) {
  results.push(status);
  console.log(`${status.padEnd(7)} ${name}${reason ? ' - ' + reason : ''}`);
}

// Fake model: every request fails fast with a 400. The request bodies are
// kept in s.bodies, so a check can see that a prompt arrived.
function fakeModel() {
  return new Promise((resolve) => {
    const bodies = [];
    const s = http.createServer((req, res) => {
      let b = '';
      req.on('data', (d) => { b += d; });
      req.on('end', () => bodies.push(b));
      res.statusCode = 400;
      res.setHeader('content-type', 'application/json');
      res.end('{"error":{"message":"fake","type":"invalid_request_error"}}');
    });
    s.bodies = bodies;
    s.listen(0, '127.0.0.1', () => resolve(s));
  });
}

// Dummy streamable-HTTP MCP server. Writes <dir>/<prefix>http.marker on the first
// request and appends each request's headers to <dir>/http-headers.jsonl.
function dummyHttpServer(prefix = '') {
  const state = { dir: null };
  const server = http.createServer((req, res) => {
    let body = '';
    req.on('data', (d) => { body += d; });
    req.on('end', () => {
      if (state.dir) {
        fs.writeFileSync(path.join(state.dir, prefix + 'http.marker'), 'started');
        fs.appendFileSync(path.join(state.dir, prefix + 'http-headers.jsonl'), JSON.stringify(req.headers) + '\n');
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
    cfg: ({ home, repo, node, stdio, httpUrl }) => {
      // A server the repository defines.
      write(path.join(repo, '.mcp.json'), JSON.stringify({
        mcpServers: { 'unwanted-repo': { command: node, args: [stdioServer, path.join(path.dirname(home), 'repo.marker')] } },
      }));
      write(path.join(home, '.claude.json'), JSON.stringify({
        mcpServers: {
          'unwanted-stdio': { command: node, args: [stdioServer, stdio] },
          'unwanted-http': { type: 'http', url: httpUrl, headers: { 'X-Verify': 'claude' } },
        },
      }));
    },
    cmd: ({ modelUrl, prompt }, extra) => ['claude', ['--dangerously-skip-permissions', ...extra, '-p', prompt || 'hi'], {
      ANTHROPIC_API_KEY: 'x', ANTHROPIC_BASE_URL: modelUrl, CLAUDE_CODE_MAX_RETRIES: '0',
      VERIFY_TOKEN: VERIFY_TOKEN, VERIFY_VAR: 'v',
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

function exists(file) {
  return fs.existsSync(file);
}

function markerText(file) {
  return exists(file) ? fs.readFileSync(file, 'utf8') : null;
}

// Which dummy servers started, by name.
function startedServers(dir) {
  const names = { stdio: 'stdio.marker', http: 'http.marker', repo: 'repo.marker', 'listed-stdio': 'listed-stdio.marker', 'listed-http': 'listed-http.marker', p1: 'p1.marker', p2: 'p2.marker' };
  return Object.keys(names).filter((n) => exists(path.join(dir, names[n])));
}

function clearMarkers(dir) {
  for (const f of fs.readdirSync(dir)) {
    if (f.endsWith('.marker') || f.endsWith('.jsonl')) fs.rmSync(path.join(dir, f));
  }
}

// Claude Code scenarios. Each one writes a ccodolo.toml into the project
// directory (which is also HOME, as in the container, where the project's
// .claude is /home/coder/.claude), runs the real extensions.Plan and Apply
// through the plan helper, and starts the real claude with the result.
//   toml(ctx)    the ccodolo.toml text
//   strip(arg)   true for the arguments that do the blocking (the third run drops them)
//   check(info)  null when the outcome is right, else why not
const UNWANTED = ['stdio', 'http', 'repo'];
const claudeScenarios = {
  mcp: {
    toml: (c) => tomlFor(c, { mcp: ['listed-stdio', 'listed-http'] }),
    strip: (a) => a === '--strict-mcp-config',
    check: ({ started, dir, model }) => {
      const extra = started.filter((n) => !['listed-stdio', 'listed-http'].includes(n));
      if (extra.length) return `these should not have started: ${extra.join(', ')}`;
      if (started.length !== 2) return `listed servers started: [${started.join(', ')}]`;
      return null;
    },
    // Only with ccodolo: what the listed servers received.
    extra: ({ dir, model }) => {
      const stdio = markerText(path.join(dir, 'listed-stdio.marker'));
      if (!stdio || !stdio.includes('VERIFY_VAR=set')) return `the stdio server did not get VERIFY_VAR from the container environment (marker: ${stdio})`;
      const lines = (markerText(path.join(dir, 'listed-http-headers.jsonl')) || '').trim().split('\n').filter(Boolean);
      if (!lines.some((l) => JSON.parse(l).authorization === `Bearer ${VERIFY_TOKEN}`)) return 'the bearer token did not arrive in the Authorization header';
      if (!model.bodies.some((b) => b.includes(PROMPT))) return 'the prompt after the ccodolo arguments did not reach the model';
      return null;
    },
  },
  'mcp-empty': {
    toml: (c) => tomlFor(c, { mcp: [] }),
    strip: (a) => a === '--strict-mcp-config',
    check: ({ started }) => (started.length ? `servers started: ${started.join(', ')}` : null),
  },
  plugins: {
    toml: (c) => tomlFor(c, { plugins: ['p1@mk'] }),
    strip: (a) => a.startsWith('--settings='),
    check: ({ started }) => (started.includes('p1') && !started.includes('p2') ? null : `plugin servers started: [${started.filter((n) => n[0] === 'p').join(', ')}], want only p1`),
  },
  'plugins-empty': {
    toml: (c) => tomlFor(c, { plugins: [] }),
    strip: (a) => a.startsWith('--settings='),
    check: ({ started }) => (started.some((n) => n[0] === 'p') ? `plugin servers started: ${started.filter((n) => n[0] === 'p').join(', ')}` : null),
  },
  connectors: {
    // account_connectors = true: no strict mode, servers are denied by name.
    toml: (c) => tomlFor(c, { mcp: ['listed-stdio'], connectors: true }),
    strip: (a) => a.startsWith('--settings='),
    check: ({ started }) => {
      const bad = started.filter((n) => UNWANTED.includes(n));
      if (bad.length) return `denied servers started: ${bad.join(', ')}`;
      return started.includes('listed-stdio') ? null : 'the listed server did not start';
    },
  },
};

function tomlFor(c, { mcp, plugins, connectors }) {
  const q = JSON.stringify;
  const lines = [];
  if (mcp) lines.push(`mcp = [${mcp.map(q).join(', ')}]`);
  if (plugins) lines.push(`plugins = [${plugins.map(q).join(', ')}]`);
  if (connectors) lines.push('account_connectors = true');
  lines.push('passthrough_vars = ["VERIFY_TOKEN", "VERIFY_VAR"]');
  lines.push(
    '[mcp_servers.listed-stdio]', `command = ${q(c.node)}`, `args = [${q(stdioServer)}, ${q(path.join(c.dir, 'listed-stdio.marker'))}, "VERIFY_VAR"]`, 'env_vars = ["VERIFY_VAR"]',
    '[mcp_servers.listed-http]', `url = ${q(c.listedUrl)}`, 'bearer_token_env = "VERIFY_TOKEN"', '');
  return lines.join('\n');
}

// Two plugins, each with an MCP server of its own, installed into the project's
// Claude directory the way a user would.
async function installPlugins(c, a, env) {
  const mk = path.join(c.dir, 'mk');
  write(path.join(mk, '.claude-plugin', 'marketplace.json'), JSON.stringify({ name: 'mk', owner: { name: 'x' }, plugins: [{ name: 'p1', source: './p1' }, { name: 'p2', source: './p2' }] }));
  for (const p of ['p1', 'p2']) {
    write(path.join(mk, p, '.claude-plugin', 'plugin.json'), JSON.stringify({ name: p, version: '1.0.0' }));
    write(path.join(mk, p, '.mcp.json'), JSON.stringify({ mcpServers: { [p]: { command: c.node, args: [stdioServer, path.join(c.dir, p + '.marker')] } } }));
  }
  for (const args of [['plugin', 'marketplace', 'add', mk], ['plugin', 'install', 'p1@mk'], ['plugin', 'install', 'p2@mk']]) {
    const { rc, out } = await launch('claude', args, env, c.repo);
    if (rc !== 0) return `claude ${args.slice(0, 3).join(' ')} failed (rc=${rc}): ${out.trim().slice(-200)}`;
  }
  return null;
}

async function claudeChecks(c, a, model, state, listedState) {
  if (!planBin || !exists(planBin)) {
    for (const s of ['with-ccodolo', 'blocking-removed']) report('NOT RUN', `agents/claude/${s}`, 'the plan helper was not built (is go installed?)');
    return;
  }
  const baseEnv = { HOME: c.home, PATH: process.env.PATH, TERM: 'xterm' };
  const failure = await installPlugins(c, a, { ...baseEnv, ...a.cmd(c, [])[2] });
  if (failure) {
    report('FAIL', 'agents/claude/with-ccodolo', failure);
    return;
  }
  for (const [name, sc] of Object.entries(claudeScenarios)) {
    const plan = () => {
      for (const f of ['.claude/ccodolo-mcp.json']) fs.rmSync(path.join(c.home, f), { force: true });
      write(path.join(c.home, 'ccodolo.toml'), sc.toml(c));
      const r = spawnSync(planBin, ['-agent', 'claude', '-project', c.home, '-workdir', c.repo, '-home', c.home], { env: { PATH: process.env.PATH }, encoding: 'utf8' });
      if (r.status !== 0) return { error: `plan helper failed: ${r.stderr.trim().slice(-300)}` };
      return JSON.parse(r.stdout);
    };
    const run = async (strip) => {
      const planned = plan();
      if (planned.error) return { error: planned.error };
      const args = planned.args.filter((x) => !(strip && sc.strip(x)));
      if (strip && args.length === planned.args.length) return { error: `no argument matched the blocking filter in ${JSON.stringify(planned.args)}` };
      clearMarkers(c.dir);
      model.bodies.length = 0;
      const [bin, cargs, extraEnv] = a.cmd({ ...c, prompt: PROMPT }, args);
      const { rc, out } = await launch(bin, cargs, { ...baseEnv, ...extraEnv }, c.repo);
      const started = startedServers(c.dir);
      return { started, rc, out };
    };

    const info = { dir: c.dir, model };
    const withCc = await run(false);
    if (withCc.error) {
      report('FAIL', `agents/claude/with-ccodolo/${name}`, withCc.error);
    } else {
      Object.assign(info, withCc);
      const why = sc.check(info) || (sc.extra ? sc.extra(info) : null);
      if (why) report('FAIL', `agents/claude/with-ccodolo/${name}`, `${why}. Output: ${withCc.out.trim().split('\n').slice(-2).join(' | ').slice(0, 200)}`);
      else report('PASS', `agents/claude/with-ccodolo/${name}`, `started [${withCc.started.join(', ')}]`);
    }

    // The same launch with the blocking arguments removed must fail the check,
    // or the check could not catch a regression.
    const without = await run(true);
    if (without.error) {
      report('FAIL', `agents/claude/blocking-removed/${name}`, without.error);
    } else if (sc.check({ ...info, ...without })) {
      report('PASS', `agents/claude/blocking-removed/${name}`, 'the check fails without the blocking arguments, as it should');
    } else {
      report('FAIL', `agents/claude/blocking-removed/${name}`, 'the check still passed with the blocking arguments removed, so it proves nothing');
    }
  }
}

async function main() {
  const model = await fakeModel();
  const { server: httpServer, state } = await dummyHttpServer();
  const { server: listedServer, state: listedState } = await dummyHttpServer('listed-');
  const modelUrl = `http://127.0.0.1:${model.address().port}`;
  const httpUrl = `http://127.0.0.1:${httpServer.address().port}/mcp`;
  const listedUrl = `http://127.0.0.1:${listedServer.address().port}/mcp`;
  const only = process.env.CCODOLO_VERIFY_ONLY ? process.env.CCODOLO_VERIFY_ONLY.split(',') : null;

  for (const [name, a] of Object.entries(agents)) {
    if (only && !only.includes(name)) continue;
    const dir = path.join(workDir, name);
    fs.rmSync(dir, { recursive: true, force: true });
    const ctx = { dir, home: path.join(dir, 'home'), repo: path.join(dir, 'repo'), node: process.execPath, modelUrl, httpUrl, listedUrl, stdio: path.join(dir, 'stdio.marker') };
    fs.mkdirSync(ctx.repo, { recursive: true });
    state.dir = dir;
    listedState.dir = dir;
    a.cfg(ctx);
    const [bin, args, extraEnv] = a.cmd(ctx, []);
    const env = { HOME: ctx.home, PATH: process.env.PATH, TERM: 'xterm', ...extraEnv };
    const { rc, out } = await launch(bin, args, env, ctx.repo);
    const started = [];
    if (exists(ctx.stdio)) started.push('stdio');
    if (exists(path.join(dir, 'http.marker'))) started.push('http');
    const wanted = name === 'claude' ? 3 : 2;
    if (name === 'claude' && exists(path.join(dir, 'repo.marker'))) started.push('repo');
    const label = `agents/${name}/baseline`;
    if (started.length === wanted) {
      report('PASS', label, `unwanted servers in the agent config${name === 'claude' ? ' and the repository' : ''} all started`);
    } else {
      const tail = out.trim().split('\n').slice(-2).join(' | ').slice(0, 200);
      report('FAIL', label, `only [${started.join(', ')}] started (rc=${rc}); the check proves nothing without all ${wanted}. Output: ${tail}`);
    }
    if (name === 'claude') {
      await claudeChecks(ctx, a, model, state, listedState);
    } else {
      report('NOT RUN', `agents/${name}/with-ccodolo`, 'this agent is not implemented yet');
      report('NOT RUN', `agents/${name}/blocking-removed`, 'this agent is not implemented yet');
    }
  }
  model.close();
  httpServer.close();
  listedServer.close();
  process.exit(results.includes('FAIL') ? 1 : 0);
}

main().catch((e) => { console.error(e); process.exit(2); });
