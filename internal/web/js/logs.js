/* menshen dashboard: Audit Logs page (Alpine component). */
import { looksLikeSSE, isSSEStream, mergeToolCallDelta, assembleSSE } from './sse.js';

const SAFE_PREVIEW_LIMIT = 256 * 1024; // 256 KB safe threshold

function logsPage() {
    return {
        days: 14,
        logs: [],
        total: 0,
        loading: false,
        error: '',
        searchQuery: '',
        statusFilter: 'all',
        activeLogId: '',
        detailLoading: false,
        selectedLog: null,
        activeBodyTab: 'request',
        viewMode: 'messages', // 'messages' (default unfolded) or 'raw'
        wrapLines: true,
        sseAssembled: true, // SSE raw view defaults to assembled JSON; toggle to see the original stream
        forceFullRender: false,
        showReasoning: true,
        copiedTarget: null,
        visibleReqMessages: 30,
        focusedLogIdx: -1,
        focusedMsgIdx: -1,
        showShortcuts: false,
        _lastGTime: 0,
        _rawCacheKey: '',
        _rawCacheVal: '',
        _searchTimer: null,

        // Parsed representations
        parsedRequest: { messages: [], paramsList: [], prompt: null, rawText: '' },
        parsedResponse: { content: '', reasoning: '', isStream: false, role: 'assistant', finishReason: '', error: null, tool_calls: null },

        init() {
            const urlParams = new URLSearchParams(window.location.search);
            if (urlParams.has('days')) {
                const d = parseInt(urlParams.get('days'), 10);
                if ([7, 14, 30, 90].includes(d)) this.days = d;
            }

            // Check for permalink ID in URL (either ?id=... or /logs/...)
            let initialId = urlParams.get('id');
            if (!initialId && window.location.pathname.startsWith('/logs/')) {
                const parts = window.location.pathname.split('/');
                if (parts.length >= 3 && parts[2]) {
                    initialId = decodeURIComponent(parts[2]);
                }
            }

            if (initialId) {
                this.showDetail(initialId, false);
                this.fetchLogs(true);
            } else {
                this.fetchLogs();
            }

            // Handle Browser Back / Forward buttons
            window.addEventListener('popstate', (e) => {
                const params = new URLSearchParams(window.location.search);
                let id = params.get('id');
                if (!id && window.location.pathname.startsWith('/logs/')) {
                    const parts = window.location.pathname.split('/');
                    if (parts.length >= 3 && parts[2]) {
                        id = decodeURIComponent(parts[2]);
                    }
                }
                if (id) {
                    this.showDetail(id, false);
                } else {
                    this.closeDetail(false);
                }
            });
        },

        // Generate fixed permalink URL
        getPermalink(id) {
            if (!id) return '/logs';
            return '/logs/' + encodeURIComponent(id);
        },

        copyPermalink() {
            if (!this.selectedLog) return;
            const url = window.location.origin + this.getPermalink(this.selectedLog.id);
            this.copyText(url, 'link');
        },

        logsQueryParams(offset) {
            const params = new URLSearchParams({
                days: this.days,
                limit: 100,
                offset: offset,
            });
            const q = this.searchQuery.trim();
            if (q) params.set('q', q);
            if (this.statusFilter !== 'all') params.set('status', this.statusFilter);
            return params.toString();
        },

        fetchLogs(silent = false) {
            this.loading = true;
            this.focusedLogIdx = -1;
            fetchJSON('/__report/logs?' + this.logsQueryParams(0))
                .then(page => {
                    this.logs = page.entries || [];
                    this.total = page.total || 0;
                    if (!silent && !this.activeLogId) {
                        this.error = '';
                    }
                })
                .catch(err => {
                    if (!silent && !this.activeLogId) {
                        this.error = 'Failed to load audit logs: ' + err.message;
                    }
                })
                .finally(() => {
                    this.loading = false;
                });
        },

        loadMoreLogs() {
            this.loading = true;
            fetchJSON('/__report/logs?' + this.logsQueryParams(this.logs.length))
                .then(page => {
                    this.logs = this.logs.concat(page.entries || []);
                    this.total = page.total || 0;
                })
                .catch(err => {
                    this.error = 'Failed to load more logs: ' + err.message;
                })
                .finally(() => {
                    this.loading = false;
                });
        },

        scheduleFetch() {
            clearTimeout(this._searchTimer);
            this._searchTimer = setTimeout(() => this.fetchLogs(), 300);
        },

        async deleteLog() {
            if (!this.selectedLog) return;
            if (!confirm('Delete this log entry? This cannot be undone.')) return;
            const id = this.selectedLog.id;
            try {
                const res = await fetch('/__report/log?id=' + encodeURIComponent(id), { method: 'DELETE' });
                if (!res.ok) throw new Error('HTTP ' + res.status);
                this.logs = this.logs.filter(l => l.id !== id);
                this.total = Math.max(0, this.total - 1);
                this.closeDetail();
            } catch (err) {
                this.error = 'Failed to delete log: ' + err.message;
            }
        },

        showDetail(id, pushState = true) {
            this.activeLogId = id;
            this.selectedLog = null;
            this.detailLoading = true;
            this.error = '';
            this.forceFullRender = false;
            this.sseAssembled = true;
            this.copiedTarget = null;
            this.viewMode = 'messages';
            this.showReasoning = true;
            this.visibleReqMessages = 30;
            this.focusedMsgIdx = -1;

            // Update URL permalink
            if (pushState) {
                const newUrl = this.getPermalink(id) + (this.days !== 14 ? '?days=' + this.days : '');
                history.pushState({ logId: id }, '', newUrl);
            }

            fetch('/__report/log?id=' + encodeURIComponent(id))
                .then(res => {
                    if (!res.ok) throw new Error('HTTP ' + res.status);
                    return res.json();
                })
                .then(data => {
                    if (this.activeLogId !== id) return;
                    this.selectedLog = Object.freeze(data);
                    this.activeBodyTab = 'request';
                    this.parsePayloads(data);
                    window.scrollTo({ top: 0 });
                })
                .catch(err => {
                    if (this.activeLogId === id) {
                        this.error = 'Failed to load log detail (' + id + '): ' + err.message;
                    }
                })
                .finally(() => {
                    if (this.activeLogId === id) {
                        this.detailLoading = false;
                    }
                });
        },

        closeDetail(pushState = true) {
            if (!this.activeLogId) return;
            this.activeLogId = '';
            this.selectedLog = null;
            this.detailLoading = false;
            this.forceFullRender = false;

            // Revert URL to /logs
            if (pushState) {
                const newUrl = '/logs' + (this.days !== 14 ? '?days=' + this.days : '');
                history.pushState(null, '', newUrl);
            }

            if (this.logs.length === 0) {
                this.fetchLogs();
            }
        },

        // Extract and format message content from various formats (string, array of parts, object)
        formatContentPart(content) {
            if (content === null || content === undefined) return '';
            if (typeof content === 'string') return content;
            if (Array.isArray(content)) {
                return content.map(part => {
                    if (part.type === 'text') return part.text || '';
                    if (part.type === 'image_url') {
                        const url = part.image_url?.url || '';
                        const shortUrl = url.length > 60 ? url.slice(0, 60) + '...' : url;
                        return `[Image: ${shortUrl}]`;
                    }
                    if (part.type === 'image') {
                        const mediaType = part.source?.media_type || 'image';
                        return `[Image: ${mediaType}]`;
                    }
                    if (part.type === 'tool_use') {
                        return `[Tool Use: ${part.name}(${JSON.stringify(part.input || {})})]`;
                    }
                    if (part.type === 'tool_result') {
                        const text = typeof part.content === 'string' ? part.content : this.formatContentPart(part.content);
                        return `[Tool Result: ${text}]`;
                    }
                    if (part.type === 'thinking') {
                        return part.thinking || '';
                    }
                    return JSON.stringify(part);
                }).filter(Boolean).join('\n\n');
            }
            if (typeof content === 'object') {
                return JSON.stringify(content, null, 2);
            }
            return String(content);
        },

        // Parse both request and response into unfolded message structures
        parsePayloads(log) {
            // 1. Parse Request
            const rawReq = log.request_body || '';
            let reqMessages = [];
            let reqParams = [];
            let prompt = null;

            if (rawReq) {
                try {
                    const parsed = JSON.parse(rawReq);
                    // Support Anthropic top-level system prompt
                    if (parsed.system) {
                        reqMessages.push({
                            role: 'system',
                            content: this.formatContentPart(parsed.system),
                            _collapsed: false
                        });
                    }
                    if (Array.isArray(parsed.messages)) {
                        for (const m of parsed.messages) {
                            reqMessages.push({
                                role: m.role || 'user',
                                content: this.formatContentPart(m.content),
                                tool_calls: m.tool_calls ? Object.freeze(m.tool_calls) : undefined,
                                _collapsed: false
                            });
                        }
                    } else if (parsed.prompt) {
                        prompt = this.formatContentPart(parsed.prompt);
                    } else if (parsed.input) {
                        prompt = this.formatContentPart(parsed.input);
                    }

                    // Extract key parameters (summarize large arrays/objects to avoid bloated pills)
                    for (const [k, v] of Object.entries(parsed)) {
                        if (!['messages', 'prompt', 'input', 'system'].includes(k)) {
                            let displayVal;
                            if (Array.isArray(v)) {
                                displayVal = v.length + ' items';
                            } else if (v && typeof v === 'object') {
                                const s = JSON.stringify(v);
                                displayVal = s.length > 80 ? s.slice(0, 77) + '...' : s;
                            } else {
                                displayVal = String(v);
                            }
                            reqParams.push({ key: k, value: displayVal });
                        }
                    }
                } catch (e) {
                    prompt = rawReq;
                }
            }

            this.parsedRequest = {
                messages: reqMessages,
                paramsList: reqParams,
                prompt: prompt,
                rawText: rawReq,
                _promptCollapsed: false
            };

            // 2. Parse Response
            const rawResp = log.response_body || '';
            let respContent = '';
            let respReasoning = '';
            let respRole = 'assistant';
            let respFinish = '';
            let isStream = false;
            let respError = null;
            let toolCalls = null;

            if (rawResp) {
                // Check for SSE Stream format (supports OpenAI and Anthropic SSE)
                const isSSE = isSSEStream(rawResp);
                if (isSSE) {
                    isStream = true;
                    const lines = rawResp.split('\n');
                    for (const line of lines) {
                        const trimmed = line.trim();
                        if (!trimmed.startsWith('data:')) continue;
                        const payload = trimmed.slice(5).trim();
                        if (!payload || payload === '[DONE]') continue;
                        try {
                            const chunk = JSON.parse(payload);
                            // OpenAI SSE format
                            if (chunk.choices && chunk.choices[0]) {
                                const c = chunk.choices[0];
                                const delta = c.delta || {};
                                if (delta.role) respRole = delta.role;
                                if (delta.content) respContent += delta.content;
                                if (delta.reasoning_content) respReasoning += delta.reasoning_content;
                                if (c.finish_reason) respFinish = c.finish_reason;
                                if (delta.tool_calls) {
                                    if (!toolCalls) toolCalls = [];
                                    // Streaming deltas carry fragments of one tool call per
                                    // index: merge id/type/name and append arguments chunks.
                                    for (const tc of delta.tool_calls) mergeToolCallDelta(toolCalls, tc);
                                }
                            }
                            // Anthropic SSE format
                            else if (chunk.type) {
                                if (chunk.type === 'message_start' && chunk.message) {
                                    if (chunk.message.role) respRole = chunk.message.role;
                                } else if (chunk.type === 'content_block_start' && chunk.content_block) {
                                    if (chunk.content_block.type === 'tool_use') {
                                        if (!toolCalls) toolCalls = [];
                                        toolCalls.push(chunk.content_block);
                                    }
                                } else if (chunk.type === 'content_block_delta' && chunk.delta) {
                                    if (chunk.delta.type === 'text_delta') {
                                        respContent += (chunk.delta.text || '');
                                    } else if (chunk.delta.type === 'thinking_delta') {
                                        respReasoning += (chunk.delta.thinking || '');
                                    } else if (chunk.delta.type === 'input_json_delta') {
                                        if (toolCalls && toolCalls.length > 0) {
                                            const lastTool = toolCalls[toolCalls.length - 1];
                                            lastTool._raw_json = (lastTool._raw_json || '') + (chunk.delta.partial_json || '');
                                        }
                                    }
                                } else if (chunk.type === 'message_delta' && chunk.delta) {
                                    if (chunk.delta.stop_reason) respFinish = chunk.delta.stop_reason;
                                }
                            }
                        } catch (e) {}
                    }

                    // Reconstruct input JSON for streamed tool calls
                    if (toolCalls) toolCalls = toolCalls.filter(Boolean);
                    if (toolCalls && toolCalls.length > 0) {
                        for (const t of toolCalls) {
                            if (t._raw_json) {
                                try {
                                    t.input = JSON.parse(t._raw_json);
                                } catch (e) {
                                    t.input = { _raw: t._raw_json };
                                }
                                delete t._raw_json;
                            }
                        }
                    }
                } else {
                    // Standard JSON response
                    try {
                        const parsed = JSON.parse(rawResp);
                        if (parsed.error) {
                            respError = parsed.error.message || JSON.stringify(parsed.error);
                        }
                        // OpenAI format
                        if (Array.isArray(parsed.choices) && parsed.choices[0]) {
                            const c = parsed.choices[0];
                            const m = c.message || {};
                            if (m.role) respRole = m.role;
                            respContent = this.formatContentPart(m.content);
                            if (m.reasoning_content) respReasoning = m.reasoning_content;
                            if (c.finish_reason) respFinish = c.finish_reason;
                            if (m.tool_calls) toolCalls = m.tool_calls;
                        }
                        // Anthropic format
                        else if (parsed.content !== undefined && (parsed.type === 'message' || parsed.role)) {
                            if (parsed.role) respRole = parsed.role;
                            if (parsed.stop_reason) respFinish = parsed.stop_reason;
                            if (Array.isArray(parsed.content)) {
                                let textParts = [];
                                for (const block of parsed.content) {
                                    if (block.type === 'text') {
                                        textParts.push(block.text || '');
                                    } else if (block.type === 'thinking') {
                                        respReasoning += (block.thinking || '');
                                    } else if (block.type === 'tool_use') {
                                        if (!toolCalls) toolCalls = [];
                                        toolCalls.push(block);
                                    } else {
                                        textParts.push(this.formatContentPart(block));
                                    }
                                }
                                respContent = textParts.join('\n\n');
                            } else if (typeof parsed.content === 'string') {
                                respContent = parsed.content;
                            }
                        }
                    } catch (e) {
                        respContent = rawResp;
                    }
                }
            }

            if (log.status_code >= 400 && !respError && rawResp) {
                respError = `HTTP ${log.status_code}`;
            }

            this.parsedResponse = {
                content: respContent,
                reasoning: respReasoning,
                role: respRole,
                finishReason: respFinish,
                isStream: isStream,
                error: respError,
                tool_calls: toolCalls,
                _collapsed: false
            };
        },

        setAllMessagesCollapsed(collapsed) {
            if (this.parsedRequest && this.parsedRequest.messages) {
                this.parsedRequest.messages.forEach(m => m._collapsed = collapsed);
            }
        },

        jumpToLatestMessage() {
            const total = this.parsedRequest?.messages?.length || 0;
            if (total === 0) return;
            if (this.visibleReqMessages < total) {
                this.visibleReqMessages = total;
            }
            this.focusedMsgIdx = total - 1;
            this.$nextTick(() => {
                const list = document.getElementById('req-messages-list');
                const blocks = list?.querySelectorAll('.step-block');
                const last = blocks && blocks.length > 0 ? blocks[blocks.length - 1] : null;
                if (last) {
                    last.scrollIntoView({ behavior: 'smooth', block: 'end' });
                }
            });
        },

        moveMessageFocus(delta) {
            const total = this.parsedRequest?.messages?.length || 0;
            if (total === 0 || this.viewMode !== 'messages' || this.activeBodyTab !== 'request') return;
            let next = this.focusedMsgIdx;
            if (next < 0) {
                next = delta > 0 ? 0 : total - 1;
            } else {
                next = Math.max(0, Math.min(total - 1, next + delta));
            }
            if (next >= this.visibleReqMessages) {
                this.visibleReqMessages = Math.min(total, next + 10);
            }
            this.focusedMsgIdx = next;
            this.$nextTick(() => {
                const el = document.querySelector(`#req-messages-list .step-block[data-msg-idx="${next}"]`);
                if (el) el.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
            });
        },

        toggleAllMessages() {
            const msgs = this.parsedRequest?.messages || [];
            if (msgs.length === 0) return;
            const allCollapsed = msgs.every(m => !!m._collapsed);
            this.setAllMessagesCollapsed(!allCollapsed);
        },

        moveLogFocus(delta) {
            const total = this.logs.length;
            if (total === 0) return;
            let next = this.focusedLogIdx;
            if (next < 0) {
                next = delta > 0 ? 0 : total - 1;
            } else {
                next = Math.max(0, Math.min(total - 1, next + delta));
            }
            this.focusedLogIdx = next;
            this.$nextTick(() => {
                const row = document.querySelector(`tr[data-log-idx="${next}"]`);
                if (row) row.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
            });
        },

        switchDetailLog(delta) {
            if (!this.activeLogId || this.logs.length === 0) return;
            const cur = this.logs.findIndex(l => l.id === this.activeLogId);
            if (cur < 0) return;
            const next = Math.max(0, Math.min(this.logs.length - 1, cur + delta));
            if (next !== cur && this.logs[next]) {
                this.focusedLogIdx = next;
                this.showDetail(this.logs[next].id);
            }
        },

        handleKeydown(e) {
            if (e.ctrlKey || e.metaKey || e.altKey) return;

            if (e.key === 'Escape') {
                if (this.showShortcuts) {
                    this.showShortcuts = false;
                    return;
                }
                if (isEditableTarget(e.target)) {
                    e.target.blur();
                    return;
                }
                if (this.activeLogId) {
                    this.closeDetail();
                }
                return;
            }

            if (isEditableTarget(e.target)) return;

            if (e.key === '?') {
                e.preventDefault();
                this._lastGTime = 0;
                this.showShortcuts = !this.showShortcuts;
                return;
            }
            if (this.showShortcuts) return;
            if (e.key !== 'g') this._lastGTime = 0;

            if (!this.activeLogId) {
                if (e.key === '/') {
                    e.preventDefault();
                    const input = document.getElementById('logs-search');
                    if (input) {
                        input.focus();
                        input.select();
                    }
                } else if (e.key === 'j') {
                    e.preventDefault();
                    this.moveLogFocus(1);
                } else if (e.key === 'k') {
                    e.preventDefault();
                    this.moveLogFocus(-1);
                } else if (e.key === 'Enter' && this.focusedLogIdx >= 0 && this.logs[this.focusedLogIdx]) {
                    e.preventDefault();
                    this.showDetail(this.logs[this.focusedLogIdx].id);
                }
                return;
            }

            // Detail view shortcuts
            if (e.key === 'j') {
                e.preventDefault();
                this.moveMessageFocus(1);
            } else if (e.key === 'k') {
                e.preventDefault();
                this.moveMessageFocus(-1);
            } else if (e.key === 'o') {
                const msgs = this.parsedRequest?.messages || [];
                if (this.viewMode === 'messages' && this.activeBodyTab === 'request' && this.focusedMsgIdx >= 0 && msgs[this.focusedMsgIdx]) {
                    e.preventDefault();
                    msgs[this.focusedMsgIdx]._collapsed = !msgs[this.focusedMsgIdx]._collapsed;
                }
            } else if (e.key === 'J') {
                e.preventDefault();
                this.switchDetailLog(1);
            } else if (e.key === 'K') {
                e.preventDefault();
                this.switchDetailLog(-1);
            } else if (e.key === '1') {
                e.preventDefault();
                this.activeBodyTab = 'request';
            } else if (e.key === '2') {
                e.preventDefault();
                this.activeBodyTab = 'response';
            } else if (e.key === 'c') {
                if (this.viewMode === 'messages' && this.activeBodyTab === 'request') {
                    e.preventDefault();
                    this.toggleAllMessages();
                }
            } else if (e.key === 'G') {
                if (this.viewMode === 'messages' && this.activeBodyTab === 'request') {
                    e.preventDefault();
                    this.jumpToLatestMessage();
                } else {
                    e.preventDefault();
                    window.scrollTo({ top: document.documentElement.scrollHeight, behavior: 'smooth' });
                }
            } else if (e.key === 'g') {
                const now = Date.now();
                if (now - this._lastGTime < 450) {
                    this._lastGTime = 0;
                    e.preventDefault();
                    if (this.viewMode === 'messages' && this.activeBodyTab === 'request' && (this.parsedRequest?.messages?.length || 0) > 0) {
                        this.focusedMsgIdx = 0;
                    }
                    window.scrollTo({ top: 0, behavior: 'smooth' });
                } else {
                    this._lastGTime = now;
                }
            }
        },

        getCurrentRawBody() {
            if (!this.selectedLog) return '';
            return this.activeBodyTab === 'request' 
                ? (this.selectedLog.request_body || '') 
                : (this.selectedLog.response_body || '');
        },

        currentBodyLength() {
            return this.getCurrentRawBody().length;
        },

        currentBodyIsSSE() {
            return looksLikeSSE(this.getCurrentRawBody());
        },

        // Pretty-printed final JSON reconstructed from SSE chunks, or null
        assembledSSEText() {
            if (!this.currentBodyIsSSE()) return null;
            const obj = assembleSSE(this.getCurrentRawBody());
            return obj ? JSON.stringify(obj, null, 2) : null;
        },

        currentBodyIsLarge() {
            return this.currentBodyLength() > SAFE_PREVIEW_LIMIT;
        },

        renderCurrentRawBody() {
            const raw = this.getCurrentRawBody();
            const assembled = this.sseAssembled && this.currentBodyIsSSE();
            const key = this.activeBodyTab + '|' + (this.selectedLog?.id || '') + '|' + this.forceFullRender + '|' + raw.length + '|' + assembled;
            if (key === this._rawCacheKey) return this._rawCacheVal;

            let text = raw;
            let pretty = false;
            if (assembled) {
                const merged = this.assembledSSEText();
                if (merged) { text = merged; pretty = true; }
            }

            let out;
            if (!raw) {
                out = '(empty body)';
            } else if (text.length > SAFE_PREVIEW_LIMIT && !this.forceFullRender) {
                out = text.slice(0, SAFE_PREVIEW_LIMIT) + '\n\n... [Truncated: showing first ' + formatBytes(SAFE_PREVIEW_LIMIT) + ' of ' + formatBytes(text.length) + '. Use "Download" or "Copy" to retrieve full payload]';
            } else if (!pretty) {
                try {
                    out = JSON.stringify(JSON.parse(text), null, 2);
                } catch (e) {
                    out = text;
                }
            } else {
                out = text;
            }
            this._rawCacheKey = key;
            this._rawCacheVal = out;
            return out;
        },

        // Copy either current message text or full body
        copyCurrentContent() {
            let text = '';
            if (this.viewMode === 'raw') {
                text = (this.sseAssembled && this.assembledSSEText()) || this.getCurrentRawBody();
            } else if (this.activeBodyTab === 'request') {
                if (this.parsedRequest.messages && this.parsedRequest.messages.length > 0) {
                    text = this.parsedRequest.messages.map(m => `[${m.role.toUpperCase()}]\n${m.content}`).join('\n\n---\n\n');
                } else {
                    text = this.parsedRequest.prompt || this.parsedRequest.rawText;
                }
            } else {
                text = this.parsedResponse.content;
                if (this.parsedResponse.reasoning) {
                    text = `[REASONING]\n${this.parsedResponse.reasoning}\n\n[RESPONSE]\n${text}`;
                }
            }

            if (!text) return;
            copyToClipboard(text).then(() => {
                this.copiedTarget = 'content';
                setTimeout(() => { this.copiedTarget = null; }, 2000);
            }).catch(() => { this.error = 'Clipboard copy failed'; });
        },

        copyText(text, targetName) {
            if (!text) return;
            copyToClipboard(text).then(() => {
                this.copiedTarget = targetName;
                setTimeout(() => { this.copiedTarget = null; }, 2000);
            }).catch(() => { this.error = 'Clipboard copy failed'; });
        },

        // Build a shell-safe curl command using placeholders so no secrets are
        // embedded in the copied snippet.
        buildCurlCommand(log) {
            if (!log || !log.request_body) return '';
            const quote = s => "'" + String(s).replace(/'/g, "'\\''") + "'";
            const path = (log.path || '/chat/completions').startsWith('/')
                ? (log.path || '/chat/completions')
                : '/' + log.path;
            const body = log.request_body;
            return [
                `curl -X POST "\${MENSHEN_BASE_URL:-http://127.0.0.1:8080}"${quote(path)}`,
                `  -H 'Content-Type: application/json'`,
                `  -H "Authorization: Bearer \${MENSHEN_TOKEN:-}"`,
                `  --data-raw ${quote(body)}`
            ].join(' \\\n');
        },

        copyCurl() {
            const cmd = this.buildCurlCommand(this.selectedLog);
            if (!cmd) return;
            this.copyText(cmd, 'curl');
        },

        // Download exact raw body: JSON for plain responses, text for SSE streams
        downloadCurrentBody() {
            const text = this.getCurrentRawBody();
            if (!text || !this.selectedLog) return;
            const merged = this.sseAssembled ? this.assembledSSEText() : null;
            if (merged) {
                downloadFile(`${this.activeBodyTab}_${this.selectedLog.id}.json`, merged, 'application/json;charset=utf-8;');
            } else if (this.currentBodyIsSSE()) {
                downloadFile(`${this.activeBodyTab}_${this.selectedLog.id}.txt`, text, 'text/plain;charset=utf-8;');
            } else {
                downloadFile(`${this.activeBodyTab}_${this.selectedLog.id}.json`, text, 'application/json;charset=utf-8;');
            }
        },

        formatStatus(code) {
            if (!code) return '-';
            if (code === 499) return '499 Canceled';
            return String(code);
        },

        statusBadgeClass(code) {
            if (!code) return 'status-pill';
            if (code >= 200 && code < 300) return 'status-pill status-ok';
            if (code === 499) return 'status-pill status-cancel';
            return 'status-pill status-err';
        },

        getReqMsgCount(log) {
            if (log.messages_count !== undefined && log.messages_count !== null) return log.messages_count;
            return 0;
        },

        formatPreview(text) {
            if (!text) return '-';
            return text.replace(/[\r\n\t]+/g, ' ').trim() || '-';
        }
    }
}

// Register the component before Alpine auto-starts (this module loads first).
document.addEventListener('alpine:init', () => {
    window.Alpine.data('logsPage', logsPage);
});
