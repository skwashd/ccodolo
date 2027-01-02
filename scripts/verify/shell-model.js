// A fake model that makes an agent run one shell command, and keeps what the
// command printed. scripts/verify/agents.js uses it to see which variables
// reach a command that the agent runs, which is what git sees.
//
// It speaks the three wire formats the pinned agents use: Anthropic messages
// (Claude Code), OpenAI responses (Codex) and OpenAI chat completions
// (Copilot and OpenCode). The first request that offers a shell tool gets a
// tool call for it. The request that follows holds the output, and gets a
// plain answer. Every other request fails fast with a 400, as the default
// fake model does.
//
// The shell tools differ by agent and version, so the tool is found in the
// request: its name, and the name of the argument that holds the command.
'use strict';
const http = require('http');

const SHELL_TOOLS = /^(bash|shell|shell_command|exec_command|local_shell|run_command|execute_bash)$/i;
const COMMAND_ARGS = ['command', 'cmd', 'script'];

// Reads the tools a request offers, in any of the three formats.
function toolsOf(body) {
  return (body.tools || []).map((t) => {
    const f = t.function || t;
    return { name: f.name, schema: f.parameters || f.input_schema || {} };
  }).filter((t) => t.name);
}

// The arguments of a call that runs command with the tool, by its schema.
function argsFor(tool, command) {
  const props = (tool.schema && tool.schema.properties) || {};
  for (const key of COMMAND_ARGS) {
    if (!props[key]) continue;
    return { [key]: props[key].type === 'array' ? ['sh', '-c', command] : command };
  }
  return null;
}

function pickTool(body) {
  for (const t of toolsOf(body)) {
    if (SHELL_TOOLS.test(t.name) && argsFor(t, 'x')) return t;
  }
  return null;
}

// Whether the request already holds the output of a tool call.
function hasToolOutput(body) {
  const msgs = body.messages || [];
  if (msgs.some((m) => m.role === 'tool')) return true;
  if (msgs.some((m) => Array.isArray(m.content) && m.content.some((c) => c && c.type === 'tool_result'))) return true;
  return (body.input || []).some((i) => i && /_output$/.test(i.type || ''));
}

function sse(res, events) {
  res.statusCode = 200;
  res.setHeader('content-type', 'text/event-stream');
  res.write(events.map(([name, data]) => (name ? `event: ${name}\n` : '') + `data: ${typeof data === 'string' ? data : JSON.stringify(data)}\n\n`).join(''));
  res.end();
}

function toolCall(res, url, tool, command) {
  const args = JSON.stringify(argsFor(tool, command));
  if (url.includes('/messages')) {
    return sse(res, [
      ['message_start', { type: 'message_start', message: { id: 'msg_1', type: 'message', role: 'assistant', model: 'x', content: [], stop_reason: null, usage: { input_tokens: 1, output_tokens: 1 } } }],
      ['content_block_start', { type: 'content_block_start', index: 0, content_block: { type: 'tool_use', id: 'toolu_1', name: tool.name, input: {} } }],
      ['content_block_delta', { type: 'content_block_delta', index: 0, delta: { type: 'input_json_delta', partial_json: args } }],
      ['content_block_stop', { type: 'content_block_stop', index: 0 }],
      ['message_delta', { type: 'message_delta', delta: { stop_reason: 'tool_use', stop_sequence: null }, usage: { output_tokens: 1 } }],
      ['message_stop', { type: 'message_stop' }],
    ]);
  }
  if (url.includes('/responses')) {
    return sse(res, [
      ['response.created', { type: 'response.created', response: { id: 'resp_1' } }],
      ['response.output_item.done', { type: 'response.output_item.done', item: { type: 'function_call', id: 'fc_1', call_id: 'call_1', name: tool.name, arguments: args } }],
      ['response.completed', { type: 'response.completed', response: { id: 'resp_1', output: [], usage: { input_tokens: 1, input_tokens_details: null, output_tokens: 1, output_tokens_details: null, total_tokens: 2 } } }],
    ]);
  }
  const chunk = (delta, finish) => ({ id: 'chatcmpl-1', object: 'chat.completion.chunk', created: 1, model: 'x', choices: [{ index: 0, delta, finish_reason: finish }] });
  return sse(res, [
    [null, chunk({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: 'call_1', type: 'function', function: { name: tool.name, arguments: args } }] }, null)],
    [null, chunk({}, 'tool_calls')],
    [null, '[DONE]'],
  ]);
}

function answer(res, url) {
  if (url.includes('/messages')) {
    return sse(res, [
      ['message_start', { type: 'message_start', message: { id: 'msg_2', type: 'message', role: 'assistant', model: 'x', content: [], stop_reason: null, usage: { input_tokens: 1, output_tokens: 1 } } }],
      ['content_block_start', { type: 'content_block_start', index: 0, content_block: { type: 'text', text: '' } }],
      ['content_block_delta', { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'done' } }],
      ['content_block_stop', { type: 'content_block_stop', index: 0 }],
      ['message_delta', { type: 'message_delta', delta: { stop_reason: 'end_turn', stop_sequence: null }, usage: { output_tokens: 1 } }],
      ['message_stop', { type: 'message_stop' }],
    ]);
  }
  if (url.includes('/responses')) {
    return sse(res, [
      ['response.created', { type: 'response.created', response: { id: 'resp_2' } }],
      ['response.output_item.done', { type: 'response.output_item.done', item: { type: 'message', id: 'msg_2', role: 'assistant', content: [{ type: 'output_text', text: 'done' }] } }],
      ['response.completed', { type: 'response.completed', response: { id: 'resp_2', output: [], usage: { input_tokens: 1, input_tokens_details: null, output_tokens: 1, output_tokens_details: null, total_tokens: 2 } } }],
    ]);
  }
  const chunk = (delta, finish) => ({ id: 'chatcmpl-2', object: 'chat.completion.chunk', created: 1, model: 'x', choices: [{ index: 0, delta, finish_reason: finish }] });
  return sse(res, [
    [null, chunk({ role: 'assistant', content: 'done' }, null)],
    [null, chunk({}, 'stop')],
    [null, '[DONE]'],
  ]);
}

// shellModel starts the server. command is what the agent is asked to run.
// s.requests holds the bodies of the requests that came after the tool call,
// which hold what it printed. s.called says whether a tool call was made, and
// s.tool its name.
function shellModel(command) {
  return new Promise((resolve) => {
    const s = http.createServer((req, res) => {
      let b = '';
      req.on('data', (d) => { b += d; });
      req.on('end', () => {
        let body;
        try { body = JSON.parse(b); } catch { body = null; }
        const fail = () => {
          res.statusCode = 400;
          res.setHeader('content-type', 'application/json');
          res.end('{"error":{"message":"fake","type":"invalid_request_error"}}');
        };
        if (!body || req.method !== 'POST') return fail();
        if (hasToolOutput(body)) {
          s.requests.push(b);
          return answer(res, req.url);
        }
        const tool = !s.called && body.stream ? pickTool(body) : null;
        if (!tool) return fail();
        s.called = true;
        s.tool = tool.name;
        return toolCall(res, req.url, tool, command);
      });
    });
    s.requests = [];
    s.called = false;
    s.tool = null;
    s.reset = () => { s.requests.length = 0; s.called = false; s.tool = null; };
    s.listen(0, '127.0.0.1', () => resolve(s));
  });
}

module.exports = { shellModel };
