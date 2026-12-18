/* menshen dashboard: pure SSE parsing helpers.
 * Supports OpenAI chat.completion.chunk and Anthropic message event streams. */

// Loose prefix check: does this body look like an SSE stream at all?
export function looksLikeSSE(text) {
    const trimmed = (text || '').trimStart();
    return trimmed.startsWith('data:') || trimmed.startsWith('event:');
}

// Strict check used by the Messages view: prefix plus a known stream marker.
export function isSSEStream(text) {
    const raw = text || '';
    const trimmed = raw.trim();
    return (trimmed.startsWith('data:') || trimmed.startsWith('event:')) &&
        raw.includes('data:') &&
        (raw.includes('[DONE]') || raw.includes('"delta"') || raw.includes('content_block_delta') ||
            raw.includes('message_stop') || raw.includes('event: message_start'));
}

// Merge one OpenAI streaming tool_call fragment into an array, keyed by index.
// The first fragment carries id/type/name; later fragments append arguments.
export function mergeToolCallDelta(toolCalls, tc) {
    const idx = typeof tc.index === 'number' ? tc.index : toolCalls.length;
    let slot = toolCalls[idx];
    if (!slot) slot = toolCalls[idx] = { type: 'function', function: { name: '', arguments: '' } };
    if (tc.id) slot.id = tc.id;
    if (tc.type) slot.type = tc.type;
    if (tc.function) {
        if (tc.function.name) slot.function.name += tc.function.name;
        if (tc.function.arguments) slot.function.arguments += tc.function.arguments;
    }
    return toolCalls;
}

// Merge SSE stream chunks into a final non-streaming response object.
// Returns an OpenAI chat.completion or an Anthropic message, or null if nothing
// parseable was found.
export function assembleSSE(raw) {
    let openai = null;
    let anthropic = null;
    for (const line of (raw || '').split('\n')) {
        const trimmed = line.trim();
        if (!trimmed.startsWith('data:')) continue;
        const payload = trimmed.slice(5).trim();
        if (!payload || payload === '[DONE]') continue;
        let chunk;
        try { chunk = JSON.parse(payload); } catch (e) { continue; }

        if (Array.isArray(chunk.choices)) {
            if (!openai) openai = { id: chunk.id, model: chunk.model, created: chunk.created, choices: {}, usage: null };
            if (chunk.usage) openai.usage = chunk.usage;
            for (const c of chunk.choices) {
                const idx = c.index || 0;
                let slot = openai.choices[idx];
                if (!slot) slot = openai.choices[idx] = { role: 'assistant', content: '', reasoning: '', finish: null, toolCalls: [] };
                const d = c.delta || {};
                if (d.role) slot.role = d.role;
                if (d.content) slot.content += d.content;
                if (d.reasoning_content) slot.reasoning += d.reasoning_content;
                if (c.finish_reason) slot.finish = c.finish_reason;
                if (Array.isArray(d.tool_calls)) {
                    for (const tc of d.tool_calls) mergeToolCallDelta(slot.toolCalls, tc);
                }
            }
        } else if (chunk.type) {
            if (chunk.type === 'message_start' && chunk.message) {
                anthropic = JSON.parse(JSON.stringify(chunk.message));
                anthropic.content = [];
                anthropic._blocks = {};
            } else if (anthropic) {
                if (chunk.type === 'content_block_start') {
                    anthropic._blocks[chunk.index] = JSON.parse(JSON.stringify(chunk.content_block || {}));
                } else if (chunk.type === 'content_block_delta' && chunk.delta) {
                    const b = anthropic._blocks[chunk.index];
                    if (!b) continue;
                    if (chunk.delta.type === 'text_delta') b.text = (b.text || '') + (chunk.delta.text || '');
                    else if (chunk.delta.type === 'thinking_delta') b.thinking = (b.thinking || '') + (chunk.delta.thinking || '');
                    else if (chunk.delta.type === 'input_json_delta') b._raw = (b._raw || '') + (chunk.delta.partial_json || '');
                } else if (chunk.type === 'content_block_stop') {
                    const b = anthropic._blocks[chunk.index];
                    if (b && b._raw !== undefined) {
                        try { b.input = b._raw ? JSON.parse(b._raw) : {}; } catch (e) { b.input = { _raw: b._raw }; }
                        delete b._raw;
                    }
                } else if (chunk.type === 'message_delta') {
                    if (chunk.delta && chunk.delta.stop_reason) anthropic.stop_reason = chunk.delta.stop_reason;
                    if (chunk.usage && anthropic.usage) Object.assign(anthropic.usage, chunk.usage);
                }
            }
        }
    }

    if (openai) {
        const choices = Object.keys(openai.choices).map(Number).sort((a, b) => a - b).map(i => {
            const s = openai.choices[i];
            const message = { role: s.role, content: s.content };
            if (s.reasoning) message.reasoning_content = s.reasoning;
            const tools = s.toolCalls.filter(Boolean);
            if (tools.length) message.tool_calls = tools;
            return { index: i, message, finish_reason: s.finish };
        });
        const out = { id: openai.id, object: 'chat.completion', created: openai.created, model: openai.model, choices };
        if (openai.usage) out.usage = openai.usage;
        return out;
    }
    if (anthropic) {
        const blocks = anthropic._blocks;
        anthropic.content = Object.keys(blocks).map(Number).sort((a, b) => a - b).map(i => blocks[i]);
        delete anthropic._blocks;
        return anthropic;
    }
    return null;
}
