/* menshen dashboard: Overview page (Alpine component). */
function chartTheme() {
    const isDark = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
    return {
        isDark,
        textColor: isDark ? '#9ca3af' : '#6b7280',
        gridColor: isDark ? 'rgba(255, 255, 255, 0.06)' : 'rgba(17, 24, 39, 0.06)'
    };
}

function overviewPage() {
    return {
        days: 14,
        summary: {},
        models: [],
        providers: [],
        daily: [],
        loading: false,
        error: '',
        requestsChart: null,
        usageChart: null,
        init() {
            const urlParams = new URLSearchParams(window.location.search);
            if (urlParams.has('days')) {
                const d = parseInt(urlParams.get('days'), 10);
                if ([7, 14, 30, 90].includes(d)) this.days = d;
            }
            if (window.matchMedia) {
                window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
                    this.renderCharts();
                });
            }
            this.refreshData();
            setInterval(() => {
                if (!document.hidden) this.refreshData();
            }, 30000);
        },
        changeDays() {
            const url = new URL(window.location);
            url.searchParams.set('days', this.days);
            history.replaceState(null, '', url);
            this.refreshData();
        },
        async refreshData() {
            this.loading = true;
            const params = '?days=' + this.days;
            try {
                const [summary, models, providers, daily] = await Promise.all([
                    fetchJSON('/__report/summary' + params),
                    fetchJSON('/__report/models' + params),
                    fetchJSON('/__report/providers' + params),
                    fetchJSON('/__report/daily' + params)
                ]);
                this.summary = summary || {};
                this.models = models || [];
                this.providers = providers || [];
                this.daily = daily || [];
                this.error = '';
                this.renderCharts();
            } catch (err) {
                this.error = 'Failed to load usage data: ' + err.message;
            } finally {
                this.loading = false;
            }
        },
        renderCharts() {
            if (!this.daily || this.daily.length === 0) return;
            this.renderRequestsChart();
            this.renderTokensChart();
        },
        renderRequestsChart() {
            const canvas = document.getElementById('requestsChart');
            if (!canvas) return;
            const ctx = canvas.getContext('2d');
            if (this.requestsChart) this.requestsChart.destroy();

            const { isDark, textColor, gridColor } = chartTheme();
            const directBg = isDark ? 'rgba(59, 130, 246, 0.55)' : 'rgba(29, 78, 216, 0.72)';
            const cacheBg = isDark ? 'rgba(52, 211, 153, 0.55)' : 'rgba(5, 150, 105, 0.72)';

            this.requestsChart = new Chart(ctx, {
                type: 'bar',
                data: {
                    labels: this.daily.map(d => d.date),
                    datasets: [{
                        label: 'Direct requests',
                        data: this.daily.map(d => Math.max(0, d.request_count - (d.cache_hits || 0))),
                        backgroundColor: directBg,
                        borderRadius: 3
                    }, {
                        label: 'Cache hits',
                        data: this.daily.map(d => d.cache_hits || 0),
                        backgroundColor: cacheBg,
                        borderRadius: 3
                    }]
                },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    interaction: { mode: 'index', intersect: false },
                    scales: {
                        x: { stacked: true, grid: { display: false }, ticks: { color: textColor } },
                        y: { stacked: true, beginAtZero: true, grid: { color: gridColor }, ticks: { color: textColor, precision: 0 } }
                    },
                    plugins: {
                        legend: { position: 'bottom', labels: { color: textColor, boxWidth: 10, padding: 14 } }
                    }
                }
            });
        },
        renderTokensChart() {
            const canvas = document.getElementById('usageChart');
            if (!canvas) return;
            const ctx = canvas.getContext('2d');
            if (this.usageChart) this.usageChart.destroy();

            const { isDark, textColor, gridColor } = chartTheme();
            const promptFreshBg = isDark ? 'rgba(139, 92, 246, 0.55)' : 'rgba(109, 40, 217, 0.68)';
            const promptCachedBg = isDark ? 'rgba(251, 191, 36, 0.55)' : 'rgba(217, 119, 6, 0.68)';
            const compBg = isDark ? 'rgba(52, 211, 153, 0.55)' : 'rgba(5, 150, 105, 0.72)';

            this.usageChart = new Chart(ctx, {
                type: 'bar',
                data: {
                    labels: this.daily.map(d => d.date),
                    datasets: [{
                        label: 'Prompt (fresh)',
                        data: this.daily.map(d => Math.max(0, d.prompt_tokens - (d.cached_tokens || 0))),
                        backgroundColor: promptFreshBg,
                        borderRadius: 3
                    }, {
                        label: 'Prompt (cached)',
                        data: this.daily.map(d => d.cached_tokens || 0),
                        backgroundColor: promptCachedBg,
                        borderRadius: 3
                    }, {
                        label: 'Completion tokens',
                        data: this.daily.map(d => d.completion_tokens),
                        backgroundColor: compBg,
                        borderRadius: 3
                    }]
                },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    interaction: { mode: 'index', intersect: false },
                    scales: {
                        x: { stacked: true, grid: { display: false }, ticks: { color: textColor } },
                        y: { stacked: true, beginAtZero: true, grid: { color: gridColor }, ticks: { color: textColor } }
                    },
                    plugins: {
                        legend: { position: 'bottom', labels: { color: textColor, boxWidth: 10, padding: 14 } }
                    }
                }
            });
        },
        hitRate() {
            if (!this.summary.total_requests) return '0%';
            return ((this.summary.cache_hits / this.summary.total_requests) * 100).toFixed(1) + '%';
        },
        errorRateLabel(row) {
            if (!row.request_count) return '0%';
            const errs = row.error_count || 0;
            if (errs === 0) return '0%';
            return ((errs / row.request_count) * 100).toFixed(1) + '%';
        },
        errorTitle(row) {
            const errs = row.error_count || 0;
            if (errs === 0) return 'No errors';
            const parts = [`${errs} error(s)`];
            if (row.status_429_count) parts.push(`429: ${row.status_429_count}`);
            if (row.status_499_count) parts.push(`499: ${row.status_499_count}`);
            return parts.join(' · ');
        },
        latencyLabel(row) {
            if (!row.p50_duration_ms && !row.p95_duration_ms) return '-';
            return `${formatDuration(row.p50_duration_ms)} / ${formatDuration(row.p95_duration_ms)}`;
        },
        latencyTitle(row) {
            if (!row.avg_duration_ms && !row.p50_duration_ms && !row.p95_duration_ms) return 'Direct upstream latency';
            return `avg ${formatDuration(row.avg_duration_ms)} · p50 ${formatDuration(row.p50_duration_ms)} · p95 ${formatDuration(row.p95_duration_ms)} (non-cache)`;
        }
    };
}

// Register the component before Alpine auto-starts (this module loads first).
document.addEventListener('alpine:init', () => {
    window.Alpine.data('overviewPage', overviewPage);
});
