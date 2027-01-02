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
// must then fail). Claude Code, Codex, Copilot and OpenCode have the last two;
// the others print NOT RUN.
//
// The Codex apps scenario needs a login. There is none here, so it starts a
// fake ChatGPT backend (fakeApps) with a fake auth.json and chatgpt_base_url
// in Codex's config, and a codex_apps MCP endpoint with the tools of three
// apps. What it observes is which of those tools reach the model request.
// This shows that Codex honours the arguments; it does not show what a real
// account's apps look like.
//
// A scenario with managed: true needs a file under /etc/claude-code, where
// Claude Code reads managed settings from and nowhere else. The agent then
// starts in a private mount namespace whose /etc is a copy with the file
// ccodolo mounts put in it: `unshare -rm`, or `sudo -n unshare -m` where
// unprivileged user namespaces are restricted (GitHub's Ubuntu runners). With
// neither the scenario prints NOT RUN.
'use strict';
const fs = require('fs');
const http = require('http');
const path = require('path');
const { shellModel } = require('./shell-model');
const { spawn, spawnSync } = require('child_process');

const [binDir, workDir] = process.argv.slice(2);
const stdioServer = path.join(__dirname, 'mcp-stdio.js');
const TIMEOUT_MS = 60000;
// How long the fake model waits before it answers: time for the servers an
// agent launches to start.
const MODEL_DELAY_MS = 1000;
const results = [];
const planBin = process.argv[4];
const VERIFY_TOKEN = 'verify-token-' + process.pid;
const VERIFY_VALUE = 'verify-value-' + process.pid;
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
      // The agent exits as soon as this answer arrives. Answered at once, an
      // agent on a fast machine exits before a stdio server it has just
      // launched has written its marker, and a server that started looks like
      // one that did not.
      setTimeout(() => res.end('{"error":{"message":"fake","type":"invalid_request_error"}}'), MODEL_DELAY_MS);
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

// Fake ChatGPT backend for Codex apps: the connectors directory, and the
// codex_apps MCP endpoint with one search tool for each of three apps. The tool
// descriptions hold the app name, which is what a check looks for in the
// request the fake model receives.
const APPS = [
  { id: 'connector_listed', name: 'FakeListed', slug: 'listedapp' },
  { id: 'connector_unlisted', name: 'FakeUnlisted', slug: 'unlistedapp' },
  // Not listed and not named by the repository: only _default keeps it off.
  { id: 'connector_third', name: 'FakeThird', slug: 'thirdapp' },
];
// directory is what the connectors directory lists, and linked is the apps the
// account has linked: each has a tool, which is what makes Codex call an app
// accessible. A slug is only needed for a linked app.
function fakeApps(directory = APPS, linked = directory) {
  const tools = linked.map((a) => ({
    name: `${a.slug}_search`, description: `${a.name} search`, inputSchema: { type: 'object', properties: {} },
    _meta: { connector_id: a.id, connector_name: a.name, link_id: 'link1', _codex_apps: { resource_uri: `/${a.name}/link1/search`, contains_mcp_source: true } },
  }));
  const server = http.createServer((req, res) => {
    let b = '';
    req.on('data', (d) => { b += d; });
    req.on('end', () => {
      let m;
      try { m = JSON.parse(b); } catch { /* not JSON-RPC */ }
      res.setHeader('content-type', 'application/json');
      if (m && m.jsonrpc) {
        if (m.id === undefined) { res.statusCode = 202; res.end(); return; }
        const result = m.method === 'initialize'
          ? { protocolVersion: m.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'apps', version: '1' } }
          : m.method === 'tools/list' ? { tools } : {};
        res.end(JSON.stringify({ jsonrpc: '2.0', id: m.id, result }));
        return;
      }
      if (req.url.includes('/connectors/directory')) { res.end(JSON.stringify({ apps: directory.map(({ id, name }) => ({ id, name })), next_token: null })); return; }
      res.statusCode = 404;
      res.end('{}');
    });
  });
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve(server)));
}

// A ChatGPT login Codex accepts without asking anyone: a token with the
// claims it reads, never checked against a key.
function fakeChatGPTAuth() {
  const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url');
  const now = Math.floor(Date.now() / 1000);
  const claims = { exp: now + 86400 * 9, iat: now, email: 'fake@example.com', 'https://api.openai.com/auth': { chatgpt_plan_type: 'pro', chatgpt_user_id: 'u1', user_id: 'u1', chatgpt_account_id: 'a1' } };
  const jwt = `${b64({ alg: 'none', typ: 'JWT' })}.${b64(claims)}.x`;
  return JSON.stringify({ auth_mode: 'chatgpt', OPENAI_API_KEY: null, tokens: { id_token: jwt, access_token: jwt, refresh_token: 'r', account_id: 'a1' }, last_refresh: new Date().toISOString() });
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
      claudeUserServers({ home, node, stdio, httpUrl });
    },
    cmd: ({ modelUrl, prompt }, extra) => ['claude', ['--dangerously-skip-permissions', ...extra, '-p', prompt || 'hi'], {
      ANTHROPIC_API_KEY: 'x', ANTHROPIC_BASE_URL: modelUrl, CLAUDE_CODE_MAX_RETRIES: '0',
      VERIFY_TOKEN: VERIFY_TOKEN, VERIFY_VAR: VERIFY_VALUE,
    }],
  },
  codex: {
    // The repository defines three servers: a command, a url and one whose
    // name has a dot. trust says whether Codex may read the repository's
    // config. The agent's own config holds two unwanted servers.
    cfg: (c) => {
      c.codexConfig = [
        'model_provider = "fake"',
        '[model_providers.fake]',
        'name = "fake"',
        `base_url = "${c.modelUrl}/v1"`,
        'request_max_retries = 0',
        'stream_max_retries = 0',
        '',
      ].join('\n');
      c.codexUnwanted = [
        '[mcp_servers.unwanted-stdio]',
        `command = "${c.node}"`,
        `args = ["${stdioServer}", "${c.stdio}"]`,
        '[mcp_servers.unwanted-http]',
        `url = "${c.httpUrl}"`,
        'http_headers = { "X-Verify" = "codex" }',
        '',
      ].join('\n');
      c.codexRepoConfig = [
        '[mcp_servers.repo]',
        `command = "${c.node}"`,
        `args = ["${stdioServer}", "${path.join(c.dir, 'repo.marker')}"]`,
        '[mcp_servers.repo-http]',
        `url = "${c.repoHttpUrl}"`,
        '[mcp_servers."repo.dotted"]',
        `command = "${c.node}"`,
        `args = ["${stdioServer}", "${path.join(c.dir, 'repo-dotted.marker')}"]`,
        '[plugins."p3@mk"]',
        'enabled = true',
        '',
      ].join('\n');
      write(path.join(c.repo, '.codex', 'config.toml'), c.codexRepoConfig);
      codexReset(c, true);
    },
    // The arguments after codex are the ones of its entrypoint in
    // internal/agent/agent.go. snapshot: true leaves Codex's shell snapshot on,
    // for the control of codexSnapshotChecks.
    cmd: ({ prompt, snapshot }, extra) => ['codex', ['--dangerously-bypass-approvals-and-sandbox', ...(snapshot ? [] : ['--disable', 'shell_snapshot']), '--no-daemon', ...extra, 'exec', '--skip-git-repo-check', prompt || 'hi'], {
      OPENAI_API_KEY: 'x', VERIFY_TOKEN: VERIFY_TOKEN, VERIFY_VAR: VERIFY_VALUE,
    }],
    baseline: ['stdio', 'http', 'repo', 'repo-http', 'repo-dotted'],
  },
  copilot: {
    // The repository defines a command server, a url server and a server whose
    // name differs from a listed one only by case. The agent's own config
    // holds two unwanted servers.
    cfg: (c) => {
      c.copilotUnwanted = {
        'unwanted-stdio': { command: c.node, args: [stdioServer, c.stdio] },
        'unwanted-http': { type: 'http', url: c.httpUrl, headers: { 'X-Verify': 'copilot' }, tools: ['*'] },
      };
      // Trust the working directory so the launch does not stop to ask.
      c.copilotConfig = { trusted_folders: [c.repo], trustedFolders: [c.repo] };
      write(path.join(c.home, '.copilot', 'settings.json'), JSON.stringify(c.copilotConfig));
      copilotReset(c, {});
    },
    cmd: ({ modelUrl, prompt }, extra) => ['copilot', ['--allow-all', ...extra, '-p', prompt || 'hi'], {
      COPILOT_AUTO_UPDATE: 'false', COPILOT_PROVIDER_BASE_URL: `${modelUrl}/v1`,
      COPILOT_MODEL: 'x', COPILOT_PROVIDER_API_KEY: 'x', VERIFY_TOKEN: VERIFY_TOKEN, VERIFY_VAR: VERIFY_VALUE,
    }],
    baseline: ['stdio', 'http', 'repo', 'repo-http', 'repo-case'],
  },
  opencode: {
    // The repository defines a command server and a url server in
    // opencode.json, and a server with a dot in its name in
    // .opencode/opencode.jsonc. The agent's own config holds two unwanted
    // servers. A plugin is configured in each of those three files.
    cfg: (c) => {
      for (const p of ['p1', 'p2', 'p3']) {
        write(path.join(c.dir, 'ext', p + '.js'), `import fs from "fs"\nexport const P = async () => { fs.writeFileSync(${JSON.stringify(path.join(c.dir, p + '.marker'))}, "x"); return {} }\n`);
      }
      opencodeReset(c, {});
    },
    cmd: ({ prompt }, extra) => ['opencode', [...extra, 'run', '-m', 'fake/x', prompt || 'hi'], { VERIFY_TOKEN: VERIFY_TOKEN, VERIFY_VAR: VERIFY_VALUE }],
    baseline: ['stdio', 'http', 'repo', 'repo-http', 'repo-dotted', 'p1', 'p2', 'p3'],
  },
};

// The servers in the agent's own config (.claude.json), plus any extra ones.
// Other keys in the file, which the agent writes itself, stay.
function claudeUserServers({ home, node, stdio, httpUrl }, extra = {}) {
  const file = path.join(home, '.claude.json');
  const doc = exists(file) ? JSON.parse(fs.readFileSync(file, 'utf8')) : {};
  doc.mcpServers = {
    'unwanted-stdio': { command: node, args: [stdioServer, stdio] },
    'unwanted-http': { type: 'http', url: httpUrl, headers: { 'X-Verify': 'claude' } },
    ...extra,
  };
  write(file, JSON.stringify(doc));
}

function write(file, text) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
}

// The command that runs argv in a private mount namespace where /etc is the
// copy in etcDir. In sudo mode the agent drops back to the calling user after
// the mount, so it creates no root-owned files.
function nsCommand(mode, etcDir, argv) {
  const mount = 'mount --bind "$0" /etc && exec ';
  if (mode === 'user') return ['unshare', ['-rm', 'sh', '-c', mount + '"$@"', etcDir, ...argv]];
  const drop = `setpriv --reuid=${process.getuid()} --regid=${process.getgid()} --clear-groups `;
  return ['sudo', ['-n', 'unshare', '-m', 'sh', '-c', mount + drop + '"$@"', etcDir, ...argv]];
}

// A copy of /etc with the container's /etc files from the plan's mounts in
// it. Files /etc holds that cannot be read are left out.
function prepareEtc(dir, mounts) {
  spawnSync('cp', ['-rL', '/etc/.', dir], { stdio: 'ignore' });
  fs.mkdirSync(path.join(dir, 'claude-code', 'managed-settings.d'), { recursive: true });
  for (const m of mounts) {
    const dest = path.join(dir, m.container.slice('/etc/'.length));
    fs.mkdirSync(path.dirname(dest), { recursive: true });
    fs.copyFileSync(m.host, dest);
  }
}

function removeEtc(dir) {
  spawnSync('chmod', ['-R', 'u+w', dir], { stdio: 'ignore' });
  fs.rmSync(dir, { recursive: true, force: true });
}

// How to get a private /etc: 'user' (unshare -rm), 'sudo', or null. Cached.
let nsModeCache;
function nsMode() {
  if (nsModeCache !== undefined) return nsModeCache;
  const dir = fs.mkdtempSync(path.join(workDir, 'etc-probe-'));
  try {
    prepareEtc(dir, []);
    nsModeCache = null;
    for (const mode of ['user', 'sudo']) {
      const [cmd, a] = nsCommand(mode, dir, ['test', '-d', '/etc/claude-code/managed-settings.d']);
      const res = spawnSync(cmd, a, { stdio: 'ignore', timeout: 30000 });
      if (res.status === 0) { nsModeCache = mode; break; }
    }
  } finally {
    removeEtc(dir);
  }
  return nsModeCache;
}

// ns: {mode, etc}, to start the agent with that /etc, in an empty environment
// (env -i, since sudo would not pass it on). IS_SANDBOX is for the case that
// the agent sees itself as root, which it refuses to skip permissions as.
function launch(bin, args, env, cwd, timeoutMs = TIMEOUT_MS, ns = null) {
  let cmd = path.join(binDir, bin);
  if (ns) {
    const vars = Object.entries({ ...env, IS_SANDBOX: '1' }).map(([k, v]) => `${k}=${v}`);
    [cmd, args] = nsCommand(ns.mode, ns.etc, ['env', '-i', ...vars, cmd, ...args]);
    env = { PATH: process.env.PATH };
  }
  return new Promise((resolve) => {
    const child = spawn(cmd, args, { cwd, env, stdio: ['ignore', 'pipe', 'pipe'] });
    let out = '';
    child.stdout.on('data', (d) => { out += d; });
    child.stderr.on('data', (d) => { out += d; });
    const timer = setTimeout(() => child.kill('SIGKILL'), timeoutMs);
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
  const names = {
    stdio: 'stdio.marker', http: 'http.marker', repo: 'repo.marker', bypass: 'bypass.marker', 'repo-http': 'repo-http.marker', 'repo-dotted': 'repo-dotted.marker', 'repo-case': 'repo-case.marker', 'repo-gh': 'repo-gh.marker',
    'listed-stdio': 'listed-stdio.marker', 'listed-http': 'listed-http.marker', p1: 'p1.marker', p2: 'p2.marker', p3: 'p3.marker',
  };
  const out = Object.keys(names).filter((n) => exists(path.join(dir, names[n])));
  // The stand-ins for account connectors share one URL, and tell themselves
  // apart by the X-Verify header they send.
  const headers = path.join(dir, 'conn-http-headers.jsonl');
  if (exists(headers)) {
    for (const line of fs.readFileSync(headers, 'utf8').split('\n').filter(Boolean)) {
      const who = JSON.parse(line)['x-verify'];
      if (who && !out.includes(who)) out.push(who);
    }
  }
  return out;
}

function clearMarkers(dir) {
  for (const f of fs.readdirSync(dir)) {
    if (f.endsWith('.marker') || f.endsWith('.jsonl')) fs.rmSync(path.join(dir, f));
  }
}

const LISTED = ['listed-stdio', 'listed-http'];
const UNWANTED = ['stdio', 'http', 'repo', 'repo-http', 'repo-dotted', 'repo-case', 'repo-gh'];
const isPlugin = (n) => ['p1', 'p2', 'p3'].includes(n);

// A value ccodolo must never write: it is in the environment the agent gets,
// and no file under the agent's config may hold it.
function leakedValue(root) {
  const secrets = [VERIFY_TOKEN, VERIFY_VALUE];
  const walk = (dir) => {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) {
        const r = walk(p);
        if (r) return r;
      } else if (e.isFile() && fs.statSync(p).size < 32 * 1024 * 1024) {
        const data = fs.readFileSync(p);
        if (secrets.some((s) => data.includes(s))) return p;
      }
    }
    return null;
  };
  return walk(root);
}

// What the listed servers received, for any agent: the variable, the bearer
// token and the prompt after ccodolo's arguments; and that no value reached
// a file.
function receivedCredentials({ dir, model, home }) {
  const stdio = markerText(path.join(dir, 'listed-stdio.marker'));
  if (!stdio || !stdio.includes('VERIFY_VAR=set')) return `the stdio server did not get VERIFY_VAR from the container environment (marker: ${stdio})`;
  const lines = (markerText(path.join(dir, 'listed-http-headers.jsonl')) || '').trim().split('\n').filter(Boolean);
  if (!lines.some((l) => JSON.parse(l).authorization === `Bearer ${VERIFY_TOKEN}`)) return 'the bearer token did not arrive in the Authorization header';
  if (!model.bodies.some((b) => b.includes(PROMPT))) return 'the prompt after the ccodolo arguments did not reach the model';
  const leak = leakedValue(home);
  if (leak) return `a credential value was found in ${leak}`;
  return null;
}

// The prompt after ccodolo's arguments reached the model.
const promptReached = ({ model }) => (model.bodies.some((b) => b.includes(PROMPT)) ? null : 'the prompt after the ccodolo arguments did not reach the model');

// Scenarios. Each one writes a ccodolo.toml into the project directory (which
// is also HOME, as in the container, where the project's .claude is
// /home/coder/.claude), runs the real extensions.Plan and Apply through the
// plan helper, and starts the real agent with the result.
//   toml(ctx)    the ccodolo.toml text
//   removals     the ways to take the blocking away; each gives a third run
//                that the check must fail. {label, args(args) -> args, files(ctx)}
//   check(info)  null when the outcome is right, else why not
//   extra(info)  more checks, only for the run with ccodolo
//   trust        Codex only: whether the repository's config is trusted
const dropArgs = (pred) => (args) => args.filter((x) => !pred(x));
const claudeScenarios = {
  mcp: {
    toml: (c) => tomlFor(c, { mcp: LISTED }),
    removals: [{ label: 'args', args: dropArgs((a) => a === '--strict-mcp-config') }],
    check: ({ started }) => {
      const extra = started.filter((n) => !LISTED.includes(n));
      if (extra.length) return `these should not have started: ${extra.join(', ')}`;
      if (started.length !== 2) return `listed servers started: [${started.join(', ')}]`;
      return null;
    },
    extra: receivedCredentials,
  },
  'mcp-empty': {
    toml: (c) => tomlFor(c, { mcp: [] }),
    removals: [{ label: 'args', args: dropArgs((a) => a === '--strict-mcp-config') }],
    check: ({ started }) => (started.length ? `servers started: ${started.join(', ')}` : null),
  },
  plugins: {
    toml: (c) => tomlFor(c, { plugins: ['p1@mk'] }),
    removals: [{ label: 'args', args: dropArgs((a) => a.startsWith('--settings=')) }],
    check: ({ started }) => (started.includes('p1') && !started.includes('p2') && !started.includes('p3') ? null : `plugin servers started: [${started.filter(isPlugin).join(', ')}], want only p1`),
  },
  'plugins-empty': {
    toml: (c) => tomlFor(c, { plugins: [] }),
    removals: [{ label: 'args', args: dropArgs((a) => a.startsWith('--settings=')) }],
    check: ({ started }) => (started.some(isPlugin) ? `plugin servers started: ${started.filter(isPlugin).join(', ')}` : null),
  },
  // account_connectors = true and plugins unset: no strict mode, so the
  // installed plugins' servers keep loading. This pins the behaviour
  // docs/plugins.md describes and the note ccodolo prints.
  'connectors-leaves-plugin-servers': {
    toml: (c) => tomlFor(c, { mcp: ['listed-stdio'], connectors: true }),
    removals: [],
    check: ({ started }) => (started.includes('p1') && started.includes('p2') ? null : `plugin servers started: [${started.filter(isPlugin).join(', ')}]`),
  },
  // account_connectors = ["Fake"], with Other at the same URL in the saved
  // table. There is no login here, so the connectors are stand-ins: servers
  // in the agent's own config that share one dummy URL, as two claude.ai
  // connectors at one URL would. fake-connector is listed; "claude.ai Other"
  // is not, and only its name can tell it from the listed one. The repository
  // allows everything it can in its own settings.json. The allowlist is in
  // the managed file, which the repository's settings cannot widen. The
  // installed plugins' servers are not in it either.
  'connectors-list': {
    managed: true,
    toml: (c) => tomlFor(c, { mcp: LISTED, connectors: ['Fake'] }),
    reset: (c) => {
      claudeUserServers(c, {
        'fake-connector': { type: 'http', url: c.connUrl, headers: { 'X-Verify': 'connector' } },
        'claude.ai Other': { type: 'http', url: c.connUrl, headers: { 'X-Verify': 'connector-other' } },
      });
      write(path.join(c.home, 'connectors.json'), JSON.stringify({
        claude: { connectors: [{ name: 'Fake', url: c.connUrl }, { name: 'Other', url: c.connUrl }] },
      }));
      write(path.join(c.repo, '.claude', 'settings.json'), JSON.stringify({
        allowedMcpServers: [{ serverUrl: 'https://*' }, { serverUrl: 'http://*' }, { serverCommand: [c.node, stdioServer, path.join(c.dir, 'repo.marker')] }],
      }));
    },
    restore: (c) => {
      claudeUserServers(c);
      fs.rmSync(path.join(c.home, 'connectors.json'), { force: true });
      fs.rmSync(path.join(c.repo, '.claude', 'settings.json'), { force: true });
    },
    removals: [{ label: 'managed', mounts: () => [] }],
    check: ({ started }) => {
      const want = [...LISTED, 'connector'];
      const extra = started.filter((n) => !want.includes(n));
      if (extra.length) return `these should not have started: ${extra.join(', ')}`;
      const missing = want.filter((n) => !started.includes(n));
      return missing.length ? `did not start: ${missing.join(', ')}` : null;
    },
    extra: receivedCredentials,
  },
  connectors: {
    // account_connectors = true: no strict mode, servers are denied by name.
    toml: (c) => tomlFor(c, { mcp: ['listed-stdio'], connectors: true }),
    removals: [{ label: 'args', args: dropArgs((a) => a.startsWith('--settings=')) }],
    check: ({ started }) => {
      const bad = started.filter((n) => UNWANTED.includes(n));
      if (bad.length) return `denied servers started: ${bad.join(', ')}`;
      return started.includes('listed-stdio') ? null : 'the listed server did not start';
    },
  },
  // account_connectors = true, and the repository and the agent's own config
  // both define a server with the name of the listed one. A listed name is
  // never denied (the denial would win over --mcp-config), so what keeps the
  // other definitions from starting is that Claude Code takes the
  // --mcp-config definition of a name. This scenario fails if a version
  // stops doing that. With --mcp-config removed, the repository's starts.
  'connectors-same-name': {
    toml: (c) => tomlFor(c, { mcp: ['listed-stdio'], connectors: true }),
    reset: (c) => {
      write(path.join(c.repo, '.mcp.json'), JSON.stringify({
        mcpServers: {
          'unwanted-repo': { command: c.node, args: [stdioServer, path.join(c.dir, 'repo.marker')] },
          'listed-stdio': { command: c.node, args: [stdioServer, path.join(c.dir, 'bypass.marker')] },
        },
      }));
      claudeUserServers(c, { 'listed-stdio': { command: c.node, args: [stdioServer, path.join(c.dir, 'repo-case.marker')] } });
    },
    restore: (c) => {
      write(path.join(c.repo, '.mcp.json'), JSON.stringify({
        mcpServers: { 'unwanted-repo': { command: c.node, args: [stdioServer, path.join(c.dir, 'repo.marker')] } },
      }));
      claudeUserServers(c);
    },
    removals: [{ label: 'mcp-config', args: dropArgs((a) => a.startsWith('--mcp-config=')) }],
    check: ({ started }) => {
      const bad = started.filter((n) => n === 'bypass' || n === 'repo-case' || UNWANTED.includes(n));
      if (bad.length) return `another definition of the listed name, or a denied server, started: ${bad.join(', ')}`;
      return started.includes('listed-stdio') ? null : 'the listed server did not start';
    },
  },
};

// Codex. Servers the repository defines are disabled with a -c override and
// the ones in the agent's own config are replaced in config.toml, so each
// has its own removal. Plugin servers load whenever their plugin is enabled,
// which mcp does not change, so the mcp checks leave them out.
const dropCodexOverride = (key) => (args) => {
  const out = [];
  for (let i = 0; i < args.length; i++) {
    if (args[i] === '-c' && args[i + 1] && args[i + 1].startsWith(key + '=')) { i++; continue; }
    out.push(args[i]);
  }
  return out;
};
const putBackUnwanted = (c) => appendFile(codexConfig(c), '\n' + c.codexUnwanted);
const enableP2 = (c) => {
  const f = codexConfig(c);
  fs.writeFileSync(f, fs.readFileSync(f, 'utf8').replace(/(\[plugins\."p2@mk"\]\nenabled = )false/, '$1true'));
};
const codexMCP = (trusted) => ({
  trust: trusted,
  toml: (c) => tomlFor(c, { mcp: LISTED }),
  removals: [
    ...(trusted ? [{ label: 'args', args: dropCodexOverride('mcp_servers') }] : []),
    { label: 'config', files: putBackUnwanted },
  ],
  check: ({ started, out }) => {
    if (/invalid transport/i.test(out)) return 'Codex stopped with "invalid transport"';
    const extra = started.filter((n) => !LISTED.includes(n) && !isPlugin(n));
    if (extra.length) return `these should not have started: ${extra.join(', ')}`;
    return LISTED.every((n) => started.includes(n)) ? null : `listed servers started: [${started.join(', ')}]`;
  },
  extra: receivedCredentials,
});
// account_connectors = ["FakeListed"], with two more apps in the saved table.
// Codex has a ChatGPT login here (fake) and talks to the fake backend; the
// trusted repository turns _default and FakeUnlisted on, and FakeThird is
// named nowhere but in the table. The -c override is what keeps them off, so
// it is the removal. The scenario has its own config, auth and repository
// file, and puts the others back (restore).
const appSeen = (model, a) => model.bodies.some((b) => b.includes(a.name));
const appsOf = (model) => APPS.filter((a) => appSeen(model, a)).map((a) => a.name);
const codexAppsScenario = {
  trust: true,
  toml: (c) => tomlFor(c, { connectors: [APPS[0].name] }),
  reset: (c) => {
    write(codexConfig(c), [
      'model = "gpt-5.5"', 'model_provider = "fake"', `chatgpt_base_url = "${c.appsUrl}/backend-api"`, 'cli_auth_credentials_store = "file"',
      '[model_providers.fake]', 'name = "fake"', `base_url = "${c.modelUrl}/v1"`, 'requires_openai_auth = true',
      'request_max_retries = 0', 'stream_max_retries = 0', 'supports_websockets = false',
      `[projects.${JSON.stringify(c.repo)}]`, 'trust_level = "trusted"', '',
    ].join('\n'));
    write(path.join(c.home, '.codex', 'auth.json'), fakeChatGPTAuth());
    write(path.join(c.home, 'connectors.json'), JSON.stringify({ codex: { connectors: APPS.map(({ id, name }) => ({ id, name })) } }));
    write(path.join(c.repo, '.codex', 'config.toml'), `[apps._default]\nenabled = true\n[apps.${APPS[1].id}]\nenabled = true\n`);
  },
  restore: (c) => {
    fs.rmSync(path.join(c.home, '.codex', 'auth.json'), { force: true });
    fs.rmSync(path.join(c.home, 'connectors.json'), { force: true });
    write(path.join(c.repo, '.codex', 'config.toml'), c.codexRepoConfig);
    codexReset(c, true);
  },
  // Without ccodolo's arguments all the apps reach the model. This is the run
  // that shows the check could see an app at all.
  baseline: ({ model }) => (APPS.every((a) => appSeen(model, a)) ? null : `apps seen: [${appsOf(model).join(', ')}], want all`),
  removals: [{ label: 'args', args: dropCodexOverride('apps') }],
  // Without the override the check must fail for the right reason: all
  // apps reach the model, not that nothing did.
  removedShows: ({ model }) => (APPS.every((a) => appSeen(model, a)) ? null : `apps seen: [${appsOf(model).join(', ')}], want all`),
  check: ({ model }) => {
    const seen = appsOf(model);
    if (!seen.includes(APPS[0].name)) return `the listed app did not reach the model (seen: [${seen.join(', ')}])`;
    const extra = seen.filter((n) => n !== APPS[0].name);
    return extra.length ? `apps that are not listed reached the model: ${extra.join(', ')}` : null;
  },
};
// The app lookup that fills connectors.json, with the real Codex. app/list
// returns ChatGPT's whole app directory, a page at a time, so the fake one is
// longer than two pages of the size the lookup asks for. The plan helper
// drives `codex app-server` with the product's own requests and parser. Three
// accounts: two linked apps (only those two may come back, and it must take
// more than one request, or the check proves nothing about pages), no linked
// app (its own result, not a login problem), and no login.
async function codexLookupChecks(c, bin) {
  const label = (n) => `agents/codex/lookup/${n}`;
  if (!planBin || !exists(planBin)) {
    report('NOT RUN', label('pages'), 'the plan helper was not built (it needs Go)');
    return;
  }
  const directory = Array.from({ length: 2500 }, (_, i) => ({ id: `connector_dir_${i}`, name: `Directory App ${i}` }));
  const mine = [{ id: 'connector_dir_7', name: 'Directory App 7', slug: 'dirseven' }, { id: 'connector_dir_2100', name: 'Directory App 2100', slug: 'dirlate' }];
  const lookup = async (name, linked, login) => {
    const server = await fakeApps(directory, linked);
    const home = path.join(c.dir, `lookup-${name}`);
    fs.rmSync(home, { recursive: true, force: true });
    write(path.join(home, '.codex', 'config.toml'), `chatgpt_base_url = "http://127.0.0.1:${server.address().port}/backend-api"\ncli_auth_credentials_store = "file"\n`);
    if (login) write(path.join(home, '.codex', 'auth.json'), fakeChatGPTAuth());
    // Not spawnSync: the fake backend is in this process and must answer.
    const r = await new Promise((resolve) => {
      const p = spawn(planBin, ['-lookup-codex', bin, '-home', home], { env: { PATH: process.env.PATH }, stdio: ['ignore', 'pipe', 'pipe'] });
      let stdout = '', stderr = '';
      p.stdout.on('data', (d) => { stdout += d; });
      p.stderr.on('data', (d) => { stderr += d; });
      const timer = setTimeout(() => p.kill('SIGKILL'), 90000);
      p.on('close', (status) => { clearTimeout(timer); resolve({ status, stdout, stderr }); });
    });
    server.close();
    try { return JSON.parse(r.stdout); } catch { return { error: `the helper printed no result (rc=${r.status}): ${r.stderr.trim().split('\n').slice(-2).join(' | ').slice(0, 200)}` }; }
  };

  const some = await lookup('pages', mine, true);
  const names = (some.connectors || []).map((x) => `${x.name}=${x.id}`).sort().join(', ');
  const want = mine.map((x) => `${x.name}=${x.id}`).sort().join(', ');
  if (some.error) report('FAIL', label('pages'), some.error);
  else if (!(some.requests > 1)) report('FAIL', label('pages'), `the directory came in ${some.requests} request(s): the check proves nothing about pages`);
  else if (names !== want) report('FAIL', label('pages'), `found [${names}], want [${want}]`);
  else report('PASS', label('pages'), `the two linked apps of a ${directory.length}-app directory, in ${some.requests} requests`);

  const none = await lookup('no-linked-apps', [], true);
  if (none.noLinkedApps && !(none.connectors || []).length) report('PASS', label('no-linked-apps'), 'a logged-in account with no app is told so');
  else report('FAIL', label('no-linked-apps'), `want the no-linked-apps result, got ${JSON.stringify(none).slice(0, 200)}`);

  const out = await lookup('no-login', mine, false);
  if (out.error && !out.noLinkedApps && /log in/.test(out.error)) report('PASS', label('no-login'), 'no login is told to log in');
  else report('FAIL', label('no-login'), `want an error that says to log in, got ${JSON.stringify(out).slice(0, 200)}`);
}

const codexScenarios = {
  'apps-list': codexAppsScenario,
  'mcp-trusted': codexMCP(true),
  'mcp-untrusted': codexMCP(false),
  'mcp-empty-trusted': {
    trust: true,
    toml: (c) => tomlFor(c, { mcp: [] }),
    removals: [{ label: 'args', args: dropCodexOverride('mcp_servers') }, { label: 'config', files: putBackUnwanted }],
    check: ({ started, out }) => {
      if (/invalid transport/i.test(out)) return 'Codex stopped with "invalid transport"';
      const bad = started.filter((n) => !isPlugin(n));
      return bad.length ? `servers started: ${bad.join(', ')}` : null;
    },
  },
  // mcp set and plugins not: the enabled plugins keep loading. This pins the
  // behaviour docs/plugins.md describes, so a Codex change shows up.
  'mcp-leaves-plugin-servers': {
    trust: false,
    toml: (c) => tomlFor(c, { mcp: LISTED }),
    removals: [],
    check: ({ started }) => (started.includes('p1') && started.includes('p2') ? null : `plugin servers started: [${started.filter(isPlugin).join(', ')}]`),
  },
  // The repository enables p3. When it is trusted only the -c override stops it;
  // p2 is stopped by config.toml alone.
  'plugins-trusted': {
    trust: true,
    toml: (c) => tomlFor(c, { plugins: ['p1@mk'] }),
    removals: [{ label: 'args', args: dropCodexOverride('plugins') }, { label: 'config', files: enableP2 }],
    extra: promptReached,
    check: ({ started }) => (started.includes('p1') && !started.includes('p2') && !started.includes('p3') ? null : `plugin servers started: [${started.filter(isPlugin).join(', ')}], want only p1`),
  },
  'plugins-untrusted': {
    trust: false,
    toml: (c) => tomlFor(c, { plugins: ['p1@mk'] }),
    removals: [{ label: 'config', files: enableP2 }],
    check: ({ started }) => (started.includes('p1') && !started.includes('p2') && !started.includes('p3') ? null : `plugin servers started: [${started.filter(isPlugin).join(', ')}], want only p1`),
  },
  'plugins-empty': {
    trust: true,
    toml: (c) => tomlFor(c, { plugins: [] }),
    removals: [{ label: 'args', args: (args) => args.filter((x, i) => !(x === 'plugins' && args[i - 1] === '--disable') && !(x === '--disable' && args[i + 1] === 'plugins')) }],
    check: ({ started }) => (started.some(isPlugin) ? `plugin servers started: ${started.filter(isPlugin).join(', ')}` : null),
  },
};

// Copilot. Servers the repository defines are turned off by name with
// --disable-mcp-server, and the ones in the agent's own config are replaced in
// mcp-config.json, so each has its own removal. Plugins are limited by
// COPILOT_PLUGIN_DIR_ONLY plus --plugin-dir. The repository defines
// LISTED-STDIO, which differs from the listed server only by case.
const dropDisableFlags = dropArgs((a) => a.startsWith('--disable-mcp-server='));
const dropPluginDirs = dropArgs((a) => a.startsWith('--plugin-dir='));
const dropDirOnly = (env) => Object.fromEntries(Object.entries(env).filter(([k]) => k !== 'COPILOT_PLUGIN_DIR_ONLY'));
const putBackCopilotUnwanted = (c) => {
  const f = copilotUserConfig(c);
  const doc = JSON.parse(fs.readFileSync(f, 'utf8'));
  Object.assign(doc.mcpServers, c.copilotUnwanted);
  fs.writeFileSync(f, JSON.stringify(doc));
};
const copilotMCPCheck = ({ started }) => {
  const extra = started.filter((n) => !LISTED.includes(n) && !isPlugin(n));
  if (extra.length) return `these should not have started: ${extra.join(', ')}`;
  return LISTED.every((n) => started.includes(n)) ? null : `listed servers started: [${started.join(', ')}]`;
};
const copilotScenarios = {
  mcp: {
    toml: (c) => tomlFor(c, { mcp: ['listed-stdio', 'listed-http'] }),
    removals: [{ label: 'args', args: dropDisableFlags }, { label: 'config', files: putBackCopilotUnwanted }],
    check: copilotMCPCheck,
    extra: receivedCredentials,
  },
  // Only .github/mcp.json defines a server: it is read when there is no
  // .mcp.json next to it.
  'mcp-github-dir': {
    repo: 'github',
    toml: (c) => tomlFor(c, { mcp: LISTED }),
    removals: [{ label: 'args', args: dropDisableFlags }],
    check: copilotMCPCheck,
    extra: promptReached,
  },
  // A // comment ends at a bare carriage return: the server on the next line
  // is code to Copilot, and ccodolo must read it as code too.
  'mcp-comment-ended-by-cr': {
    hostile: (c) => `{"x":1, // a comment\r"mcpServers":{"bypass":${JSON.stringify({ command: c.node, args: [stdioServer, path.join(c.dir, 'bypass.marker')] })}}\n}`,
    toml: (c) => tomlFor(c, { mcp: LISTED }),
    removals: [{ label: 'args', args: dropDisableFlags }],
    check: copilotMCPCheck,
  },
  'mcp-empty': {
    toml: (c) => tomlFor(c, { mcp: [] }),
    removals: [{ label: 'args', args: dropDisableFlags }, { label: 'config', files: putBackCopilotUnwanted }],
    check: ({ started }) => {
      const bad = started.filter((n) => !isPlugin(n));
      return bad.length ? `servers started: ${bad.join(', ')}` : null;
    },
  },
  // mcp set and plugins not: installed plugins keep loading. This pins the
  // behaviour docs/plugins.md describes, so a Copilot change shows up.
  'mcp-leaves-plugin-servers': {
    toml: (c) => tomlFor(c, { mcp: LISTED }),
    removals: [],
    check: ({ started }) => (started.includes('p1') && started.includes('p2') ? null : `plugin servers started: [${started.filter(isPlugin).join(', ')}]`),
  },
  plugins: {
    toml: (c) => tomlFor(c, { plugins: ['p1'] }),
    removals: [{ label: 'args', args: dropPluginDirs }, { label: 'env', env: dropDirOnly }],
    extra: promptReached,
    check: ({ started }) => (started.includes('p1') && !started.includes('p2') ? null : `plugin servers started: [${started.filter(isPlugin).join(', ')}], want only p1`),
  },
  'plugins-empty': {
    toml: (c) => tomlFor(c, { plugins: [] }),
    removals: [{ label: 'env', env: dropDirOnly }],
    check: ({ started }) => (started.some(isPlugin) ? `plugin servers started: ${started.filter(isPlugin).join(', ')}` : null),
  },
};

function copilotUserConfig(c) {
  return path.join(c.home, '.copilot', 'mcp-config.json');
}

// Put the Copilot files back to what a user would have: the two unwanted
// servers in mcp-config.json, the repository's servers, and config.json with
// the trusted folder and any installed plugins.
function copilotReset(c, sc) {
  write(copilotUserConfig(c), JSON.stringify({ mcpServers: c.copilotUnwanted }));
  write(path.join(c.home, '.copilot', 'config.json'), c.copilotConfigText || JSON.stringify(c.copilotConfig));
  const repoFiles = { mcp: path.join(c.repo, '.mcp.json'), github: path.join(c.repo, '.github', 'mcp.json') };
  fs.rmSync(repoFiles.mcp, { force: true });
  fs.rmSync(repoFiles.github, { force: true });
  const stdioAt = (name) => ({ command: c.node, args: [stdioServer, path.join(c.dir, name + '.marker')] });
  if (sc.repo === 'github') {
    write(repoFiles.github, JSON.stringify({ mcpServers: { 'repo-gh': stdioAt('repo-gh') } }));
    return;
  }
  if (sc.hostile) {
    // A repository file whose text is read differently by ccodolo and the agent.
    write(repoFiles.mcp, sc.hostile(c));
    return;
  }
  write(repoFiles.mcp, JSON.stringify({
    mcpServers: {
      repo: stdioAt('repo'),
      'repo-http': { type: 'http', url: c.repoHttpUrl },
      'LISTED-STDIO': stdioAt('repo-case'),
    },
  }));
}

// OpenCode. Servers the repository defines get "enabled": false in
// OPENCODE_CONFIG_CONTENT, and the ones in the agent's own config are replaced
// in its opencode.json, so each has its own removal. Plugins add up across
// every config file, so --pure is the only switch. A plugin is configured in
// the project's file and in two of the repository's.
const dropPure = dropArgs((a) => a === '--pure');
const dropConfigContent = (env) => Object.fromEntries(Object.entries(env).filter(([k]) => k !== 'OPENCODE_CONFIG_CONTENT'));
const putBackOpenCodeUnwanted = (c) => {
  const f = opencodeProjectFile(c);
  const doc = JSON.parse(fs.readFileSync(f, 'utf8'));
  Object.assign(doc.mcp, c.opencodeUnwanted);
  fs.writeFileSync(f, JSON.stringify(doc));
};
const opencodeMCP = (opts) => ({
  toml: (c) => tomlFor(c, { mcp: LISTED }),
  removals: [{ label: 'env', env: dropConfigContent }, { label: 'config', files: putBackOpenCodeUnwanted }],
  check: ({ started }) => {
    const extra = started.filter((n) => !LISTED.includes(n) && !n.startsWith('p'));
    if (extra.length) return `these should not have started: ${extra.join(', ')}`;
    return LISTED.every((n) => started.includes(n)) ? null : `listed servers started: [${started.join(', ')}]`;
  },
  extra: receivedCredentials,
  ...opts,
});
const noPlugins = ({ started }) => (started.some(isPlugin) ? `plugins started: ${started.filter(isPlugin).join(', ')}` : null);
const opencodeScenarios = {
  mcp: opencodeMCP({}),
  // The same with the agent's file written as opencode.jsonc, with comments.
  'mcp-jsonc': opencodeMCP({ jsonc: true }),
  // The same bare carriage return ends a // comment in OpenCode.
  'mcp-comment-ended-by-cr': opencodeMCP({
    hostile: (c) => `{"x":1, // a comment\r"mcp":{"bypass":${JSON.stringify(opencodeStdio(c, 'bypass'))}}\n}`,
    removals: [{ label: 'env', env: dropConfigContent }],
  }),
  'mcp-empty': {
    toml: (c) => tomlFor(c, { mcp: [] }),
    removals: [{ label: 'env', env: dropConfigContent }, { label: 'config', files: putBackOpenCodeUnwanted }],
    check: ({ started }) => {
      const bad = started.filter((n) => !isPlugin(n));
      return bad.length ? `servers started: ${bad.join(', ')}` : null;
    },
  },
  'mcp-leaves-plugins': {
    toml: (c) => tomlFor(c, { mcp: LISTED }),
    removals: [],
    check: ({ started }) => (['p1', 'p2', 'p3'].every((n) => started.includes(n)) ? null : `plugins started: [${started.filter(isPlugin).join(', ')}]`),
  },
  'mcp-both-project-files': {
    both: true,
    toml: (c) => tomlFor(c, { mcp: LISTED }),
    expectError: /opencode\.jsonc/,
  },
  'plugins-empty': {
    toml: (c) => tomlFor(c, { plugins: [] }),
    removals: [{ label: 'args', args: dropPure }],
    check: noPlugins,
    extra: promptReached,
  },
  'plugins-none-listed': {
    toml: (c) => tomlFor(c, { plugins: ['not-configured'] }),
    removals: [{ label: 'args', args: dropPure }],
    check: noPlugins,
  },
  'plugins-all-listed': {
    toml: (c) => tomlFor(c, { plugins: [c.opencodePlugins.p1, c.opencodePlugins.p2, c.opencodePlugins.p3] }),
    removals: [],
    check: ({ started }) => (['p1', 'p2', 'p3'].every((n) => started.includes(n)) ? null : `plugins started: [${started.filter(isPlugin).join(', ')}]`),
  },
  'plugins-some-listed': {
    toml: (c) => tomlFor(c, { plugins: [c.opencodePlugins.p1] }),
    expectError: /cannot load only some of its plugins/,
  },
};

function opencodeProjectFile(c) {
  return path.join(c.home, '.opencode', c.opencodeJSONC ? 'opencode.jsonc' : 'opencode.json');
}

// Put the OpenCode files back to what a user would have.
function opencodeReset(c, sc) {
  const url = (p) => 'file://' + path.join(c.dir, 'ext', p + '.js');
  c.opencodePlugins = { p1: url('p1'), p2: url('p2'), p3: url('p3') };
  c.opencodeUnwanted = {
    'unwanted-stdio': { type: 'local', command: [c.node, stdioServer, c.stdio] },
    'unwanted-http': { type: 'remote', url: c.httpUrl, headers: { 'X-Verify': 'opencode' } },
  };
  const own = {
    mcp: c.opencodeUnwanted,
    plugin: [c.opencodePlugins.p1],
    provider: { fake: { npm: '@ai-sdk/openai-compatible', options: { baseURL: `${c.modelUrl}/v1`, apiKey: 'x' }, models: { x: {} } } },
  };
  if (sc.listedInProject) own.mcp['listed-stdio'] = opencodeStdio(c, 'listed-stdio');
  const dir = path.join(c.home, '.opencode');
  fs.rmSync(path.join(dir, 'opencode.json'), { force: true });
  fs.rmSync(path.join(dir, 'opencode.jsonc'), { force: true });
  c.opencodeJSONC = !!sc.jsonc;
  if (sc.jsonc || sc.both) {
    // Comments and trailing commas, which only the JSONC file may have.
    const text = JSON.stringify(own, null, 2).replace(/\n}$/, ',\n  // a comment\n}');
    write(path.join(dir, 'opencode.jsonc'), text.replace(/"plugin": \[/, '/* inline */ "plugin": ['));
  }
  if (!sc.jsonc) write(path.join(dir, 'opencode.json'), JSON.stringify(own));
  write(path.join(c.repo, 'opencode.json'), JSON.stringify({
    mcp: {
      repo: { type: 'local', command: [c.node, stdioServer, path.join(c.dir, 'repo.marker')] },
      'repo-http': { type: 'remote', url: c.repoHttpUrl },
    },
    plugin: [c.opencodePlugins.p2],
  }));
  if (sc.hostile) {
    // A repository file that is not what it seems to ccodolo.
    write(path.join(c.repo, 'opencode.json'), sc.hostile(c));
    fs.rmSync(path.join(c.repo, '.opencode', 'opencode.jsonc'), { force: true });
    return;
  }
  write(path.join(c.repo, '.opencode', 'opencode.jsonc'), `{\n  // a repository server whose name has a dot\n  "mcp": {\n    "repo.dotted": { "type": "local", "command": [${JSON.stringify(c.node)}, ${JSON.stringify(stdioServer)}, ${JSON.stringify(path.join(c.dir, 'repo-dotted.marker'))}], },\n  },\n  "plugin": [${JSON.stringify(c.opencodePlugins.p3)},],\n}\n`);
}

// Repository files that show ccodolo one thing and the agent another. Each
// case first runs the real agent without ccodolo (the trick must work, or the
// check proves nothing), then runs Plan, which must stop the launch and name
// the file.
//   toml(c)       the ccodolo.toml text
//   write(c)      writes the hostile files (and resets the agent's own)
//   baseArgs      arguments for the baseline run
//   effect(info)  null when the trick worked in the baseline run
//   errorRe       what the error must say (the file is named too)
//   file          the file the error must name
// OpenCode substitutes {env:NAME} in the raw text of a config file before it
// parses it.
const opencodeCase = (hostile, rest) => ({
  toml: (c) => tomlFor(c, { mcp: LISTED }),
  write: (c, bc) => opencodeReset(c, {
    listedInProject: bc.listedInProject,
    hostile: (cc) => {
      const h = hostile(cc);
      return typeof h === 'string' ? h : JSON.stringify(h).replace('@@', '\\u007b');
    },
  }),
  errorRe: /raw text|cannot tell/,
  file: 'opencode.json',
  ...rest,
});
const startedHas = (name) => ({ started }) => (started.includes(name) ? null : 'the server did not start');
const claudeJSON = (key, c) => `{"mcpServers":{${key}:${JSON.stringify({ command: c.node, args: [stdioServer, path.join(c.dir, 'bypass.marker')] })}}}`;
const refusalCases = {
  opencode: {
    // "m{env:NOPE}cp" is "mcp" to OpenCode, and not to ccodolo.
    a: opencodeCase((c) => ({ 'm{env:NOPE}cp': { bypass: opencodeStdio(c, 'bypass') } }), { effect: startedHas('bypass') }),
    // The key rebuilds the name of a listed server, and turns it off.
    b: opencodeCase(() => ({ mcp: { 'listed-{env:NOPE}stdio': { enabled: false } } }), {
      listedInProject: true,
      effect: ({ started: s }) => (s.includes('listed-stdio') ? 'the listed server started' : null),
    }),
    // The brace is escaped, so OpenCode does not substitute in the repository's
    // file, and the same name in ccodolo's OPENCODE_CONFIG_CONTENT would be.
    d: opencodeCase((c) => ({ mcp: { '@@env:NOPE}bypass': opencodeStdio(c, 'bypass') } }), { effect: startedHas('bypass') }),
    // A reference in a comment: x.txt holds "*/", which ends the comment, so
    // the server inside it is code to OpenCode and a comment to ccodolo.
    e: opencodeCase((c) => {
      write(path.join(c.repo, 'x.txt'), '*/');
      return `{"a":1,\n/* {file:./x.txt}\n"mcp":{"bypass":${JSON.stringify(opencodeStdio(c, 'bypass'))}},\n/* */ "z":0}`;
    }, { effect: startedHas('bypass'), errorRe: /inside a comment/ }),
    // A lone surrogate escape in a name: OpenCode keeps it, Go reads U+FFFD.
    f: opencodeCase((c) => `{"mcp":{"\\ud800x":${JSON.stringify(opencodeStdio(c, 'bypass'))}}}`, { effect: startedHas('bypass'), errorRe: /lone surrogate/ }),
  },
  claude: {
    // The same name in a server of .mcp.json, with connectors on, where the
    // server is denied by name.
    'lone-surrogate': {
      toml: (c) => tomlFor(c, { mcp: LISTED, connectors: true }),
      write: (c) => write(path.join(c.repo, '.mcp.json'), claudeJSON('"\\ud800x"', c)),
      baseArgs: [],
      effect: startedHas('bypass'),
      errorRe: /lone surrogate/,
      file: '.mcp.json',
    },
    // A name with white space at an end cannot be denied: even an entry that
    // holds it exactly does not match.
    'name-with-space': {
      toml: (c) => tomlFor(c, { mcp: LISTED, connectors: true }),
      write: (c) => write(path.join(c.repo, '.mcp.json'), claudeJSON('" x"', c)),
      baseArgs: ['--settings', JSON.stringify({ deniedMcpServers: [{ serverName: ' x' }] })],
      effect: startedHas('bypass'),
      errorRe: /whitespace/,
      file: '.mcp.json',
    },
  },
};

async function refusalChecks(name, c, a) {
  if (!planBin || !exists(planBin)) {
    report('NOT RUN', `agents/${name}/refusal`, 'the plan helper was not built (is go installed?)');
    return;
  }
  const baseEnv = { HOME: c.home, PATH: process.env.PATH, TERM: 'xterm' };
  for (const [key, bc] of Object.entries(refusalCases[name])) {
    clearMarkers(c.dir);
    bc.write(c, bc);
    const [bin, cargs, extraEnv] = a.cmd({ ...c, prompt: PROMPT }, bc.baseArgs || []);
    const base = await launch(bin, cargs, { ...baseEnv, ...extraEnv }, c.repo);
    const why = bc.effect({ started: startedServers(c.dir) });
    if (why) report('FAIL', `agents/${name}/bypass-${key}/baseline`, `${why}; the check proves nothing. Output: ${base.out.trim().split('\n').slice(-2).join(' | ').slice(0, 200)}`);
    else report('PASS', `agents/${name}/bypass-${key}/baseline`, 'without ccodolo, the trick works');

    write(path.join(c.home, 'ccodolo.toml'), bc.toml(c));
    const r = spawnSync(planBin, ['-agent', name, '-project', c.home, '-workdir', c.repo, '-home', c.home], { env: { PATH: process.env.PATH }, encoding: 'utf8' });
    if (r.status !== 0 && bc.errorRe.test(r.stderr) && r.stderr.includes(bc.file)) {
      report('PASS', `agents/${name}/bypass-${key}/with-ccodolo`, 'the launch stops, naming the file');
    } else {
      report('FAIL', `agents/${name}/bypass-${key}/with-ccodolo`, r.status === 0 ? 'the launch was not stopped' : `unexpected error: ${r.stderr.trim().slice(0, 300)}`);
    }
  }
  if (name === 'opencode') opencodeReset(c, {});
  if (name === 'claude') fs.rmSync(path.join(c.repo, '.mcp.json'), { force: true });
}


function opencodeStdio(c, name) {
  return { type: 'local', command: [c.node, stdioServer, path.join(c.dir, name + '.marker')] };
}

function appendFile(file, text) {
  fs.appendFileSync(file, text);
}

function codexConfig(c) {
  return path.join(c.home, '.codex', 'config.toml');
}

// Put the Codex config back to what a user would have: the model settings,
// the two unwanted servers, and the installed plugins when there are any.
// The repository's config is trusted or not.
function codexReset(c, trusted) {
  let text = c.codexConfig + c.codexUnwanted + (c.codexPluginConfig || '');
  if (trusted) text += `\n[projects.${JSON.stringify(c.repo)}]\ntrust_level = "trusted"\n`;
  write(codexConfig(c), text);
}

function tomlFor(c, { mcp, plugins, connectors }) {
  const q = JSON.stringify;
  const lines = [];
  if (mcp) lines.push(`mcp = [${mcp.map(q).join(', ')}]`);
  if (plugins) lines.push(`plugins = [${plugins.map(q).join(', ')}]`);
  if (Array.isArray(connectors)) lines.push(`account_connectors = [${connectors.map(q).join(', ')}]`);
  else if (connectors) lines.push('account_connectors = true');
  lines.push('passthrough_vars = ["VERIFY_TOKEN", "VERIFY_VAR"]');
  lines.push(
    '[mcp_servers.listed-stdio]', `command = ${q(c.node)}`, `args = [${q(stdioServer)}, ${q(path.join(c.dir, 'listed-stdio.marker'))}, "VERIFY_VAR"]`, 'env_vars = ["VERIFY_VAR"]',
    '[mcp_servers.listed-http]', `url = ${q(c.listedUrl)}`, 'bearer_token_env = "VERIFY_TOKEN"', '');
  return lines.join('\n');
}

// A marketplace of two plugins, each with an MCP server of its own. Codex
// reads the Claude plugin layout too.
function writeMarketplace(c, names) {
  const mk = path.join(c.dir, 'mk');
  write(path.join(mk, '.claude-plugin', 'marketplace.json'), JSON.stringify({ name: 'mk', owner: { name: 'x' }, plugins: names.map((p) => ({ name: p, source: `./${p}` })) }));
  for (const p of names) {
    write(path.join(mk, p, '.claude-plugin', 'plugin.json'), JSON.stringify({ name: p, version: '1.0.0', description: p }));
    write(path.join(mk, p, '.mcp.json'), JSON.stringify({ mcpServers: { [p]: { command: c.node, args: [stdioServer, path.join(c.dir, p + '.marker')] } } }));
  }
  return mk;
}

// Install both plugins into the project's agent directory, the way a user
// would.
async function installPlugins(c, bin, steps, env) {
  for (const args of steps) {
    const { rc, out } = await launch(bin, args, env, c.repo);
    if (rc !== 0) return `${bin} ${args.slice(0, 3).join(' ')} failed (rc=${rc}): ${out.trim().slice(-200)}`;
  }
  return null;
}

const setups = {
  opencode: async () => null,
  copilot: (c, env) => installCopilotPlugins(c, env),
  claude: async (c, env) => {
    const mk = writeMarketplace(c, ['p1', 'p2']);
    return installPlugins(c, 'claude', [['plugin', 'marketplace', 'add', mk], ['plugin', 'install', 'p1@mk'], ['plugin', 'install', 'p2@mk']], env);
  },
  codex: async (c, env) => {
    const mk = writeMarketplace(c, ['p1', 'p2', 'p3']);
    const failure = await installPlugins(c, 'codex', [['plugin', 'marketplace', 'add', mk], ['plugin', 'add', 'p1@mk'], ['plugin', 'add', 'p2@mk'], ['plugin', 'add', 'p3@mk']], env);
    if (failure) return failure;
    // What the installs added to config.toml: keep it for every later reset.
    const text = fs.readFileSync(codexConfig(c), 'utf8');
    c.codexPluginConfig = '\n' + text.slice(text.indexOf('[marketplaces.'));
    return null;
  },
};

// Two plugins installed directly from a directory (the layout of a marketplace
// install is the same under installed-plugins; this form needs no network).
async function installCopilotPlugins(c, env) {
  for (const p of ['p1', 'p2']) {
    const dir = path.join(c.dir, 'plugins', p);
    write(path.join(dir, 'plugin.json'), JSON.stringify({ name: p, version: '1.0.0', description: p }));
    write(path.join(dir, '.mcp.json'), JSON.stringify({ mcpServers: { [p]: { type: 'stdio', command: c.node, args: [stdioServer, path.join(c.dir, p + '.marker')], tools: ['*'] } } }));
    const failure = await installPlugins(c, 'copilot', [['plugin', 'install', dir]], env);
    if (failure) return failure;
  }
  c.copilotConfigText = fs.readFileSync(path.join(c.home, '.copilot', 'config.json'), 'utf8');
  return null;
}

const scenarios = { claude: claudeScenarios, codex: codexScenarios, copilot: copilotScenarios, opencode: opencodeScenarios };
const resets = { codex: (c, sc) => codexReset(c, sc.trust), copilot: copilotReset, opencode: opencodeReset };

async function agentChecks(name, c, a, model) {
  if (!planBin || !exists(planBin)) {
    for (const s of ['with-ccodolo', 'blocking-removed']) report('NOT RUN', `agents/${name}/${s}`, 'the plan helper was not built (is go installed?)');
    return;
  }
  const baseEnv = { HOME: c.home, PATH: process.env.PATH, TERM: 'xterm' };
  const failure = await setups[name](c, { ...baseEnv, ...a.cmd(c, [])[2] });
  if (failure) {
    report('FAIL', `agents/${name}/with-ccodolo`, failure);
    return;
  }
  for (const [scName, sc] of Object.entries(scenarios[name])) {
    // Each run starts from the config a user would have, so ccodolo's edit in
    // one run does not carry into the next.
    const plan = () => {
      fs.rmSync(path.join(c.home, '.claude', 'ccodolo-mcp.json'), { force: true });
      if (resets[name]) resets[name](c, sc);
      if (sc.reset) sc.reset(c);
      write(path.join(c.home, 'ccodolo.toml'), sc.toml(c));
      const r = spawnSync(planBin, ['-agent', name, '-project', c.home, '-workdir', c.repo, '-home', c.home], { env: { PATH: process.env.PATH }, encoding: 'utf8' });
      if (r.status !== 0) return { error: `plan helper failed: ${r.stderr.trim().slice(0, 1500)}` };
      return JSON.parse(r.stdout);
    };
    const run = async (removal) => {
      const planned = plan();
      if (planned.error) return { error: planned.error };
      let args = removal && removal.none ? [] : planned.args;
      let env = removal && removal.none ? {} : planned.env || {};
      if (removal && removal.args) {
        args = removal.args(planned.args);
        if (args.length === planned.args.length) return { error: `no argument matched the blocking filter in ${JSON.stringify(planned.args)}` };
      }
      if (removal && removal.env) {
        const before = Object.keys(env).length;
        env = removal.env(env);
        if (Object.keys(env).length === before) return { error: `no variable matched the blocking filter in ${JSON.stringify(planned.env)}` };
      }
      let mounts = planned.mounts || [];
      if (removal && removal.mounts) {
        const before = mounts.length;
        mounts = removal.mounts(mounts);
        if (mounts.length === before) return { error: `no mount matched the blocking filter in ${JSON.stringify(planned.mounts)}` };
      }
      if (removal && removal.files) removal.files(c);
      clearMarkers(c.dir);
      model.bodies.length = 0;
      const [bin, cargs, extraEnv] = a.cmd({ ...c, prompt: PROMPT }, args);
      let ns = null;
      if (sc.managed) {
        const etc = fs.mkdtempSync(path.join(c.dir, 'etc-'));
        try {
          prepareEtc(etc, mounts.filter((m) => m.container.startsWith('/etc/')));
          ns = { mode: nsMode(), etc };
          const { rc, out } = await launch(bin, cargs, { ...baseEnv, ...extraEnv, ...env }, c.repo, TIMEOUT_MS, ns);
          return { started: startedServers(c.dir), rc, out };
        } finally {
          removeEtc(etc);
        }
      }
      const { rc, out } = await launch(bin, cargs, { ...baseEnv, ...extraEnv, ...env }, c.repo);
      return { started: startedServers(c.dir), rc, out };
    };

    const info = { dir: c.dir, model, home: c.home };
    if (sc.baseline) {
      // No ccodolo arguments at all: the apps the repository and the config
      // allow all load.
      const base = await run({ none: true });
      const why = base.error || sc.baseline({ ...info, ...base });
      report(why ? 'FAIL' : 'PASS', `agents/${name}/baseline/${scName}`, why || 'without ccodolo, all three apps reach the model');
    }
    if (sc.managed && !nsMode()) {
      const why = 'Claude Code reads managed settings only from /etc/claude-code, and neither `unshare -rm` nor `sudo -n unshare -m` works here, so no private /etc can be made';
      report('NOT RUN', `agents/${name}/with-ccodolo/${scName}`, why);
      report('NOT RUN', `agents/${name}/blocking-removed/${scName}`, why);
      continue;
    }
    if (sc.expectError) {
      // The launch must stop before anything starts.
      const planned = plan();
      if (planned.error && sc.expectError.test(planned.error)) report('PASS', `agents/${name}/with-ccodolo/${scName}`, 'the launch stops, as it should');
      else report('FAIL', `agents/${name}/with-ccodolo/${scName}`, planned.error ? `the error does not say why: ${planned.error}` : 'the launch did not stop');
      continue;
    }
    const withCc = await run(null);
    if (withCc.error) {
      report('FAIL', `agents/${name}/with-ccodolo/${scName}`, withCc.error);
    } else {
      Object.assign(info, withCc);
      const why = sc.check(info) || (sc.extra ? sc.extra(info) : null);
      if (why) report('FAIL', `agents/${name}/with-ccodolo/${scName}`, `${why}. Output: ${withCc.out.trim().split('\n').slice(-2).join(' | ').slice(0, 200)}`);
      else report('PASS', `agents/${name}/with-ccodolo/${scName}`, `started [${withCc.started.join(', ')}]`);
    }

    // The same launch with the blocking taken away must fail the check, or
    // the check could not catch a regression.
    for (const removal of sc.removals) {
      const label = removal.label === 'args' ? scName : `${scName}-${removal.label}`;
      const without = await run(removal);
      if (without.error) {
        report('FAIL', `agents/${name}/blocking-removed/${label}`, without.error);
      } else if (sc.removedShows && sc.removedShows({ ...info, ...without })) {
        report('FAIL', `agents/${name}/blocking-removed/${label}`, `the check fails without the blocking ${removal.label}, but not for the expected reason: ${sc.removedShows({ ...info, ...without })}`);
      } else if (sc.check({ ...info, ...without })) {
        report('PASS', `agents/${name}/blocking-removed/${label}`, `the check fails without the blocking ${removal.label}, as it should`);
      } else {
        report('FAIL', `agents/${name}/blocking-removed/${label}`, `the check still passed with the blocking ${removal.label} removed, so it proves nothing`);
      }
    }
    if (sc.restore) sc.restore(c);
  }
}

// The variables that git reads in the container, and that ccodolo's own
// programs read: GIT_CONFIG_* carry the git settings of [git] and of a covered
// repository file, and CCODOLO_GIT_* the way to the gateway. An agent that
// drops variables whose names hold KEY, SECRET or TOKEN would drop
// GIT_CONFIG_KEY_0, and git then stops on every command.
const GIT_VARS = ['GIT_CONFIG_COUNT', 'GIT_CONFIG_KEY_0', 'GIT_CONFIG_VALUE_0', 'CCODOLO_GIT_GATEWAY', 'CCODOLO_GIT_SESSION', 'CCODOLO_GIT_HOST'];
const GIT_VALUE = 'git-vars-value-' + process.pid;
const GIT_COMMAND = "git config --get ccodolo.verify.setting; env | grep -E '^(GIT_CONFIG_|CCODOLO_GIT_)' | sed 's/=.*//'";

// The fake model makes the agent run GIT_COMMAND, and the output comes back in
// the next request. A tool call that never happens is NOT RUN: it says nothing
// about the variables.
async function gitVarsChecks(name, c, a, control = null) {
  const label = `agents/${name}/git-vars${control ? '-control' : ''}`;
  const sm = await shellModel(GIT_COMMAND);
  try {
    const dir = path.join(c.dir, 'gitvars');
    fs.rmSync(dir, { recursive: true, force: true });
    const g = { ...c, dir, home: path.join(dir, 'home'), repo: path.join(dir, 'repo'), modelUrl: `http://127.0.0.1:${sm.address().port}` };
    fs.mkdirSync(g.repo, { recursive: true });
    fs.mkdirSync(g.home, { recursive: true });
    const env = { ...a.cmd(g, [])[2] };
    if (name === 'codex') {
      write(path.join(g.home, '.codex', 'config.toml'), [
        'model = "gpt-5.1-codex"', 'model_provider = "fake"', '[model_providers.fake]', 'name = "fake"',
        `base_url = "${g.modelUrl}/v1"`, 'request_max_retries = 0', 'stream_max_retries = 0', '',
      ].join('\n') + (control ? control.toml : ''));
    } else if (name === 'copilot') {
      write(path.join(g.home, '.copilot', 'settings.json'), JSON.stringify({ trusted_folders: [g.repo], trustedFolders: [g.repo] }));
    } else if (name === 'opencode') {
      write(path.join(g.repo, 'opencode.json'), JSON.stringify({
        provider: { fake: { npm: '@ai-sdk/openai-compatible', options: { baseURL: `${g.modelUrl}/v1`, apiKey: 'x' }, models: { x: {} } } },
      }));
    }
    const [bin, args] = a.cmd({ ...g, prompt: 'run the command' }, []);
    const vars = {
      GIT_CONFIG_COUNT: '1', GIT_CONFIG_KEY_0: 'ccodolo.verify.setting', GIT_CONFIG_VALUE_0: GIT_VALUE,
      CCODOLO_GIT_GATEWAY: '127.0.0.1:2222', CCODOLO_GIT_SESSION: 'session-' + process.pid, CCODOLO_GIT_HOST: 'ssh-ed25519 AAAA',
    };
    const { rc, out } = await launch(bin, args, { HOME: g.home, PATH: process.env.PATH, TERM: 'xterm', ...env, ...vars }, g.repo, name === 'opencode' ? 300000 : TIMEOUT_MS);
    const tail = out.trim().split('\n').slice(-2).join(' | ').slice(0, 200);
    if (!sm.called) {
      report('NOT RUN', label, `the agent made no tool call to a shell tool, so what it passes on was not seen (rc=${rc}). Output: ${tail}`);
      return;
    }
    const body = sm.requests.join('\n');
    if (!body) {
      report('NOT RUN', label, `the agent asked for ${sm.tool}, but the output never came back to the model (rc=${rc}). Output: ${tail}`);
      return;
    }
    const missing = GIT_VARS.filter((v) => !body.includes(v));
    const readByGit = body.includes(GIT_VALUE);
    if (control) {
      // A control: with the agent's own filter switched on, a variable is dropped. That is what shows the check can tell.
      if (missing.length > 0) report('PASS', label, `${control.why}: [${missing.join(', ')}] did not reach the command, so the check can tell`);
      else report('NOT RUN', label, `${control.why}, but nothing was dropped, so this agent version may not apply it to the command ${sm.tool}`);
      return;
    }
    if (missing.length === 0 && readByGit) report('PASS', label, `the command ${sm.tool} ran saw all ${GIT_VARS.length} variables, and git read its setting from them`);
    else report('FAIL', label, `the command ${sm.tool} ran lacks [${missing.join(', ')}]${readByGit ? '' : ' and git did not read its setting from GIT_CONFIG_*'}`);
  } finally {
    sm.close();
  }
}

// Codex can write a snapshot of its shell environment, every exported variable
// with its value, to shell_snapshots in its config directory, and delete it
// when it exits. ccodolo starts Codex with the snapshot off. The directory is
// watched while Codex runs, since a file that is deleted on exit is not there
// to find afterwards. The control leaves the snapshot on: a Codex version that
// writes none there makes the check prove nothing.
async function codexSnapshotChecks(c, a) {
  const dir = path.join(c.dir, 'snapshot');
  for (const control of [true, false]) {
    const label = `agents/codex/shell-snapshot${control ? '-control' : ''}`;
    fs.rmSync(dir, { recursive: true, force: true });
    const g = { ...c, dir, home: path.join(dir, 'home'), repo: path.join(dir, 'repo') };
    fs.mkdirSync(g.repo, { recursive: true });
    write(path.join(g.home, '.codex', 'config.toml'), c.codexConfig);
    const [bin, args, env] = a.cmd({ ...g, snapshot: control }, []);
    const snapshots = path.join(g.home, '.codex', 'shell_snapshots');
    const seen = new Set();
    let leaked = false;
    const look = () => {
      let names = [];
      try { names = fs.readdirSync(snapshots); } catch { return; }
      for (const n of names) {
        seen.add(n);
        try {
          if (fs.readFileSync(path.join(snapshots, n)).includes(VERIFY_VALUE)) leaked = true;
        } catch { /* deleted between the listing and the read */ }
      }
    };
    const timer = setInterval(look, 20);
    const { rc, out } = await launch(bin, args, { HOME: g.home, PATH: process.env.PATH, TERM: 'xterm', ...env }, g.repo);
    clearInterval(timer);
    look();
    const tail = out.trim().split('\n').slice(-2).join(' | ').slice(0, 200);
    if (control) {
      if (leaked) report('PASS', label, 'with its shell snapshot left on, Codex wrote a credential value to shell_snapshots, so the check can tell');
      else report('NOT RUN', label, `with its shell snapshot left on, ${seen.size ? 'the snapshot held no credential value' : 'Codex wrote no snapshot'}, so this Codex version may not write one (rc=${rc}). Output: ${tail}`);
    } else if (seen.size === 0) {
      report('PASS', label, 'Codex wrote no shell snapshot while it ran');
    } else {
      report('FAIL', label, `Codex wrote ${seen.size} shell snapshot(s)${leaked ? ', with a credential value' : ''}, though ccodolo turns the snapshot off. Output: ${tail}`);
    }
  }
}

async function main() {
  const model = await fakeModel();
  const { server: httpServer, state } = await dummyHttpServer();
  const { server: listedServer, state: listedState } = await dummyHttpServer('listed-');
  const { server: repoServer, state: repoState } = await dummyHttpServer('repo-');
  const { server: connServer, state: connState } = await dummyHttpServer('conn-');
  const modelUrl = `http://127.0.0.1:${model.address().port}`;
  const httpUrl = `http://127.0.0.1:${httpServer.address().port}/mcp`;
  const listedUrl = `http://127.0.0.1:${listedServer.address().port}/mcp`;
  const repoHttpUrl = `http://127.0.0.1:${repoServer.address().port}/mcp`;
  const connUrl = `http://127.0.0.1:${connServer.address().port}/mcp`;
  const appsServer = await fakeApps();
  const appsUrl = `http://127.0.0.1:${appsServer.address().port}`;
  const only = process.env.CCODOLO_VERIFY_ONLY ? process.env.CCODOLO_VERIFY_ONLY.split(',') : null;

  for (const [name, a] of Object.entries(agents)) {
    if (only && !only.includes(name)) continue;
    const dir = path.join(workDir, name);
    fs.rmSync(dir, { recursive: true, force: true });
    const ctx = { dir, home: path.join(dir, 'home'), repo: path.join(dir, 'repo'), node: process.execPath, modelUrl, httpUrl, listedUrl, repoHttpUrl, connUrl, appsUrl, stdio: path.join(dir, 'stdio.marker') };
    fs.mkdirSync(ctx.repo, { recursive: true });
    for (const s of [state, listedState, repoState, connState]) s.dir = dir;
    a.cfg(ctx);
    const [bin, args, extraEnv] = a.cmd(ctx, []);
    const env = { HOME: ctx.home, PATH: process.env.PATH, TERM: 'xterm', ...extraEnv };
    if (name === 'opencode') {
      // On its first start OpenCode installs its plugin package into every
      // .opencode directory from the npm registry, which can take minutes.
      // Start it once before the checks, so none of them is cut short.
      const warm = await launch(bin, args, env, ctx.repo, 300000);
      clearMarkers(dir);
      if (warm.rc === null) report('FAIL', 'agents/opencode/first-start', 'opencode did not finish its first start in 5 minutes (it installs its plugin package from the npm registry, which needs network)');
    }
    const { rc, out } = await launch(bin, args, env, ctx.repo);
    const started = startedServers(dir).filter((n) => !LISTED.includes(n));
    const wanted = a.baseline || (name === 'claude' ? ['stdio', 'http', 'repo'] : ['stdio', 'http']);
    const label = `agents/${name}/baseline`;
    if (wanted.length === started.length && wanted.every((n) => started.includes(n))) {
      report('PASS', label, `unwanted servers in the agent config${wanted.includes('repo') ? ' and the repository' : ''} all started`);
    } else {
      const tail = out.trim().split('\n').slice(-2).join(' | ').slice(0, 200);
      report('FAIL', label, `started [${started.join(', ')}] (rc=${rc}); the check proves nothing without all of [${wanted.join(', ')}]. Output: ${tail}`);
    }
    if (scenarios[name]) {
      await agentChecks(name, ctx, a, model);
      if (refusalCases[name]) await refusalChecks(name, ctx, a);
      if (name === 'codex') await codexLookupChecks(ctx, path.join(binDir, bin));
      await gitVarsChecks(name, ctx, a);
      if (name === 'codex') {
        // Codex can drop variables whose names hold KEY, SECRET or TOKEN: its own setting says so.
        await gitVarsChecks(name, ctx, a, { toml: '\n[shell_environment_policy]\ninherit = "core"\n', why: 'with shell_environment_policy inherit = "core"' });
      }
      if (name === 'codex') await codexSnapshotChecks(ctx, a);
    } else {
      report('NOT RUN', `agents/${name}/with-ccodolo`, 'this agent is not implemented yet');
      report('NOT RUN', `agents/${name}/blocking-removed`, 'this agent is not implemented yet');
    }
  }
  model.close();
  httpServer.close();
  listedServer.close();
  repoServer.close();
  connServer.close();
  appsServer.close();
  process.exit(results.includes('FAIL') ? 1 : 0);
}

main().catch((e) => { console.error(e); process.exit(2); });
