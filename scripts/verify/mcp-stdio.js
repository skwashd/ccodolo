// Dummy stdio MCP server. argv[2] is a marker file written on start, so a
// check can tell whether an agent launched the server. An optional argv[3] is
// a variable name: the marker then says whether it was set (never its value).
const fs = require('fs');
const v = process.argv[3];
fs.writeFileSync(process.argv[2], 'started' + (v ? ` ${v}=${process.env[v] ? 'set' : 'unset'}` : ''));
let buf = '';
process.stdin.on('data', (d) => {
  buf += d;
  let i;
  while ((i = buf.indexOf('\n')) >= 0) {
    const line = buf.slice(0, i);
    buf = buf.slice(i + 1);
    if (!line.trim()) continue;
    const m = JSON.parse(line);
    if (m.id === undefined) continue;
    const result = m.method === 'initialize'
      ? { protocolVersion: m.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'dummy', version: '1' } }
      : m.method === 'tools/list'
        ? { tools: [{ name: 't', description: 't', inputSchema: { type: 'object' } }] }
        : {};
    process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: m.id, result }) + '\n');
  }
});
