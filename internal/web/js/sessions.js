/* menshen dashboard: Sessions page (Alpine component). */
function sessionsWorkspace() {
    return {
        days: 14,
        sessions: [],
        loading: false,
        error: '',
        hasMoreSessions: false,
        searchQuery: '',
        multiTurnOnly: true,
        errorsOnly: false,
        providerFilter: '',
        providerOptions: [],
        activeSessionId: '',
        selectedSession: null,
        detailLoading: false,
        viewMode: 'timeline',
        visibleSteps: 30,
        collapsedSteps: {},
        focusedStepIdx: -1,
        showShortcuts: false,
        _lastGTime: 0,
        copiedTarget: '',
        _rawCacheKey: '',
        _rawCacheVal: '',

        async init() {
            const urlId = this.getSessionIdFromLocation();
            const listPromise = this.fetchSessions();
            if (urlId) {
                await Promise.all([listPromise, this.selectSession(urlId, false)]);
            } else {
                await listPromise;
                // On desktop, immediately open the most recent session so the workspace is alive.
                const visible = this.filteredSessions();
                if (window.innerWidth > 900 && visible.length > 0) {
                    await this.selectSession(visible[0].id, false);
                }
            }

            window.addEventListener('popstate', async () => {
                const id = this.getSessionIdFromLocation();
                if (id) {
                    await this.selectSession(id, false);
                } else {
                    this.activeSessionId = '';
                    this.selectedSession = null;
                }
            });
        },

        getSessionIdFromLocation() {
            const path = window.location.pathname;
            if (path.startsWith('/sessions/')) {
                const id = decodeURIComponent(path.slice('/sessions/'.length));
                if (id && !id.includes('/')) return id;
            }
            const params = new URLSearchParams(window.location.search);
            return params.get('id') || '';
        },

        getPermalink(id) {
            return `/sessions/${encodeURIComponent(id)}`;
        },

        async fetchSessions() {
            this.loading = true;
            try {
                const data = await fetchJSON(this.sessionsQuery(0));
                this.sessions = data || [];
                this.hasMoreSessions = this.sessions.length === 200;
                this.rememberProviders();
                this.error = '';
            } catch (err) {
                this.error = 'Failed to load sessions: ' + err.message;
                this.sessions = [];
                this.hasMoreSessions = false;
            } finally {
                this.loading = false;
            }
        },

        async loadMoreSessions() {
            this.loading = true;
            try {
                const data = await fetchJSON(this.sessionsQuery(this.sessions.length));
                const batch = data || [];
                this.sessions = this.sessions.concat(batch);
                this.hasMoreSessions = batch.length === 200;
                this.rememberProviders();
            } catch (err) {
                this.error = 'Failed to load more sessions: ' + err.message;
            } finally {
                this.loading = false;
            }
        },

        sessionsQuery(offset) {
            const minTurns = this.multiTurnOnly ? 2 : 1;
            let url = `/__report/sessions?days=${this.days}&min_turns=${minTurns}&limit=200&offset=${offset}`;
            if (this.errorsOnly) url += '&errors_only=true';
            if (this.providerFilter) url += '&provider=' + encodeURIComponent(this.providerFilter);
            return url;
        },

        // Accumulate providers seen so the filter dropdown does not shrink when
        // a provider filter narrows the loaded sessions.
        rememberProviders() {
            const set = new Set(this.providerOptions);
            for (const s of this.sessions) {
                for (const p of (s.providers || [])) if (p) set.add(p);
            }
            this.providerOptions = Array.from(set).sort();
        },

        availableProviders() {
            return this.providerOptions;
        },

        filteredSessions() {
            const q = this.searchQuery.trim().toLowerCase();
            return this.sessions.filter(s => {
                if (this.multiTurnOnly && s.turns <= 1) return false;
                if (!q) return true;
                const haystack = [
                    s.id,
                    s.title,
                    ...(s.providers || []),
                    ...(s.models || [])
                ].join(' ').toLowerCase();
                return haystack.includes(q);
            });
        },

        totalRequestsInView() {
            return this.filteredSessions().reduce((acc, s) => acc + (s.turns || 0), 0);
        },

        visibleStepsList() {
            if (!this.selectedSession || !this.selectedSession.steps) return [];
            return this.selectedSession.steps.slice(0, this.visibleSteps);
        },

        isStepCollapsed(id) {
            return !!this.collapsedSteps[id];
        },

        toggleStep(id) {
            if (this.collapsedSteps[id]) {
                delete this.collapsedSteps[id];
            } else {
                this.collapsedSteps[id] = true;
            }
        },

        allVisibleStepsCollapsed() {
            const list = this.visibleStepsList();
            return list.length > 0 && list.every(s => !!this.collapsedSteps[s.request_id]);
        },

        toggleAllSteps() {
            if (this.allVisibleStepsCollapsed()) {
                this.collapsedSteps = {};
                return;
            }
            const next = {};
            for (const step of (this.selectedSession?.steps || [])) {
                next[step.request_id] = true;
            }
            this.collapsedSteps = next;
        },

        jumpToLatest() {
            const total = this.selectedSession?.steps?.length || 0;
            if (total === 0) return;
            if (this.visibleSteps < total) {
                this.visibleSteps = total;
            }
            this.focusedStepIdx = total - 1;
            this.$nextTick(() => {
                const el = document.getElementById('stage-scroll');
                if (el) el.scrollTo({ top: el.scrollHeight, behavior: 'smooth' });
            });
        },

        jumpToTop() {
            const total = this.selectedSession?.steps?.length || 0;
            if (total > 0) this.focusedStepIdx = 0;
            const el = document.getElementById('stage-scroll');
            if (el) el.scrollTo({ top: 0, behavior: 'smooth' });
        },

        moveStepFocus(delta) {
            const total = this.selectedSession?.steps?.length || 0;
            if (total === 0 || this.viewMode !== 'timeline') return;
            let next = this.focusedStepIdx;
            if (next < 0) {
                next = delta > 0 ? 0 : total - 1;
            } else {
                next = Math.max(0, Math.min(total - 1, next + delta));
            }
            if (next >= this.visibleSteps) {
                this.visibleSteps = Math.min(total, next + 10);
            }
            this.focusedStepIdx = next;
            this.$nextTick(() => {
                const el = document.querySelector(`.step-block[data-step-idx="${next}"]`);
                if (el) el.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
            });
        },

        switchSession(delta) {
            const list = this.filteredSessions();
            if (list.length === 0) return;
            const cur = list.findIndex(s => s.id === this.activeSessionId);
            const next = cur < 0
                ? (delta > 0 ? 0 : list.length - 1)
                : Math.max(0, Math.min(list.length - 1, cur + delta));
            if (list[next] && list[next].id !== this.activeSessionId) {
                this.selectSession(list[next].id);
                this.$nextTick(() => {
                    const activeEl = document.querySelector('.session-item.active');
                    if (activeEl) activeEl.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
                });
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
                if (window.innerWidth <= 900 && this.activeSessionId) {
                    this.clearSelection();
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

            if (e.key === '/') {
                e.preventDefault();
                const input = document.getElementById('sessions-search');
                if (input) {
                    input.focus();
                    input.select();
                }
                return;
            }

            if (e.key === 'j') {
                e.preventDefault();
                this.moveStepFocus(1);
            } else if (e.key === 'k') {
                e.preventDefault();
                this.moveStepFocus(-1);
            } else if (e.key === 'J') {
                e.preventDefault();
                this.switchSession(1);
            } else if (e.key === 'K') {
                e.preventDefault();
                this.switchSession(-1);
            } else if (e.key === 'o') {
                const steps = this.selectedSession?.steps || [];
                if (this.viewMode === 'timeline' && this.focusedStepIdx >= 0 && steps[this.focusedStepIdx]) {
                    e.preventDefault();
                    this.toggleStep(steps[this.focusedStepIdx].request_id);
                }
            } else if (e.key === 'c') {
                if (this.selectedSession && this.viewMode === 'timeline') {
                    e.preventDefault();
                    this.toggleAllSteps();
                }
            } else if (e.key === 'G') {
                if (this.selectedSession && this.viewMode === 'timeline') {
                    e.preventDefault();
                    this.jumpToLatest();
                }
            } else if (e.key === 'g') {
                const now = Date.now();
                if (now - this._lastGTime < 450) {
                    this._lastGTime = 0;
                    if (this.selectedSession && this.viewMode === 'timeline') {
                        e.preventDefault();
                        this.jumpToTop();
                    }
                } else {
                    this._lastGTime = now;
                }
            }
        },

        async selectSession(id, pushState = true) {
            if (!id) return;
            this.activeSessionId = id;
            this.selectedSession = null;
            this.detailLoading = true;
            this.viewMode = 'timeline';
            this.visibleSteps = 30;
            this.collapsedSteps = {};
            this.focusedStepIdx = -1;

            if (pushState) {
                const target = this.getPermalink(id);
                if (window.location.pathname !== target) {
                    window.history.pushState({ sessionId: id }, '', target);
                }
            }

            try {
                const data = await fetchJSON(`/__report/session-detail?id=${encodeURIComponent(id)}`);
                if (Array.isArray(data.steps)) {
                    data.steps.forEach(s => Object.freeze(s));
                    Object.freeze(data.steps);
                }
                if (this.activeSessionId === id) {
                    this.selectedSession = data;
                    requestAnimationFrame(() => {
                        const scroller = document.getElementById('stage-scroll');
                        if (scroller) scroller.scrollTop = 0;
                    });
                }
            } catch (err) {
                if (this.activeSessionId === id) {
                    this.error = 'Failed to load session detail: ' + err.message;
                    this.selectedSession = null;
                }
            } finally {
                if (this.activeSessionId === id) {
                    this.detailLoading = false;
                }
            }
        },

        clearSelection() {
            this.activeSessionId = '';
            this.selectedSession = null;
            this.detailLoading = false;
            this.collapsedSteps = {};
            this.focusedStepIdx = -1;
            if (window.location.pathname !== '/sessions') {
                window.history.pushState({}, '', '/sessions');
            }
        },

        async deleteSession() {
            const s = this.selectedSession;
            if (!s) return;
            if (!confirm('Delete this session and all of its request logs? This cannot be undone.')) return;
            try {
                const res = await fetch('/__report/session-detail?id=' + encodeURIComponent(s.id), { method: 'DELETE' });
                if (!res.ok) throw new Error('HTTP ' + res.status);
                this.sessions = this.sessions.filter(x => x.id !== s.id);
                this.clearSelection();
            } catch (err) {
                this.error = 'Failed to delete session: ' + err.message;
            }
        },

        copyText(text, target) {
            const markCopied = () => {
                this.copiedTarget = target;
                setTimeout(() => { if (this.copiedTarget === target) this.copiedTarget = ''; }, 1800);
            };
            copyToClipboard(text).then(markCopied).catch(() => { this.error = 'Clipboard copy failed'; });
        },

        rawSessionJSON() {
            if (!this.selectedSession) return '';
            const key = this.selectedSession.id;
            if (key === this._rawCacheKey) return this._rawCacheVal;
            this._rawCacheKey = key;
            this._rawCacheVal = JSON.stringify(this.selectedSession, null, 2);
            return this._rawCacheVal;
        },

        copyPermalink() {
            if (!this.selectedSession) return;
            const url = window.location.origin + this.getPermalink(this.selectedSession.id);
            this.copyText(url, 'link');
        },

        buildMarkdown() {
            const s = this.selectedSession;
            if (!s) return '';
            const lines = [];
            lines.push(`# ${s.title || s.id}`);
            lines.push('');
            lines.push(`- **Session ID**: \`${s.id}\``);
            lines.push(`- **Time**: ${formatDate(s.started_at)} to ${formatDate(s.last_active_at)}`);
            lines.push(`- **Turns**: ${s.turns} | **Tool Calls**: ${s.tool_calls} | **Compacted**: ${s.compacted_count}`);
            lines.push(`- **Models**: ${(s.models || []).join(', ') || '-'} | **Providers**: ${(s.providers || []).join(', ') || '-'}`);
            lines.push(`- **Tokens**: ${formatNumber(s.total_tokens)} (prompt: ${formatNumber(s.prompt_tokens)}, completion: ${formatNumber(s.completion_tokens)}, cached: ${formatNumber(s.cached_tokens)})`);
            lines.push(`- **Total Duration**: ${formatDuration(s.total_duration_ms)}`);
            lines.push('');

            if (s.system_prompt) {
                lines.push('<details>');
                lines.push(`<summary>System Prompt (${s.system_prompt.length} chars)</summary>`);
                lines.push('');
                lines.push('```text');
                lines.push(s.system_prompt);
                lines.push('```');
                lines.push('</details>');
                lines.push('');
            }

            for (const step of (s.steps || [])) {
                if (step.compacted) {
                    lines.push('---');
                    lines.push('> **Context compacted, session continued**');
                    lines.push('---');
                    lines.push('');
                }

                lines.push(`## Step ${step.index} (${formatDate(step.created_at)} · ${step.model || '-'} · ${formatDuration(step.duration_ms)} · ${formatNumber(step.total_tokens)} tok)`);
                lines.push('');

                for (const msg of (step.new_messages || [])) {
                    const roleName = this.roleLabel(msg.role);
                    if (msg.role === 'tool') {
                        const summary = `Tool output${msg.tool_name ? ' (' + msg.tool_name + ')' : ''}${msg.tool_call_id ? ' [' + msg.tool_call_id + ']' : ''} (${(msg.content || '').length} chars)`;
                        lines.push('<details>');
                        lines.push(`<summary>${summary}</summary>`);
                        lines.push('');
                        lines.push('```text');
                        lines.push(msg.content || '');
                        lines.push('```');
                        lines.push('</details>');
                        lines.push('');
                    } else {
                        lines.push(`### ${roleName}`);
                        lines.push('');
                        if (msg.content) {
                            lines.push(msg.content);
                            lines.push('');
                        }
                    }
                }

                if (step.error_message) {
                    lines.push(`> **Error (${step.status_code})**: ${step.error_message}`);
                    lines.push('');
                }

                const resp = step.response_message;
                if (resp) {
                    lines.push('### Assistant');
                    lines.push('');
                    if (resp.reasoning) {
                        lines.push('<details>');
                        lines.push(`<summary>Reasoning (${resp.reasoning.length} chars)</summary>`);
                        lines.push('');
                        lines.push(resp.reasoning);
                        lines.push('</details>');
                        lines.push('');
                    }
                    if (resp.content) {
                        lines.push(resp.content);
                        lines.push('');
                    }
                    for (const tc of (resp.tool_calls || [])) {
                        lines.push('<details>');
                        lines.push(`<summary>Tool call: <code>${tc.name || 'tool'}</code></summary>`);
                        lines.push('');
                        lines.push('```json');
                        lines.push(formatJSONPretty(tc.arguments));
                        lines.push('```');
                        lines.push('</details>');
                        lines.push('');
                    }
                }
            }

            return lines.join('\n');
        },

        copyMarkdown() {
            const md = this.buildMarkdown();
            if (!md) return;
            this.copyText(md, 'md');
        },

        exportMarkdown() {
            const md = this.buildMarkdown();
            if (!md || !this.selectedSession) return;
            downloadFile(`${this.selectedSession.id}.md`, md, 'text/markdown;charset=utf-8');
        },

        exportJSON() {
            if (!this.selectedSession) return;
            downloadFile(`${this.selectedSession.id}.json`, JSON.stringify(this.selectedSession, null, 2), 'application/json;charset=utf-8');
        },

        roleLabel(role) {
            const map = { user: 'User', assistant: 'Assistant', tool: 'Tool', system: 'System' };
            return map[role] || (role ? role.charAt(0).toUpperCase() + role.slice(1) : 'User');
        },

        stepSenderRole(step) {
            const msgs = step?.new_messages || [];
            if (msgs.some(m => m.role === 'user')) return 'user';
            if (msgs.some(m => m.role === 'tool')) return 'tool';
            if (msgs.length > 0 && msgs[0].role) return msgs[0].role;
            if (step?.response_message) return 'assistant';
            return '';
        },

        stepSenderLabel(step) {
            const role = this.stepSenderRole(step);
            return role ? this.roleLabel(role) : '';
        },

        formatStatus(code) {
            return code === 499 ? '499 Canceled' : `HTTP ${code || '-'}`;
        },

        formatCompactTokens(n) {
            n = n || 0;
            if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M tok`;
            if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k tok`;
            return `${n} tok`;
        }
    };
}

// Register the component before Alpine auto-starts (this module loads first).
document.addEventListener('alpine:init', () => {
    window.Alpine.data('sessionsWorkspace', sessionsWorkspace);
});
