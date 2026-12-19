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
        cacheSavingsChart: null,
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
            this.renderCacheSavingsChart();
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
        renderCacheSavingsChart() {
            const canvas = document.getElementById('cacheSavingsChart');
            if (!canvas) return;
            const ctx = canvas.getContext('2d');
            if (this.cacheSavingsChart) this.cacheSavingsChart.destroy();

            const { isDark, textColor, gridColor } = chartTheme();
            const savedBg = isDark ? 'rgba(52, 211, 153, 0.55)' : 'rgba(5, 150, 105, 0.72)';
            const hitsLine = isDark ? 'rgba(96, 165, 250, 0.95)' : 'rgba(29, 78, 216, 0.95)';

            this.cacheSavingsChart = new Chart(ctx, {
                data: {
                    labels: this.daily.map(d => d.date),
                    datasets: [{
                        type: 'bar',
                        label: 'Tokens saved',
                        data: this.daily.map(d => d.saved_tokens || 0),
                        backgroundColor: savedBg,
                        borderRadius: 3,
                        yAxisID: 'y'
                    }, {
                        type: 'line',
                        label: 'Cache hits',
                        data: this.daily.map(d => d.cache_hits || 0),
                        borderColor: hitsLine,
                        backgroundColor: hitsLine,
                        tension: 0.3,
                        pointRadius: 2,
                        yAxisID: 'y1'
                    }]
                },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    interaction: { mode: 'index', intersect: false },
                    scales: {
                        x: { grid: { display: false }, ticks: { color: textColor } },
                        y: { beginAtZero: true, position: 'left', grid: { color: gridColor }, ticks: { color: textColor }, title: { display: true, text: 'Tokens saved', color: textColor } },
                        y1: { beginAtZero: true, position: 'right', grid: { drawOnChartArea: false }, ticks: { color: textColor, precision: 0 }, title: { display: true, text: 'Cache hits', color: textColor } }
                    },
                    plugins: {
                        legend: { position: 'bottom', labels: { color: textColor, boxWidth: 10, padding: 14 } }
                    }
                }
            });
        }
    };
}

// Register the component before Alpine auto-starts (this module loads first).
document.addEventListener('alpine:init', () => {
    window.Alpine.data('overviewPage', overviewPage);
});
