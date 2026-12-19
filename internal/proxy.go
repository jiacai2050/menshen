package menshen

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiacai2050/menshen/internal/web"
)

const (
	authHeaderName          = "Authorization"
	reportModelsPath        = "/__report/models"
	reportProvidersPath     = "/__report/providers"
	reportSummaryPath       = "/__report/summary"
	reportDailyPath         = "/__report/daily"
	reportLogsPath          = "/__report/logs"
	reportLogDetailPath     = "/__report/log"
	reportSessionsPath      = "/__report/sessions"
	reportSessionDetailPath = "/__report/session-detail"
	reportConfigPath        = "/__report/config"
	reportRouteTestPath     = "/__report/route-test"
)

const statusClientClosedRequest = 499

var streamBufferPool = sync.Pool{
	New: func() any {
		buffer := make([]byte, 16*1024)
		return &buffer
	},
}

type Gateway struct {
	cfg     Config
	router  *modelRouter
	storage *Storage
	clients map[string]*http.Client // keyed by provider name (sharing transports per proxy URL)
	bases   map[string]*url.URL     // keyed by provider base URL, parsed once at startup
	version string
}

func (g *Gateway) SetVersion(version string) {
	if v := strings.TrimSpace(version); v != "" {
		g.version = v
	}
}

func NewGateway(cfg Config, storage *Storage) (*Gateway, error) {
	providers := make(map[string]ProviderConfig, len(cfg.Providers))
	for name, p := range cfg.Providers {
		if p.Name == "" {
			p.Name = name
		}
		if p.Timeout != nil && *p.Timeout < 0 {
			return nil, fmt.Errorf("config.providers.%s.timeout must not be negative", p.Name)
		}
		providers[name] = p
	}
	cfg.Providers = providers

	normalizedRoutes, router, err := compileModelRouter(cfg.Providers, cfg.ModelRoutes)
	if err != nil {
		return nil, err
	}
	cfg.ModelRoutes = normalizedRoutes

	transports := make(map[string]*http.Transport)
	clients := make(map[string]*http.Client, len(cfg.Providers))
	bases := make(map[string]*url.URL, len(cfg.Providers))
	for _, p := range cfg.Providers {
		if _, exists := bases[p.BaseURL]; !exists {
			base, err := url.Parse(p.BaseURL)
			if err != nil {
				return nil, fmt.Errorf("parse provider base URL %q: %w", p.BaseURL, err)
			}
			bases[p.BaseURL] = base
		}
		transport, exists := transports[p.Proxy]
		if !exists {
			transport, err = buildTransport(p.Proxy, defaultMaxIdleConnsPerHost)
			if err != nil {
				return nil, fmt.Errorf("build transport for proxy %q: %w", p.Proxy, err)
			}
			transports[p.Proxy] = transport
		}
		clients[p.Name] = &http.Client{
			Transport: transport,
			Timeout:   p.EffectiveTimeout(),
		}
	}

	service := &Gateway{
		cfg:     cfg,
		router:  router,
		storage: storage,
		clients: clients,
		bases:   bases,
	}

	return service, nil
}

func buildTransport(proxyURL string, maxIdleConnsPerHost int) (*http.Transport, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = maxIdleConnsPerHost
	if proxyURL != "" {
		parsed, err := url.Parse(proxyURL)
		if err != nil {
			return nil, fmt.Errorf("parse proxy URL %q: %w", proxyURL, err)
		}
		t.Proxy = http.ProxyURL(parsed)
	}
	return t, nil
}

func (g *Gateway) clientForProvider(provider ProviderConfig) *http.Client {
	return g.clients[provider.Name]
}

// shouldFailover returns true if the upstream response indicates we should
// try the next provider: network errors, HTTP 5xx, or select 4xx codes
// where a different provider may succeed.
func shouldFailover(resp *http.Response, err error) bool {
	if err != nil {
		return true
	}
	if resp == nil {
		return false
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, // 401
		http.StatusForbidden,             // 403
		http.StatusNotFound,              // 404
		http.StatusRequestTimeout,        // 408
		http.StatusGone,                  // 410
		http.StatusRequestEntityTooLarge, // 413
		http.StatusUnprocessableEntity,   // 422
		http.StatusTooManyRequests:       // 429
		return true
	default:
		return resp.StatusCode >= 500
	}
}

func (g *Gateway) ServeWebHTTP(w http.ResponseWriter, r *http.Request) {
	if g.cfg.Auth.Enable {
		user, pass, ok := r.BasicAuth()
		if !ok || user != g.cfg.Auth.User || pass != g.cfg.Auth.Password {
			w.Header().Set("WWW-Authenticate", `Basic realm="menshen"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
	}

	if r.Method == http.MethodGet {
		if r.URL.Path == "/" || r.URL.Path == "/overview" {
			g.handleOverview(w)
			return
		}
		if r.URL.Path == "/logs" || strings.HasPrefix(r.URL.Path, "/logs/") {
			g.handleLogsPage(w)
			return
		}
		if r.URL.Path == "/sessions" || strings.HasPrefix(r.URL.Path, "/sessions/") {
			g.handleSessionsPage(w)
			return
		}
		if r.URL.Path == "/config" || strings.HasPrefix(r.URL.Path, "/config/") {
			g.handleConfigPage(w)
			return
		}
		if r.URL.Path == "/routes" || strings.HasPrefix(r.URL.Path, "/routes/") {
			g.handleRouteTesterPage(w)
			return
		}
	}

	if strings.HasPrefix(r.URL.Path, "/libs/") || strings.HasPrefix(r.URL.Path, "/js/") || strings.HasPrefix(r.URL.Path, "/css/") {
		g.handleAssets(w, r)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/__report/") {
		switch r.URL.Path {
		case reportModelsPath:
			g.handleModelReport(w, r)
			return
		case reportProvidersPath:
			g.handleProviderReport(w, r)
			return
		case reportSummaryPath:
			g.handleSummaryReport(w, r)
			return
		case reportDailyPath:
			g.handleDailyReport(w, r)
			return
		case reportLogsPath:
			g.handleLogsReport(w, r)
			return
		case reportLogDetailPath:
			if r.Method == http.MethodDelete {
				g.handleLogDeleteReport(w, r)
				return
			}
			g.handleLogDetailReport(w, r)
			return
		case reportSessionsPath:
			g.handleSessionsReport(w, r)
			return
		case reportSessionDetailPath:
			if r.Method == http.MethodDelete {
				g.handleSessionDeleteReport(w, r)
				return
			}
			g.handleSessionDetailReport(w, r)
			return
		case reportConfigPath:
			g.handleConfigReport(w, r)
			return
		case reportRouteTestPath:
			g.handleRouteTestReport(w, r)
			return
		}
	}

	http.NotFound(w, r)
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.ServeAPIHTTP(w, r)
}

func (g *Gateway) ServeAPIHTTP(w http.ResponseWriter, r *http.Request) {
	if g.cfg.Auth.Enable {
		authHeader := r.Header.Get(authHeaderName)
		apiKeyHeader := r.Header.Get("x-api-key")
		expected := "Bearer " + g.cfg.Auth.Token
		if authHeader != expected && apiKeyHeader != g.cfg.Auth.Token {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
	}

	if r.URL.Path == agyIngestPath {
		g.handleAgyIngest(w, r)
		return
	}

	proto := findProtocol(r.URL.Path)
	if proto == nil {
		if routedProto := findModelRoutedProtocol(r.URL.Path); routedProto != nil {
			g.proxyModelRouted(w, r, routedProto)
			return
		}
		capName, ok := findPassthroughCapability(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		provider, ok := g.router.pickPassthroughProvider(capName)
		if !ok {
			http.Error(w, fmt.Sprintf("no provider configured with capability %q", capName), http.StatusServiceUnavailable)
			return
		}
		g.proxyPassthrough(w, r, provider)
		return
	}

	startedAt := time.Now()

	requestBody, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}

	fields, fieldsOK := decodeJSONObject(requestBody)
	var requestedModel string
	if fieldsOK {
		requestedModel, _ = fields.values["model"].(string)
	}

	candidates, status, err := g.router.resolveCandidates(proto.Name(), requestedModel)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	provider := candidates[0].provider

	meta, err := prepareProtocolBody(proto, r.URL.Path, requestBody, fields, fieldsOK, candidates[0].modelOverride, g.cfg.Cache.Enable)
	if err != nil {
		logError("failed to analyze request: %v", err)
		// Fallback to original body and default meta
		meta = RequestMeta{
			EffectiveBody: requestBody,
		}
	}

	requestLog := RequestLog{
		ID:          newRequestID(),
		CreatedAt:   startedAt,
		Path:        r.URL.Path,
		Model:       meta.EffectiveModel,
		Provider:    provider.Name,
		CacheKey:    meta.CacheKey,
		RequestBody: meta.EffectiveBody,
	}

	if canUseCache(r, meta, g.cfg.Cache) {
		cached, err := g.storage.FindCachedResponse(meta.CacheKey, g.cfg.Cache.MaxAge.Seconds())
		if err != nil {
			logError("cache lookup failed: %v", err)
		}
		if cached != nil {
			g.serveCachedResponse(w, r, startedAt, requestLog, cached, meta.Stream)
			return
		}
	}

	if meta.Stream {
		g.proxyStream(w, r, requestBody, fields, fieldsOK, meta, &requestLog, candidates, proto)
		return
	}

	// Non-stream: try primary target, failover to remaining targets on failure
	resp, meta, err := g.forwardWithFailover(r, requestBody, fields, fieldsOK, &requestLog, candidates, meta, proto, g.cfg.Cache.Enable)
	if resp == nil {
		g.respondBadGateway(w, r, requestLog, err)
		return
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		elapsed := time.Since(startedAt)
		cause := "read upstream response: " + failureCause(err)
		logError("[%s] [%s] [%d] %s %s (%.3fs): %s", requestLog.ID, requestLog.Provider, http.StatusBadGateway, r.Method, r.URL.String(), elapsed.Seconds(), cause)
		requestLog.CacheKey = ""
		g.saveExchange(requestLog, ResponseLog{
			RequestID:    requestLog.ID,
			StatusCode:   http.StatusBadGateway,
			ResponseBody: errorBody(cause),
			DurationMS:   elapsed.Milliseconds(),
		}, nil)
		http.Error(w, "failed to read upstream response", http.StatusBadGateway)
		return
	}

	if g.cfg.Verbose && len(responseBody) > 0 {
		logDebug("[%s] [%s] Response Body: %s", requestLog.ID, requestLog.Provider, responseBody)
	}

	usage, err := proto.ExtractUsage(requestLog.ID, responseBody)
	if err != nil {
		logError("[%s] [%s] usage extraction failed: %v", requestLog.ID, requestLog.Provider, err)
	}

	canCache := canStoreCachedResponse(r, meta, resp.StatusCode, responseBody, true, g.cfg.Cache)
	if !canCache {
		requestLog.CacheKey = ""
	}

	elapsed := time.Since(startedAt)
	responseLog := ResponseLog{
		RequestID:    requestLog.ID,
		StatusCode:   resp.StatusCode,
		ResponseBody: responseBody,
		DurationMS:   elapsed.Milliseconds(),
	}
	g.saveExchange(requestLog, responseLog, usage)

	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if _, err := w.Write(responseBody); err != nil {
		logError("[%s] [%s] write response failed: %v", requestLog.ID, requestLog.Provider, err)
	}

	logInfo("[%s] [%s] [%d] %s %s (%.3fs)", requestLog.ID, requestLog.Provider, resp.StatusCode, r.Method, r.URL.String(), elapsed.Seconds())
}

func (g *Gateway) proxyStream(w http.ResponseWriter, r *http.Request, requestBody []byte, fields requestFields, fieldsOK bool, meta RequestMeta, requestLog *RequestLog, candidates []routeCandidate, proto Protocol) {
	resp, meta, err := g.forwardWithFailover(r, requestBody, fields, fieldsOK, requestLog, candidates, meta, proto, g.cfg.Cache.Enable)
	if resp == nil {
		g.respondBadGateway(w, r, *requestLog, err)
		return
	}
	defer resp.Body.Close()

	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)
	auditor := proto.NewStreamAuditor(requestLog.ID)
	var captured bytes.Buffer
	bufferPtr := streamBufferPool.Get().(*[]byte)
	buffer := *bufferPtr
	defer streamBufferPool.Put(bufferPtr)

	var readFailed, writeFailed, clientCanceled bool
	for {
		n, readErr := resp.Body.Read(buffer)
		if n > 0 {
			chunk := buffer[:n]
			if _, err := w.Write(chunk); err != nil {
				if errors.Is(r.Context().Err(), context.Canceled) {
					// A complete stream the client closed after receiving is not a
					// cancellation worth logging; only a truncated stream is.
					if !auditor.IsComplete() {
						logInfo("[%s] [%s] client canceled stream during write", requestLog.ID, requestLog.Provider)
					}
					clientCanceled = true
				} else {
					logError("[%s] [%s] stream response write failed: %v", requestLog.ID, requestLog.Provider, err)
					writeFailed = true
				}
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
			if err := auditor.Write(chunk); err != nil {
				logError("[%s] [%s] stream usage extraction failed: %v", requestLog.ID, requestLog.Provider, err)
				// Do not break, keep proxying the stream
			}
			_, _ = captured.Write(chunk)
		}

		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if errors.Is(readErr, context.Canceled) || errors.Is(r.Context().Err(), context.Canceled) {
				if !auditor.IsComplete() {
					logInfo("[%s] [%s] client canceled stream: %v", requestLog.ID, requestLog.Provider, readErr)
				}
				clientCanceled = true
			} else {
				logError("[%s] [%s] stream response copy failed: %v", requestLog.ID, requestLog.Provider, readErr)
				readFailed = true
			}
			break
		}
	}

	elapsed := time.Since(requestLog.CreatedAt)
	capturedBytes := captured.Bytes()

	if len(capturedBytes) > 0 && g.cfg.Verbose {
		logDebug("[%s] [%s] Stream Response Body: %s", requestLog.ID, requestLog.Provider, capturedBytes)
	}

	statusCode := resp.StatusCode
	// A client that hangs up after the full stream arrived (e.g. an agent that
	// aborts the connection once it has the tool call) still got a complete
	// response; only a genuinely truncated stream counts as client-canceled.
	if clientCanceled && !auditor.IsComplete() {
		statusCode = statusClientClosedRequest
	} else if readFailed || writeFailed {
		statusCode = http.StatusBadGateway
	}

	canCache := canStoreCachedResponse(r, meta, statusCode, capturedBytes, auditor.IsComplete(), g.cfg.Cache)
	if !canCache {
		requestLog.CacheKey = ""
	}

	responseLog := ResponseLog{
		RequestID:    requestLog.ID,
		StatusCode:   statusCode,
		ResponseBody: capturedBytes,
		DurationMS:   elapsed.Milliseconds(),
	}
	g.saveExchange(*requestLog, responseLog, auditor.Usage())

	logInfo("[%s] [%s] [%d] %s %s (%.3fs)", requestLog.ID, requestLog.Provider, statusCode, r.Method, r.URL.String(), elapsed.Seconds())
}

func (g *Gateway) serveCachedResponse(w http.ResponseWriter, r *http.Request, startedAt time.Time, requestLog RequestLog, cached *CachedResponse, isStream bool) {
	duration := time.Since(startedAt)

	responseLog := ResponseLog{
		RequestID:         requestLog.ID,
		StatusCode:        cached.StatusCode,
		ResponseBody:      cached.ResponseBody,
		DurationMS:        duration.Milliseconds(),
		FromCache:         true,
		CacheHitRequestID: cached.RequestID,
	}
	g.saveExchange(requestLog, responseLog, nil)

	if isStream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}

	w.Header().Set("X-Cache", "HIT")
	w.WriteHeader(cached.StatusCode)

	if _, err := w.Write(cached.ResponseBody); err != nil {
		logError("[%s] [%s] write cached response failed: %v", requestLog.ID, requestLog.Provider, err)
	}

	if isStream {
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}

	if g.cfg.Verbose {
		if len(requestLog.RequestBody) > 0 {
			logDebug("[%s] [%s] Request Body: %s", requestLog.ID, requestLog.Provider, requestLog.RequestBody)
		}
		if len(cached.ResponseBody) > 0 {
			logDebug("[%s] [%s] Cached Response Body: %s", requestLog.ID, requestLog.Provider, cached.ResponseBody)
		}
	}

	logMsg := "cache hit"
	if isStream {
		logMsg = "stream cache hit"
	}
	logInfo("[%s] [%s] [%d] %s %s (%.3fs, %s)", requestLog.ID, requestLog.Provider, cached.StatusCode, r.Method, r.URL.String(), duration.Seconds(), logMsg)
}

func (g *Gateway) handleModelReport(w http.ResponseWriter, r *http.Request) {
	days := g.getDays(r)
	reports, err := g.storage.ModelUsageReports(days)
	if err != nil {
		logError("model report error: %v", err)
		http.Error(w, "failed to query model report", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reports)
}

func (g *Gateway) handleProviderReport(w http.ResponseWriter, r *http.Request) {
	days := g.getDays(r)
	reports, err := g.storage.ProviderUsageReports(days)
	if err != nil {
		logError("provider report error: %v", err)
		http.Error(w, "failed to query provider report", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reports)
}

func (g *Gateway) handleSummaryReport(w http.ResponseWriter, r *http.Request) {
	days := g.getDays(r)
	summary, err := g.storage.UsageSummary(days)
	if err != nil {
		logError("summary report error: %v", err)
		http.Error(w, "failed to query summary report", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(summary)
}

func (g *Gateway) handleDailyReport(w http.ResponseWriter, r *http.Request) {
	days := g.getDays(r)
	daily, err := g.storage.DailyUsage(days)
	if err != nil {
		logError("daily report error: %v", err)
		http.Error(w, "failed to query daily report", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(daily)
}

func (g *Gateway) handleLogsReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	days := g.getDays(r)
	limit := parsePositiveIntQuery(r, "limit", 100, 1000)
	offset := parseNonNegativeIntQuery(r, "offset", 0)
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	status := r.URL.Query().Get("status")
	switch status {
	case "", "all", "2xx", "4xx", "5xx", "499":
	default:
		http.Error(w, "invalid status filter", http.StatusBadRequest)
		return
	}
	if status == "all" {
		status = ""
	}

	page, err := g.storage.RequestLogs(days, limit, offset, query, status)
	if err != nil {
		logError("logs report error: %v", err)
		http.Error(w, "failed to query logs report", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

func (g *Gateway) handleLogDetailReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing request id", http.StatusBadRequest)
		return
	}

	detail, err := g.storage.RequestDetail(id)
	if err != nil {
		logError("log detail error: %v", err)
		http.Error(w, "failed to query log detail", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(detail)
}

func (g *Gateway) handleSessionsReport(w http.ResponseWriter, r *http.Request) {
	days := g.getDays(r)
	minTurns := parsePositiveIntQuery(r, "min_turns", 2, 1000)
	limit := parsePositiveIntQuery(r, "limit", 200, 1000)
	offset := parseNonNegativeIntQuery(r, "offset", 0)
	errorsOnly := r.URL.Query().Get("errors_only") == "true"
	provider := r.URL.Query().Get("provider")

	sessions, err := g.storage.SessionsFiltered(days, minTurns, limit, offset, errorsOnly, provider)
	if err != nil {
		logError("sessions report error: %v", err)
		http.Error(w, "failed to query sessions", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sessions)
}

func (g *Gateway) handleSessionDetailReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing session id", http.StatusBadRequest)
		return
	}

	detail, err := g.storage.SessionDetail(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		logError("session detail error: %v", err)
		http.Error(w, "failed to query session detail", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(detail)
}

func (g *Gateway) handleLogDeleteReport(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing request id", http.StatusBadRequest)
		return
	}
	found, err := g.storage.DeleteRequestLog(id)
	if err != nil {
		logError("log delete error: %v", err)
		http.Error(w, "failed to delete log", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "log not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) handleSessionDeleteReport(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing session id", http.StatusBadRequest)
		return
	}
	found, err := g.storage.DeleteSession(id)
	if err != nil {
		logError("session delete error: %v", err)
		http.Error(w, "failed to delete session", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parsePositiveIntQuery(r *http.Request, key string, def, maxVal int) int {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return def
	}
	return min(v, maxVal)
}

func parseNonNegativeIntQuery(r *http.Request, key string, def int) int {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 0 {
		return def
	}
	return v
}

func (g *Gateway) getDays(r *http.Request) int {
	daysStr := r.URL.Query().Get("days")
	days := 14 // default
	if daysStr != "" {
		if d, err := strconv.Atoi(daysStr); err == nil && d > 0 && d <= 365 {
			days = d
		}
	}
	return days
}

var webNavTemplate = sync.OnceValue(func() string {
	raw, _ := web.Assets.ReadFile("nav.html")
	return string(raw)
})

var webFooterHTML = sync.OnceValue(func() string {
	raw, _ := web.Assets.ReadFile("footer.html")
	return string(raw)
})

// webNav renders the shared top navigation with the active link marked.
func webNav(active string) string {
	nav := webNavTemplate()
	for _, path := range []string{"/", "/sessions", "/logs", "/routes", "/config"} {
		marker := ""
		if path == active {
			marker = " active"
		}
		nav = strings.ReplaceAll(nav, "{{ACTIVE:"+path+"}}", marker)
	}
	return nav
}

func (g *Gateway) serveWebPage(w http.ResponseWriter, filename, label string) {
	content, err := web.Assets.ReadFile(filename)
	if err != nil {
		http.Error(w, label+" not found", http.StatusNotFound)
		return
	}
	version := g.version
	if version == "" {
		version = "dev"
	}
	active := map[string]string{
		"index.html":    "/",
		"logs.html":     "/logs",
		"sessions.html": "/sessions",
		"config.html":   "/config",
		"routes.html":   "/routes",
	}[filename]
	rendered := strings.ReplaceAll(string(content), "{{NAV}}", webNav(active))
	rendered = strings.ReplaceAll(rendered, "{{FOOTER}}", webFooterHTML())
	rendered = strings.ReplaceAll(rendered, "{{VERSION}}", html.EscapeString(version))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, rendered)
}

func (g *Gateway) handleOverview(w http.ResponseWriter) {
	g.serveWebPage(w, "index.html", "overview page")
}

func (g *Gateway) handleLogsPage(w http.ResponseWriter) {
	g.serveWebPage(w, "logs.html", "logs page")
}

func (g *Gateway) handleConfigReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(g.cfg.EffectiveView())
}

func (g *Gateway) handleSessionsPage(w http.ResponseWriter) {
	g.serveWebPage(w, "sessions.html", "sessions page")
}

func (g *Gateway) handleConfigPage(w http.ResponseWriter) {
	g.serveWebPage(w, "config.html", "config page")
}

func (g *Gateway) handleRouteTesterPage(w http.ResponseWriter) {
	g.serveWebPage(w, "routes.html", "route tester page")
}

func (g *Gateway) handleRouteTestReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	model := r.URL.Query().Get("model")
	path := r.URL.Query().Get("path")

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(g.SimulateRoute(path, model))
}

func (g *Gateway) handleAssets(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	content, err := web.Assets.ReadFile(path)
	if err != nil {
		http.Error(w, "asset not found", http.StatusNotFound)
		return
	}

	switch {
	case strings.HasSuffix(path, ".css"):
		w.Header().Set("Content-Type", "text/css")
	case strings.HasSuffix(path, ".js"):
		w.Header().Set("Content-Type", "application/javascript")
	}
	_, _ = w.Write(content)
}

func (g *Gateway) proxyModelRouted(w http.ResponseWriter, r *http.Request, proto Protocol) {
	startedAt := time.Now()

	requestBody, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}

	fields, fieldsOK := decodeJSONObject(requestBody)
	var requestedModel string
	if fieldsOK {
		requestedModel, _ = fields.values["model"].(string)
	}
	if strings.TrimSpace(requestedModel) == "" {
		http.Error(w, "model is required", http.StatusBadRequest)
		return
	}

	candidates, status, err := g.router.resolveCandidates(proto.Name(), requestedModel)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}

	meta, err := prepareProtocolBody(proto, r.URL.Path, requestBody, fields, fieldsOK, candidates[0].modelOverride, false)
	if err != nil {
		logError("failed to analyze request: %v", err)
		meta = RequestMeta{EffectiveBody: requestBody}
	}

	requestLog := RequestLog{
		ID:          newRequestID(),
		CreatedAt:   startedAt,
		Path:        r.URL.Path,
		Model:       meta.EffectiveModel,
		Provider:    candidates[0].provider.Name,
		RequestBody: meta.EffectiveBody,
	}

	resp, _, err := g.forwardWithFailover(r, requestBody, fields, fieldsOK, &requestLog, candidates, meta, proto, false)
	if resp == nil {
		duration := time.Since(startedAt)
		logError("[%s] [%s] [%d] %s %s (%.3fs): %s", requestLog.ID, requestLog.Provider, http.StatusBadGateway, r.Method, r.URL.String(), duration.Seconds(), failureCause(err))
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)

	var respSrc io.Reader = resp.Body
	var respBuf bytes.Buffer
	if g.cfg.Verbose {
		respSrc = io.TeeReader(resp.Body, &respBuf)
	}
	if _, err := io.Copy(w, respSrc); err != nil {
		logError("[%s] [%s] response copy failed: %v", requestLog.ID, requestLog.Provider, err)
	}
	if g.cfg.Verbose && respBuf.Len() > 0 {
		logDebug("[%s] [%s] Response Body: %s", requestLog.ID, requestLog.Provider, respBuf.Bytes())
	}

	duration := time.Since(startedAt)
	logInfo("[%s] [%s] [%d] %s %s (%.3fs)", requestLog.ID, requestLog.Provider, resp.StatusCode, r.Method, r.URL.String(), duration.Seconds())
}

func (g *Gateway) proxyPassthrough(w http.ResponseWriter, r *http.Request, provider ProviderConfig) {
	startedAt := time.Now()
	var reqBody io.Reader = r.Body
	var rawReq []byte
	if g.cfg.Verbose && r.Body != nil {
		var err error
		rawReq, err = io.ReadAll(r.Body)
		if err != nil {
			logError("[passthrough] [%s] read request body failed: %v", provider.Name, err)
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		reqBody = bytes.NewReader(rawReq)
	}

	resp, _, err := g.forwardUpstream(r, reqBody, rawReq, "passthrough", provider)
	if err != nil {
		logError("[passthrough] [%s] upstream request failed: %v", provider.Name, err)
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)

	var respSrc io.Reader = resp.Body
	var respBuf bytes.Buffer
	if g.cfg.Verbose {
		respSrc = io.TeeReader(resp.Body, &respBuf)
	}
	if _, err := io.Copy(w, respSrc); err != nil {
		logError("[passthrough] [%s] response copy failed: %v", provider.Name, err)
	}
	if g.cfg.Verbose && respBuf.Len() > 0 {
		logDebug("[passthrough] [%s] Response Body: %s", provider.Name, respBuf.Bytes())
	}

	duration := time.Since(startedAt)
	logInfo("[passthrough] [%s] [%d] %s %s (%.3fs)", provider.Name, resp.StatusCode, r.Method, r.URL.String(), duration.Seconds())
}

// drainLimit caps how much of a failed upstream body is drained before the
// connection is dropped, so a huge error body cannot stall a request.
const drainLimit = 64 << 10

func (g *Gateway) discardFailedResponse(requestID string, att *attemptResult) {
	if att == nil || att.resp == nil || att.resp.Body == nil {
		return
	}
	if g.cfg.Verbose {
		body, _ := io.ReadAll(io.LimitReader(att.resp.Body, drainLimit))
		if len(body) > 0 {
			logDebug("[%s] [%s] [%d] Upstream Error Body: %s", requestID, att.provider.Name, att.resp.StatusCode, body)
		}
		att.resp.Body.Close()
		return
	}
	_, _ = io.CopyN(io.Discard, att.resp.Body, drainLimit)
	att.resp.Body.Close()
}

// failureCause describes why an upstream attempt failed, for logs and storage.
func failureCause(err error) string {
	if err == nil {
		return "unknown upstream error"
	}
	return err.Error()
}

type errorResponseBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Message string `json:"message"`
}

// errorBody wraps a failure cause in a JSON body so the stored exchange keeps
// the upstream error visible after the request is gone.
func errorBody(cause string) []byte {
	body, err := json.Marshal(errorResponseBody{
		Error: errorDetail{Message: cause},
	})
	if err != nil {
		return nil
	}
	return body
}

type attemptResult struct {
	resp     *http.Response
	meta     RequestMeta
	provider ProviderConfig
	err      error
}

func (g *Gateway) forwardWithFailover(
	r *http.Request,
	requestBody []byte,
	fields requestFields,
	fieldsOK bool,
	requestLog *RequestLog,
	candidates []routeCandidate,
	primaryMeta RequestMeta,
	proto Protocol,
	cacheEnabled bool,
) (*http.Response, RequestMeta, error) {
	var (
		lastHTTP *attemptResult
		lastErr  *attemptResult
	)

	for i, cand := range candidates {
		p := cand.provider
		meta := primaryMeta
		if i > 0 {
			if r.Context().Err() != nil {
				// Client has disconnected or timed out; do not attempt remaining candidates.
				break
			}
			var err error
			meta, err = prepareProtocolBody(proto, r.URL.Path, requestBody, fields, fieldsOK, cand.modelOverride, cacheEnabled)
			if err != nil {
				logError("failed to analyze request for failover provider: %v", err)
				meta = RequestMeta{EffectiveBody: requestBody}
			}
			logInfo("[%s] failover to provider %s (attempt %d/%d)", requestLog.ID, p.Name, i+1, len(candidates))
		}

		resp, duration, err := g.forwardUpstream(r, bytes.NewReader(meta.EffectiveBody), meta.EffectiveBody, requestLog.ID, p)
		att := &attemptResult{
			resp:     resp,
			meta:     meta,
			provider: p,
			err:      err,
		}

		if err != nil {
			lastErr = att
			logError("[%s] upstream request failed for %s (%.3fs): %v", requestLog.ID, p.Name, duration.Seconds(), err)
			continue
		}

		if !shouldFailover(resp, nil) {
			// Success
			g.discardFailedResponse(requestLog.ID, lastHTTP)
			g.applyLogMetadata(requestLog, att.provider, att.meta)
			return resp, meta, nil
		}

		logError("[%s] upstream returned %d from %s (%.3fs)", requestLog.ID, resp.StatusCode, p.Name, duration.Seconds())
		g.discardFailedResponse(requestLog.ID, lastHTTP)
		lastHTTP = att
	}

	// Prefer returning the last received HTTP response (e.g. 5xx/429) so caller can pass it through.
	chosen := lastHTTP
	if chosen == nil {
		chosen = lastErr
	}
	if chosen != nil {
		g.applyLogMetadata(requestLog, chosen.provider, chosen.meta)
		return chosen.resp, chosen.meta, chosen.err
	}

	return nil, primaryMeta, errors.New("failover exhausted without any attempt")
}

func (g *Gateway) applyLogMetadata(requestLog *RequestLog, provider ProviderConfig, meta RequestMeta) {
	requestLog.Model = meta.EffectiveModel
	requestLog.Provider = provider.Name
	requestLog.CacheKey = meta.CacheKey
	requestLog.RequestBody = meta.EffectiveBody
}

func (g *Gateway) respondBadGateway(w http.ResponseWriter, r *http.Request, requestLog RequestLog, err error) {
	duration := time.Since(requestLog.CreatedAt)
	cause := failureCause(err)
	logError("[%s] [%s] [%d] %s %s (%.3fs): %s", requestLog.ID, requestLog.Provider, http.StatusBadGateway, r.Method, r.URL.String(), duration.Seconds(), cause)
	requestLog.CacheKey = ""
	g.saveExchange(requestLog, ResponseLog{
		RequestID:    requestLog.ID,
		StatusCode:   http.StatusBadGateway,
		ResponseBody: errorBody(cause),
		DurationMS:   duration.Milliseconds(),
	}, nil)
	http.Error(w, "upstream request failed", http.StatusBadGateway)
}

func (g *Gateway) forwardUpstream(r *http.Request, body io.Reader, bodyBytes []byte, requestID string, provider ProviderConfig) (*http.Response, time.Duration, error) {
	base, ok := g.bases[provider.BaseURL]
	if !ok {
		return nil, 0, fmt.Errorf("no upstream base URL registered for %q", provider.BaseURL)
	}

	upstreamRequest, err := http.NewRequestWithContext(r.Context(), r.Method, joinUpstreamURL(base, r.URL), body)
	if err != nil {
		return nil, 0, fmt.Errorf("create upstream request: %w", err)
	}

	g.copyRequestHeaders(upstreamRequest.Header, r.Header, provider)
	g.applyProviderHeaders(upstreamRequest.Header, provider, r.URL.Path)

	if g.cfg.Verbose {
		logDebug("[%s] [%s] Upstream Request: %s %s headers=%s", requestID, provider.Name, upstreamRequest.Method, upstreamRequest.URL.String(), formatVerboseHeaders(upstreamRequest.Header))
		if len(bodyBytes) > 0 {
			logDebug("[%s] [%s] Request Body: %s", requestID, provider.Name, bodyBytes)
		}
	}

	startedAt := time.Now()
	resp, err := g.clientForProvider(provider).Do(upstreamRequest)
	duration := time.Since(startedAt)
	if err != nil {
		return nil, duration, fmt.Errorf("send upstream request: %w", err)
	}

	if g.cfg.Verbose {
		logDebug("[%s] [%s] Upstream Response: %d %s headers=%s", requestID, provider.Name, resp.StatusCode, upstreamRequest.URL.String(), formatVerboseHeaders(resp.Header))
	}

	return resp, duration, nil
}

func formatVerboseHeaders(h http.Header) string {
	if len(h) == 0 {
		return "{}"
	}
	redacted := make(map[string]string, len(h))
	for k, vals := range h {
		joined := strings.Join(vals, ", ")
		if isSensitiveHeader(k) {
			redacted[k] = maskHeaderValue(k, joined)
		} else {
			redacted[k] = joined
		}
	}
	b, err := json.Marshal(redacted)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func maskHeaderValue(name, value string) string {
	if strings.EqualFold(name, authHeaderName) {
		if scheme, cred, ok := strings.Cut(value, " "); ok {
			return scheme + " " + maskSecret(strings.TrimSpace(cred))
		}
	}
	return maskSecret(value)
}

func (g *Gateway) applyProviderHeaders(headers http.Header, provider ProviderConfig, path string) {
	proto := findProtocol(path)
	if proto == nil {
		proto = findModelRoutedProtocol(path)
	}
	if proto != nil {
		proto.ApplyHeaders(headers, provider)
	} else if provider.APIKey != "" {
		// Passthrough path with provider API key configured
		passthroughCap, _ := findPassthroughCapability(path)
		if passthroughCap == CapAnthropicMessages || (provider.HasCapability(CapAnthropicMessages) && !provider.HasCapability(CapOpenAICompletions)) {
			// Anthropic target: requires x-api-key and rejects standard Authorization header
			headers.Del(authHeaderName)
			headers.Set("x-api-key", provider.APIKey)
			if headers.Get("anthropic-version") == "" {
				headers.Set("anthropic-version", "2023-06-01")
			}
		} else {
			// OpenAI or multi-capability general target: Bearer auth
			headers.Del(authHeaderName)
			headers.Set(authHeaderName, "Bearer "+provider.APIKey)
			if provider.HasCapability(CapAnthropicMessages) {
				// Inject x-api-key as well for dual-capability providers (e.g. OpenRouter / Cloudflare).
				// Most OpenAI-compatible endpoints ignore extra headers, while Anthropic endpoints accept x-api-key.
				headers.Set("x-api-key", provider.APIKey)
				if headers.Get("anthropic-version") == "" {
					headers.Set("anthropic-version", "2023-06-01")
				}
			}
		}
	}

	// Apply custom headers (can override any header if specified)
	for k, v := range provider.Headers {
		headers.Set(k, v)
	}
}

func joinUpstreamURL(base, incoming *url.URL) string {
	target := *base
	target.Path = joinURLPath(base.Path, incoming.Path)
	target.RawQuery = incoming.RawQuery
	return target.String()
}

func joinURLPath(basePath, requestPath string) string {
	switch {
	case basePath == "":
		return requestPath
	case requestPath == "":
		return basePath
	case strings.HasSuffix(basePath, "/") && strings.HasPrefix(requestPath, "/"):
		return basePath + requestPath[1:]
	case strings.HasSuffix(basePath, "/") || strings.HasPrefix(requestPath, "/"):
		return basePath + requestPath
	default:
		return basePath + "/" + requestPath
	}
}

func (g *Gateway) copyRequestHeaders(dst, src http.Header, provider ProviderConfig) {
	for key, values := range src {
		if isHopByHopHeader(key) {
			continue
		}
		if g.isProviderHeader(key, values, provider) {
			continue
		}
		if strings.EqualFold(key, "Accept-Encoding") {
			continue
		}
		if strings.EqualFold(key, "Content-Length") {
			continue
		}
		dst.Del(key)
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func (g *Gateway) isProviderHeader(key string, values []string, provider ProviderConfig) bool {
	if g.cfg.Auth.Enable {
		if strings.EqualFold(key, authHeaderName) {
			// Strip incoming Authorization because it was used to authenticate with this gateway,
			// preventing the gateway's token from leaking upstream.
			return true
		}
		if strings.EqualFold(key, "x-api-key") {
			// If incoming x-api-key matches the gateway token, strip it to prevent leakage upstream.
			for _, v := range values {
				if v == g.cfg.Auth.Token {
					return true
				}
			}
		}
	}
	if provider.APIKey != "" {
		if strings.EqualFold(key, authHeaderName) || strings.EqualFold(key, "x-api-key") {
			return true
		}
	}
	for k := range provider.Headers {
		if strings.EqualFold(key, k) {
			return true
		}
	}
	return false
}

func copyResponseHeaders(dst, src http.Header) {
	for key, values := range src {
		if isHopByHopHeader(key) {
			continue
		}
		if strings.EqualFold(key, "Content-Length") {
			continue
		}
		dst.Del(key)
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func isHopByHopHeader(header string) bool {
	switch strings.ToLower(header) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}

func (g *Gateway) saveExchange(requestLog RequestLog, responseLog ResponseLog, usage *UsageLog) {
	if g.storage == nil {
		return
	}
	if err := g.storage.SaveExchange(requestLog, responseLog, usage); err != nil {
		logError("save exchange failed: %v", err)
	}
}

func newRequestID() string {
	var bytes [12]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return fmt.Sprintf("req-%d", time.Now().UnixNano())
	}
	return "req-" + hex.EncodeToString(bytes[:])
}
