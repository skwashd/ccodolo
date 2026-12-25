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
// must then fail). Claude Code and Codex have the last two so far; the
// others print NOT RUN.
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
      write(path.join(c.repo, '.codex', 'config.toml'), [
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
      ].join('\n'));
      codexReset(c, true);
    },
    cmd: ({ prompt }, extra) => ['codex', ['--dangerously-bypass-approvals-and-sandbox', ...extra, 'exec', '--skip-git-repo-check', prompt || 'hi'], {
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
  const names = {
    stdio: 'stdio.marker', http: 'http.marker', repo: 'repo.marker', 'repo-http': 'repo-http.marker', 'repo-dotted': 'repo-dotted.marker', 'repo-case': 'repo-case.marker', 'repo-gh': 'repo-gh.marker',
    'listed-stdio': 'listed-stdio.marker', 'listed-http': 'listed-http.marker', p1: 'p1.marker', p2: 'p2.marker', p3: 'p3.marker',
  };
  return Object.keys(names).filter((n) => exists(path.join(dir, names[n])));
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
const codexScenarios = {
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
  // behaviour the README documents, so a Codex change shows up.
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
  'mcp-empty': {
    toml: (c) => tomlFor(c, { mcp: [] }),
    removals: [{ label: 'args', args: dropDisableFlags }, { label: 'config', files: putBackCopilotUnwanted }],
    check: ({ started }) => {
      const bad = started.filter((n) => !isPlugin(n));
      return bad.length ? `servers started: ${bad.join(', ')}` : null;
    },
  },
  // mcp set and plugins not: installed plugins keep loading. This pins the
  // behaviour the README documents, so a Copilot change shows up.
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
  write(repoFiles.mcp, JSON.stringify({
    mcpServers: {
      repo: stdioAt('repo'),
      'repo-http': { type: 'http', url: c.repoHttpUrl },
      'LISTED-STDIO': stdioAt('repo-case'),
    },
  }));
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
  if (connectors) lines.push('account_connectors = true');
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

const scenarios = { claude: claudeScenarios, codex: codexScenarios, copilot: copilotScenarios };
const resets = { codex: (c, sc) => codexReset(c, sc.trust), copilot: copilotReset };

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
      write(path.join(c.home, 'ccodolo.toml'), sc.toml(c));
      const r = spawnSync(planBin, ['-agent', name, '-project', c.home, '-workdir', c.repo, '-home', c.home], { env: { PATH: process.env.PATH }, encoding: 'utf8' });
      if (r.status !== 0) return { error: `plan helper failed: ${r.stderr.trim().slice(-300)}` };
      return JSON.parse(r.stdout);
    };
    const run = async (removal) => {
      const planned = plan();
      if (planned.error) return { error: planned.error };
      let args = planned.args;
      let env = planned.env || {};
      if (removal && removal.args) {
        args = removal.args(planned.args);
        if (args.length === planned.args.length) return { error: `no argument matched the blocking filter in ${JSON.stringify(planned.args)}` };
      }
      if (removal && removal.env) {
        const before = Object.keys(env).length;
        env = removal.env(env);
        if (Object.keys(env).length === before) return { error: `no variable matched the blocking filter in ${JSON.stringify(planned.env)}` };
      }
      if (removal && removal.files) removal.files(c);
      clearMarkers(c.dir);
      model.bodies.length = 0;
      const [bin, cargs, extraEnv] = a.cmd({ ...c, prompt: PROMPT }, args);
      const { rc, out } = await launch(bin, cargs, { ...baseEnv, ...extraEnv, ...env }, c.repo);
      return { started: startedServers(c.dir), rc, out };
    };

    const info = { dir: c.dir, model, home: c.home };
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
      } else if (sc.check({ ...info, ...without })) {
        report('PASS', `agents/${name}/blocking-removed/${label}`, `the check fails without the blocking ${removal.label}, as it should`);
      } else {
        report('FAIL', `agents/${name}/blocking-removed/${label}`, `the check still passed with the blocking ${removal.label} removed, so it proves nothing`);
      }
    }
  }
}

async function main() {
  const model = await fakeModel();
  const { server: httpServer, state } = await dummyHttpServer();
  const { server: listedServer, state: listedState } = await dummyHttpServer('listed-');
  const { server: repoServer, state: repoState } = await dummyHttpServer('repo-');
  const modelUrl = `http://127.0.0.1:${model.address().port}`;
  const httpUrl = `http://127.0.0.1:${httpServer.address().port}/mcp`;
  const listedUrl = `http://127.0.0.1:${listedServer.address().port}/mcp`;
  const repoHttpUrl = `http://127.0.0.1:${repoServer.address().port}/mcp`;
  const only = process.env.CCODOLO_VERIFY_ONLY ? process.env.CCODOLO_VERIFY_ONLY.split(',') : null;

  for (const [name, a] of Object.entries(agents)) {
    if (only && !only.includes(name)) continue;
    const dir = path.join(workDir, name);
    fs.rmSync(dir, { recursive: true, force: true });
    const ctx = { dir, home: path.join(dir, 'home'), repo: path.join(dir, 'repo'), node: process.execPath, modelUrl, httpUrl, listedUrl, repoHttpUrl, stdio: path.join(dir, 'stdio.marker') };
    fs.mkdirSync(ctx.repo, { recursive: true });
    for (const s of [state, listedState, repoState]) s.dir = dir;
    a.cfg(ctx);
    const [bin, args, extraEnv] = a.cmd(ctx, []);
    const env = { HOME: ctx.home, PATH: process.env.PATH, TERM: 'xterm', ...extraEnv };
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
    } else {
      report('NOT RUN', `agents/${name}/with-ccodolo`, 'this agent is not implemented yet');
      report('NOT RUN', `agents/${name}/blocking-removed`, 'this agent is not implemented yet');
    }
  }
  model.close();
  httpServer.close();
  listedServer.close();
  repoServer.close();
  process.exit(results.includes('FAIL') ? 1 : 0);
}

main().catch((e) => { console.error(e); process.exit(2); });
