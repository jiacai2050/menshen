/* menshen dashboard: Route Tester page (Alpine component). */
function routeTesterPage() {
    return {
        model: '',
        path: '/chat/completions',
        providers: [],
        routes: [],
        result: null,
        error: '',

        async init() {
            try {
                const cfg = await fetchJSON('/__report/config');
                this.providers = cfg.providers || [];
                this.routes = cfg.model_routes || [];
            } catch (err) {
                this.error = 'Failed to load configuration: ' + err.message;
            }
        },

        async runTest() {
            const params = new URLSearchParams({
                model: this.model.trim(),
                path: this.path,
            });
            try {
                this.result = await fetchJSON('/__report/route-test?' + params.toString());
                this.error = '';
            } catch (err) {
                this.result = null;
                this.error = 'Route test failed: ' + err.message;
            }
        },

        tryPattern(pattern) {
            this.model = this.sampleModelForPattern(pattern);
            this.runTest();
        },

        sampleModelForPattern(pattern) {
            if (pattern === '*') return 'gpt-4o';
            if (!pattern.includes('*')) return pattern;
            return pattern.replace(/\*/g, 'demo');
        },

        sortedCaptures() {
            if (!this.result || !this.result.captures) return [];
            return Object.entries(this.result.captures).sort((a, b) => {
                return Number(a[0].slice(1)) - Number(b[0].slice(1));
            });
        },

        failoverLabel() {
            if (!this.result) return '';
            if (this.result.failover_enabled) return 'Enabled';
            return 'Single target';
        },

        roleBadgeClass(role) {
            if (role === 'primary') return 'status-ok';
            if (role === 'standby') return 'status-cancel';
            return 'status-err';
        },

        roleLabel(t) {
            if (t.role === 'primary') {
                const pct = Math.round(t.primary_chance * 10) / 10;
                return 'Primary · ' + pct + '%';
            }
            if (t.role === 'standby') return 'Standby';
            return 'Skipped';
        },

        targetNote(t) {
            if (t.role === 'skipped') return t.skip_reason || 'Skipped';
            if (t.role === 'standby') return 'Cold standby; only used if all primary targets fail';
            return 'Selected by weight; remaining eligible targets act as failover backups';
        }
    };
}

// Register the component before Alpine auto-starts (this module loads first).
document.addEventListener('alpine:init', () => {
    window.Alpine.data('routeTesterPage', routeTesterPage);
});
