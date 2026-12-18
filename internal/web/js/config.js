/* menshen dashboard: Config page (Alpine component). */
function configPage() {
    return {
        loading: true,
        error: '',
        cfg: null,
        copied: false,

        async init() {
            try {
                this.cfg = await fetchJSON('/__report/config');
            } catch (err) {
                this.error = 'Failed to load configuration: ' + err.message;
            } finally {
                this.loading = false;
            }
        },

        async copyTOML() {
            if (!this.cfg || !this.cfg.toml) return;
            try {
                await copyToClipboard(this.cfg.toml);
                this.copied = true;
                setTimeout(() => { this.copied = false; }, 1600);
            } catch (_) {
                this.error = 'Clipboard copy failed';
            }
        }
    };
}

// Register the component before Alpine auto-starts (this module loads first).
document.addEventListener('alpine:init', () => {
    window.Alpine.data('configPage', configPage);
});
