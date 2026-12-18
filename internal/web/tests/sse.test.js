// Run: node --test internal/web/tests/
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { looksLikeSSE, isSSEStream, mergeToolCallDelta, assembleSSE } from '../js/sse.js';

const sse = (objs) => objs.map(o => 'data: ' + JSON.stringify(o)).join('\n\n') + '\n\ndata: [DONE]\n\n';

test('looksLikeSSE detects data:/event: prefixes only', () => {
    assert.equal(looksLikeSSE('data: {"a":1}'), true);
    assert.equal(looksLikeSSE('  event: message_start'), true);
    assert.equal(looksLikeSSE('{"choices":[]}'), false);
    assert.equal(looksLikeSSE(''), false);
    assert.equal(looksLikeSSE(null), false);
});

test('isSSEStream requires a known stream marker', () => {
    assert.equal(isSSEStream('data: {"choices":[{"delta":{}}]}\n\ndata: [DONE]'), true);
    assert.equal(isSSEStream('event: message_start\ndata: {}'), true);
    assert.equal(isSSEStream('data: {"plain":"json"}'), false);
    assert.equal(isSSEStream('{"choices":[]}'), false);
});

test('mergeToolCallDelta merges fragments by index', () => {
    const calls = [];
    mergeToolCallDelta(calls, { id: 'call_1', type: 'function', index: 0, function: { name: 'read', arguments: '' } });
    mergeToolCallDelta(calls, { index: 0, function: { arguments: '{"path":' } });
    mergeToolCallDelta(calls, { index: 0, function: { arguments: '"a.txt"}' } });
    assert.equal(calls.length, 1);
    assert.equal(calls[0].id, 'call_1');
    assert.equal(calls[0].function.name, 'read');
    assert.deepEqual(JSON.parse(calls[0].function.arguments), { path: 'a.txt' });
});

test('mergeToolCallDelta keeps parallel tool calls separate', () => {
    const calls = [];
    mergeToolCallDelta(calls, { id: 'a', index: 0, function: { name: 'f', arguments: '{}' } });
    mergeToolCallDelta(calls, { id: 'b', index: 1, function: { name: 'g', arguments: '{}' } });
    assert.equal(calls.length, 2);
    assert.equal(calls[0].id, 'a');
    assert.equal(calls[1].id, 'b');
});

test('assembleSSE merges OpenAI text, reasoning, finish_reason and usage', () => {
    const r = assembleSSE(sse([
        { model: 'qwen4-max', id: 'chatcmpl-b604', created: 1797603684, object: 'chat.completion.chunk', usage: null, choices: [{ index: 0, delta: { role: 'assistant', content: '', reasoning_content: '' }, finish_reason: null }] },
        { id: 'chatcmpl-b604', choices: [{ index: 0, delta: { reasoning_content: 'The', content: '' }, finish_reason: null }] },
        { id: 'chatcmpl-b604', choices: [{ index: 0, delta: { reasoning_content: ' user states', content: '' }, finish_reason: null }] },
        { id: 'chatcmpl-b604', choices: [{ index: 0, delta: { content: 'Hello' }, finish_reason: null }] },
        { id: 'chatcmpl-b604', choices: [{ index: 0, delta: { content: ' world' }, finish_reason: 'stop' }] },
        { id: 'chatcmpl-b604', choices: [], usage: { prompt_tokens: 10, completion_tokens: 5, total_tokens: 15 } },
    ]));
    assert.equal(r.object, 'chat.completion');
    assert.equal(r.id, 'chatcmpl-b604');
    assert.equal(r.model, 'qwen4-max');
    assert.equal(r.choices[0].message.content, 'Hello world');
    assert.equal(r.choices[0].message.reasoning_content, 'The user states');
    assert.equal(r.choices[0].finish_reason, 'stop');
    assert.equal(r.usage.total_tokens, 15);
});

test('assembleSSE merges streamed OpenAI tool_calls into one call', () => {
    const frags = ['{"path": "/Users', '/jiacai/gh/m', 'enshen/docs/index.html', '"', ', "limit": 6', '0', '}'];
    const r = assembleSSE(sse([
        { id: 'chatcmpl-x', model: 'm', created: 1, choices: [{ index: 0, delta: { role: 'assistant', tool_calls: [{ id: 'call_625', type: 'function', index: 0, function: { name: 'read', arguments: '' } }] }, finish_reason: null }] },
        ...frags.map(a => ({ id: 'chatcmpl-x', choices: [{ index: 0, delta: { tool_calls: [{ type: 'function', index: 0, function: { arguments: a } }] }, finish_reason: null }] })),
        { id: 'chatcmpl-x', choices: [{ index: 0, delta: {}, finish_reason: 'tool_calls' }] },
    ]));
    const tc = r.choices[0].message.tool_calls;
    assert.equal(tc.length, 1);
    assert.equal(tc[0].id, 'call_625');
    assert.equal(tc[0].function.name, 'read');
    assert.deepEqual(JSON.parse(tc[0].function.arguments), { path: '/Users/jiacai/gh/menshen/docs/index.html', limit: 60 });
    assert.equal(r.choices[0].finish_reason, 'tool_calls');
});

test('assembleSSE handles multiple choices', () => {
    const r = assembleSSE(sse([
        { id: 'c', choices: [{ index: 0, delta: { content: 'A' } }, { index: 1, delta: { content: 'B' } }] },
        { id: 'c', choices: [{ index: 1, delta: { content: 'C' }, finish_reason: 'stop' }, { index: 0, delta: { content: 'D' }, finish_reason: 'stop' }] },
    ]));
    assert.equal(r.choices.length, 2);
    assert.equal(r.choices[0].message.content, 'AD');
    assert.equal(r.choices[1].message.content, 'BC');
});

test('assembleSSE reconstructs Anthropic text + tool_use blocks', () => {
    const r = assembleSSE([
        'event: message_start',
        'data: ' + JSON.stringify({ type: 'message_start', message: { id: 'msg_1', type: 'message', role: 'assistant', model: 'claude', content: [], usage: { input_tokens: 8, output_tokens: 1 } } }),
        'data: ' + JSON.stringify({ type: 'content_block_start', index: 0, content_block: { type: 'text', text: '' } }),
        'data: ' + JSON.stringify({ type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'Hi' } }),
        'data: ' + JSON.stringify({ type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: ' there' } }),
        'data: ' + JSON.stringify({ type: 'content_block_stop', index: 0 }),
        'data: ' + JSON.stringify({ type: 'content_block_start', index: 1, content_block: { type: 'tool_use', id: 'toolu_1', name: 'read', input: {} } }),
        'data: ' + JSON.stringify({ type: 'content_block_delta', index: 1, delta: { type: 'input_json_delta', partial_json: '{"path":' } }),
        'data: ' + JSON.stringify({ type: 'content_block_delta', index: 1, delta: { type: 'input_json_delta', partial_json: ' "a.txt"}' } }),
        'data: ' + JSON.stringify({ type: 'content_block_stop', index: 1 }),
        'data: ' + JSON.stringify({ type: 'message_delta', delta: { stop_reason: 'tool_use' }, usage: { output_tokens: 20 } }),
        'data: ' + JSON.stringify({ type: 'message_stop' }),
    ].join('\n'));
    assert.equal(r.content[0].text, 'Hi there');
    assert.deepEqual(r.content[1].input, { path: 'a.txt' });
    assert.equal(r.stop_reason, 'tool_use');
    assert.equal(r.usage.output_tokens, 20);
    assert.equal(r.usage.input_tokens, 8);
});

test('assembleSSE returns null for non-SSE / empty input', () => {
    assert.equal(assembleSSE('not sse at all'), null);
    assert.equal(assembleSSE(''), null);
    assert.equal(assembleSSE(null), null);
});

test('assembleSSE tolerates malformed data lines', () => {
    const r = assembleSSE('data: {bad json}\ndata: ' + JSON.stringify({ id: 'ok', choices: [{ index: 0, delta: { content: 'hi' }, finish_reason: 'stop' }] }) + '\ndata: [DONE]');
    assert.equal(r.choices[0].message.content, 'hi');
});
