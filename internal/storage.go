package menshen

import (
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Storage struct {
	db          *sql.DB
	queue       chan exchangeTask
	closed      chan struct{}
	lifecycleMu sync.RWMutex
	stopping    bool
	wg          sync.WaitGroup
}

type exchangeTask struct {
	request  RequestLog
	response ResponseLog
	usage    *UsageLog
}

func OpenStorage(cfg StorageConfig) (*Storage, error) {
	path := cfg.Path
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create sqlite directory: %w", err)
	}

	// Use URI DSN to ensure pragmas apply to all connections in the pool
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// WAL mode for better concurrency
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(time.Hour)

	storage := &Storage{
		db:     db,
		queue:  make(chan exchangeTask, 1024),
		closed: make(chan struct{}),
	}
	if err := storage.init(); err != nil {
		db.Close()
		return nil, err
	}

	storage.backfillSessionTurns()

	storage.wg.Go(storage.worker)
	storage.wg.Go(func() {
		storage.retentionWorker(cfg.RetentionDays)
	})

	return storage, nil
}

func (s *Storage) retentionWorker(days int) {
	if days <= 0 {
		return
	}

	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	// Initial cleanup on start
	if err := s.Cleanup(days); err != nil {
		logError("initial storage cleanup error: %v", err)
	}

	for {
		select {
		case <-ticker.C:
			if err := s.Cleanup(days); err != nil {
				logError("periodic storage cleanup error: %v", err)
			}
		case <-s.closed:
			return
		}
	}
}

func (s *Storage) Cleanup(days int) error {
	if days <= 0 {
		return nil
	}

	threshold := time.Now().AddDate(0, 0, -days).UnixMilli()
	res, err := s.db.Exec(`DELETE FROM request_logs WHERE created_at < ?`, threshold)
	if err != nil {
		return fmt.Errorf("execute cleanup delete: %w", err)
	}

	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("get cleanup rows affected: %w", err)
	}

	if rows > 0 {
		logInfo("Storage cleanup: deleted %d expired log entries older than %d days", rows, days)
	}
	return nil
}

func (s *Storage) init() error {
	statements := []string{
		// 1. Metadata tables
		`CREATE TABLE IF NOT EXISTS request_logs (
			id TEXT PRIMARY KEY,
			model TEXT NOT NULL,
			provider TEXT NOT NULL DEFAULT '',
			path TEXT NOT NULL,
			cache_key TEXT,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS response_logs (
			request_id TEXT PRIMARY KEY,
			status_code INTEGER NOT NULL,
			duration_ms INTEGER NOT NULL,
			from_cache INTEGER DEFAULT 0,
			cache_hit_request_id TEXT,
			FOREIGN KEY(request_id) REFERENCES request_logs(id) ON DELETE CASCADE
		);`,
		// 2. Dedicated body tables
		`CREATE TABLE IF NOT EXISTS request_bodies (
			request_id TEXT PRIMARY KEY,
			content BLOB NOT NULL,
			FOREIGN KEY(request_id) REFERENCES request_logs(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS response_bodies (
			request_id TEXT PRIMARY KEY,
			content BLOB NOT NULL,
			FOREIGN KEY(request_id) REFERENCES request_logs(id) ON DELETE CASCADE
		);`,
		// 3. Usage table
		`CREATE TABLE IF NOT EXISTS usage_logs (
			request_id TEXT PRIMARY KEY,
			prompt_tokens INTEGER,
			completion_tokens INTEGER,
			total_tokens INTEGER,
			cached_tokens INTEGER,
			FOREIGN KEY(request_id) REFERENCES request_logs(id) ON DELETE CASCADE
		);`,
		// 4. Lightweight session index table (zero BLOB reads for session list)
		`CREATE TABLE IF NOT EXISTS session_turns (
			request_id       TEXT PRIMARY KEY,
			session_id       TEXT NOT NULL,
			created_at       INTEGER NOT NULL,
			compacted          INTEGER NOT NULL DEFAULT 0,
			title              TEXT NOT NULL DEFAULT '',
			last_input_preview TEXT NOT NULL DEFAULT '',
			messages_count     INTEGER NOT NULL DEFAULT 0,
			tool_calls       INTEGER NOT NULL DEFAULT 0,
			has_error        INTEGER NOT NULL DEFAULT 0,
			explicit_id      TEXT NOT NULL DEFAULT '',
			system_hash      TEXT NOT NULL DEFAULT '',
			input_hash       TEXT NOT NULL DEFAULT '',
			after_reply_hash TEXT NOT NULL DEFAULT '',
			last_pair_hash   TEXT NOT NULL DEFAULT '',
			response_id      TEXT NOT NULL DEFAULT '',
			resp_anchor      TEXT NOT NULL DEFAULT '',
			FOREIGN KEY(request_id) REFERENCES request_logs(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_requests_created_at ON request_logs(created_at);`,
		`CREATE INDEX IF NOT EXISTS idx_requests_cache_key ON request_logs(cache_key);`,
		`CREATE INDEX IF NOT EXISTS idx_st_session_created ON session_turns(session_id, created_at ASC);`,
		`CREATE INDEX IF NOT EXISTS idx_st_created_session ON session_turns(created_at DESC, session_id);`,
		`CREATE INDEX IF NOT EXISTS idx_st_after_reply     ON session_turns(after_reply_hash, created_at DESC) WHERE after_reply_hash != '';`,
		`CREATE INDEX IF NOT EXISTS idx_st_input_hash      ON session_turns(input_hash, created_at DESC)       WHERE input_hash != '';`,
		`CREATE INDEX IF NOT EXISTS idx_st_last_pair       ON session_turns(last_pair_hash, created_at DESC)   WHERE last_pair_hash != '';`,
		`CREATE INDEX IF NOT EXISTS idx_st_explicit        ON session_turns(explicit_id, created_at DESC)      WHERE explicit_id != '';`,
		`CREATE INDEX IF NOT EXISTS idx_st_response_id     ON session_turns(response_id)                       WHERE response_id != '';`,
	}

	for _, statement := range statements {
		if _, err := s.db.Exec(statement); err != nil {
			return fmt.Errorf("initialize sqlite: %w", err)
		}
	}
	return nil
}

func (s *Storage) SaveExchange(request RequestLog, response ResponseLog, usage *UsageLog) error {
	s.lifecycleMu.RLock()
	defer s.lifecycleMu.RUnlock()
	if s.stopping {
		return fmt.Errorf("storage closed, dropping log for %s", request.ID)
	}
	select {
	case s.queue <- exchangeTask{request, response, usage}:
		return nil
	default:
		return fmt.Errorf("storage queue full, dropping log for %s", request.ID)
	}
}

func (s *Storage) worker() {
	for task := range s.queue {
		if err := s.saveExchangeSync(task.request, task.response, task.usage); err != nil {
			fmt.Fprintf(os.Stderr, "sqlite worker error: %v\n", err)
		}
	}
}

func (s *Storage) saveExchangeSync(request RequestLog, response ResponseLog, usage *UsageLog) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin sqlite transaction: %w", err)
	}
	defer tx.Rollback()

	inserted, err := insertExchangeRowsTx(tx, request, response, usage)
	if err != nil {
		return err
	}

	// Session index turn. A cache replay is not a new conversation turn:
	// its bodies are identical to the original request, so indexing it would
	// duplicate the turn's hashes and inflate the session's turn count.
	if inserted && !response.FromCache {
		turnMeta := extractSessionTurnMeta(
			request.ID,
			request.CreatedAt.UnixMilli(),
			request.Path,
			response.StatusCode,
			request.RequestBody,
			response.ResponseBody,
		)
		if _, err := insertSessionTurnTx(tx, turnMeta); err != nil {
			return fmt.Errorf("index session turn: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit sqlite transaction: %w", err)
	}
	return nil
}

// insertExchangeRowsTx writes request/response metadata, bodies and usage rows
// within tx (no session indexing). The request row uses INSERT OR IGNORE so a
// duplicate id is reported atomically (inserted=false) instead of racing a
// separate existence check.
func insertExchangeRowsTx(tx *sql.Tx, request RequestLog, response ResponseLog, usage *UsageLog) (bool, error) {
	res, err := tx.Exec(
		`INSERT OR IGNORE INTO request_logs (id, model, provider, path, cache_key, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		request.ID,
		request.Model,
		request.Provider,
		request.Path,
		nullIfEmpty(request.CacheKey),
		request.CreatedAt.UnixMilli(),
	)
	if err != nil {
		return false, fmt.Errorf("insert request log: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("request log rows affected: %w", err)
	}
	if n == 0 {
		return false, nil
	}

	if _, err := tx.Exec(
		`INSERT INTO response_logs (request_id, status_code, duration_ms, from_cache, cache_hit_request_id) VALUES (?, ?, ?, ?, ?)`,
		response.RequestID,
		response.StatusCode,
		response.DurationMS,
		boolToInt(response.FromCache),
		nullIfEmpty(response.CacheHitRequestID),
	); err != nil {
		return false, fmt.Errorf("insert response log: %w", err)
	}

	if len(request.RequestBody) > 0 {
		if _, err := tx.Exec(`INSERT INTO request_bodies (request_id, content) VALUES (?, ?)`, request.ID, request.RequestBody); err != nil {
			return false, fmt.Errorf("insert request body: %w", err)
		}
	}
	if len(response.ResponseBody) > 0 {
		if _, err := tx.Exec(`INSERT INTO response_bodies (request_id, content) VALUES (?, ?)`, response.RequestID, response.ResponseBody); err != nil {
			return false, fmt.Errorf("insert response body: %w", err)
		}
	}

	if usage != nil {
		if _, err := tx.Exec(
			`INSERT INTO usage_logs (request_id, prompt_tokens, completion_tokens, total_tokens, cached_tokens) VALUES (?, ?, ?, ?, ?)`,
			usage.RequestID,
			nullableInt64(usage.PromptTokens),
			nullableInt64(usage.CompletionTokens),
			nullableInt64(usage.TotalTokens),
			nullableInt64(usage.CachedTokens),
		); err != nil {
			return false, fmt.Errorf("insert usage log: %w", err)
		}
	}
	return true, nil
}

// SaveIngestedExchange persists an externally captured exchange (e.g. an
// Antigravity hook) under a caller-supplied session id, bypassing hash-based
// session matching. Idempotent on request.ID: duplicate is true if already stored.
func (s *Storage) SaveIngestedExchange(request RequestLog, response ResponseLog, usage *UsageLog, sessionID string) (bool, error) {
	s.lifecycleMu.RLock()
	if s.stopping {
		s.lifecycleMu.RUnlock()
		return false, fmt.Errorf("storage closed, dropping ingest for %s", request.ID)
	}
	s.wg.Add(1)
	s.lifecycleMu.RUnlock()
	defer s.wg.Done()
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("begin sqlite transaction: %w", err)
	}
	defer tx.Rollback()

	inserted, err := insertExchangeRowsTx(tx, request, response, usage)
	if err != nil {
		return false, err
	}
	if !inserted {
		return true, nil
	}

	turnMeta := extractSessionTurnMeta(
		request.ID,
		request.CreatedAt.UnixMilli(),
		request.Path,
		response.StatusCode,
		request.RequestBody,
		response.ResponseBody,
	)
	if err := insertSessionTurnExplicitTx(tx, turnMeta, sessionID); err != nil {
		return false, fmt.Errorf("index ingested session turn: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit sqlite transaction: %w", err)
	}
	return false, nil
}

func (s *Storage) FindCachedResponse(cacheKey string, maxAge int64) (*CachedResponse, error) {
	if cacheKey == "" {
		return nil, nil
	}

	query := `
		SELECT rl.id, rs.status_code, rb.content
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		JOIN response_bodies rb ON rb.request_id = rl.id
		WHERE rl.cache_key = ?
		  AND rs.status_code = 200
		  AND rs.from_cache = 0
	`

	args := []any{cacheKey}
	if maxAge > 0 {
		query += ` AND rl.created_at >= ?`
		args = append(args, time.Now().UnixMilli()-maxAge*1000)
	}

	query += ` ORDER BY rl.created_at DESC LIMIT 1`

	var cached CachedResponse
	err := s.db.QueryRow(query, args...).Scan(&cached.RequestID, &cached.StatusCode, &cached.ResponseBody)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query cached response: %w", err)
	}

	return &cached, nil
}

const (
	sqlReqMessagesExpr = `CASE 
		WHEN json_valid(rb.content) = 1 THEN 
			COALESCE(
				CASE 
					WHEN json_array_length(rb.content, '$.messages') IS NOT NULL THEN
						json_array_length(rb.content, '$.messages') + 
						CASE 
							WHEN json_extract(rb.content, '$.system') IS NOT NULL 
							     AND json_extract(rb.content, '$.system') != '' 
							     AND json_extract(rb.content, '$.system') != '[]' THEN 1 
							ELSE 0 
						END
					WHEN json_extract(rb.content, '$.system') IS NOT NULL 
					     AND json_extract(rb.content, '$.system') != '' 
					     AND json_extract(rb.content, '$.system') != '[]' THEN 1
					ELSE NULL
				END,
				json_array_length(rb.content, '$.input'),
				CASE WHEN json_extract(rb.content, '$.prompt') IS NOT NULL THEN 1 ELSE NULL END,
				CASE WHEN json_extract(rb.content, '$.input') IS NOT NULL THEN 1 ELSE NULL END,
				1
			)
		WHEN rb.content IS NOT NULL AND LENGTH(rb.content) > 0 THEN 1
		ELSE 0
	END`

	sqlRespMessagesExpr = `CASE 
		WHEN rs.status_code >= 400 THEN 0
		WHEN json_valid(rsb.content) = 1 THEN 
			COALESCE(json_array_length(rsb.content, '$.choices'), 1)
		WHEN rsb.content LIKE 'data:%' THEN 1
		WHEN rsb.content IS NOT NULL AND LENGTH(rsb.content) > 0 THEN 1
		ELSE 0
	END`
)

// LogPage is one page of audit log entries plus the total number of matches.
type LogPage struct {
	Entries []LogEntry `json:"entries"`
	Total   int        `json:"total"`
}

// RequestLogs returns a page of audit logs newest-first, optionally filtered by
// a case-insensitive substring query (id/model/provider/path/preview) and a
// status class ("2xx", "4xx", "5xx", "499").
func (s *Storage) RequestLogs(days, limit, offset int, query, status string) (*LogPage, error) {
	const joins = `
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		LEFT JOIN usage_logs ul ON ul.request_id = rl.id
		LEFT JOIN session_turns st ON st.request_id = rl.id`
	where := ` WHERE rl.created_at >= (unixepoch('now', ?) * 1000)`
	args := []any{fmt.Sprintf("-%d days", days)}
	switch status {
	case "2xx":
		where += ` AND rs.status_code >= 200 AND rs.status_code < 300`
	case "4xx":
		where += ` AND rs.status_code >= 400 AND rs.status_code < 500 AND rs.status_code != 499`
	case "5xx":
		where += ` AND rs.status_code >= 500`
	case "499":
		where += ` AND rs.status_code = 499`
	}
	if query != "" {
		where += ` AND instr(lower(rl.id || ' ' || COALESCE(rl.model, '') || ' ' || COALESCE(rl.provider, '') || ' ' || rl.path || ' ' || COALESCE(NULLIF(st.last_input_preview, ''), st.title, '')), lower(?)) > 0`
		args = append(args, query)
	}

	page := &LogPage{}
	if err := s.db.QueryRow(`SELECT COUNT(*)`+joins+where, args...).Scan(&page.Total); err != nil {
		return nil, fmt.Errorf("count request logs: %w", err)
	}

	rows, err := s.db.Query(`
		SELECT
			rl.id, rl.created_at, rl.model, COALESCE(rl.provider, ''), rl.path,
			rs.status_code, rs.duration_ms,
			COALESCE(ul.total_tokens, 0),
			COALESCE(st.messages_count, 0) AS req_messages,
			CASE WHEN rs.status_code >= 400 THEN 0 ELSE 1 END AS resp_messages,
			COALESCE(NULLIF(st.last_input_preview, ''), st.title, '') AS req_preview`+joins+where+`
		ORDER BY rl.created_at DESC
		LIMIT ? OFFSET ?
	`, append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("query request logs: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var l LogEntry
		if err := rows.Scan(
			&l.ID, &l.CreatedAt, &l.Model, &l.Provider, &l.Path,
			&l.StatusCode, &l.DurationMS, &l.TotalTokens,
			&l.MessagesCount,
			&l.ResponseMessages,
			&l.RequestBodyPreview,
		); err != nil {
			return nil, fmt.Errorf("scan log entry: %w", err)
		}
		page.Entries = append(page.Entries, l)
	}
	return page, rows.Err()
}

// DeleteRequestLog removes one audited exchange; child rows (response, usage,
// bodies, session turn) are removed by ON DELETE CASCADE.
func (s *Storage) DeleteRequestLog(id string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM request_logs WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete request log: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete request log rows: %w", err)
	}
	return n > 0, nil
}

// DeleteSession removes a session's turns together with all of their audited
// exchanges (cascading to responses, usage, and bodies).
func (s *Storage) DeleteSession(id string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM request_logs WHERE id IN (SELECT request_id FROM session_turns WHERE session_id = ?)`, id)
	if err != nil {
		return false, fmt.Errorf("delete session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete session rows: %w", err)
	}
	return n > 0, nil
}

func (s *Storage) RequestDetail(id string) (*LogDetail, error) {
	var d LogDetail
	var resBody, reqBody []byte
	query := fmt.Sprintf(`
		SELECT 
			rl.id, rl.created_at, rl.model, COALESCE(rl.provider, ''), rl.path, 
			rs.status_code, rs.duration_ms, 
			COALESCE(rsb.content, ''),
			COALESCE(rb.content, ''),
			COALESCE(ul.total_tokens, 0),
			%s AS req_messages,
			%s AS resp_messages
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		LEFT JOIN usage_logs ul ON ul.request_id = rl.id
		LEFT JOIN request_bodies rb ON rb.request_id = rl.id
		LEFT JOIN response_bodies rsb ON rsb.request_id = rl.id
		WHERE rl.id = ?
	`, sqlReqMessagesExpr, sqlRespMessagesExpr)
	err := s.db.QueryRow(query, id).Scan(
		&d.ID, &d.CreatedAt, &d.Model, &d.Provider, &d.Path,
		&d.StatusCode, &d.DurationMS, &resBody,
		&reqBody,
		&d.TotalTokens,
		&d.MessagesCount,
		&d.ResponseMessages,
	)
	if err != nil {
		return nil, fmt.Errorf("query request detail: %w", err)
	}
	d.ResponseBody = string(resBody)
	d.RequestBody = string(reqBody)
	return &d, nil
}

func (s *Storage) UsageSummary(days int) (*UsageSummary, error) {
	var summary UsageSummary
	err := s.db.QueryRow(`
		SELECT
			COUNT(*) AS total_requests,
			COALESCE(SUM(CASE WHEN rs.from_cache = 1 THEN 1 ELSE 0 END), 0) AS cache_hits,
			COALESCE(SUM(COALESCE(ul.total_tokens, 0)), 0) AS total_tokens,
			COALESCE(SUM(COALESCE(ul.prompt_tokens, 0)), 0) AS prompt_tokens,
			COALESCE(SUM(COALESCE(ul.completion_tokens, 0)), 0) AS completion_tokens,
			COALESCE(SUM(COALESCE(ul.cached_tokens, 0)), 0) AS cached_tokens,
			COALESCE(SUM(CASE WHEN rs.from_cache = 1 THEN COALESCE((
				SELECT oul.total_tokens FROM usage_logs oul
				WHERE oul.request_id = rs.cache_hit_request_id
			), 0) ELSE 0 END), 0) AS saved_tokens
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		LEFT JOIN usage_logs ul ON ul.request_id = rl.id
		WHERE rl.created_at >= (unixepoch('now', ?) * 1000)
	`, fmt.Sprintf("-%d days", days)).Scan(
		&summary.TotalRequests,
		&summary.CacheHits,
		&summary.TotalTokens,
		&summary.PromptTokens,
		&summary.CompletionTokens,
		&summary.CachedTokens,
		&summary.SavedTokens,
	)
	if err != nil {
		return nil, fmt.Errorf("query usage summary: %w", err)
	}
	return &summary, nil
}

func (s *Storage) DailyUsage(days int) ([]DailyUsage, error) {
	rows, err := s.db.Query(`
		SELECT
			DATE(rl.created_at / 1000, 'unixepoch') AS date,
			SUM(COALESCE(ul.total_tokens, 0)) AS total_tokens,
			SUM(COALESCE(ul.prompt_tokens, 0)) AS prompt_tokens,
			SUM(COALESCE(ul.completion_tokens, 0)) AS completion_tokens,
			SUM(COALESCE(ul.cached_tokens, 0)) AS cached_tokens,
			SUM(CASE WHEN rs.from_cache = 1 THEN COALESCE((
				SELECT oul.total_tokens FROM usage_logs oul
				WHERE oul.request_id = rs.cache_hit_request_id
			), 0) ELSE 0 END) AS saved_tokens,
			COUNT(*) AS request_count,
			SUM(CASE WHEN rs.from_cache = 1 THEN 1 ELSE 0 END) AS cache_hits
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		LEFT JOIN usage_logs ul ON ul.request_id = rl.id
		WHERE rl.created_at >= (unixepoch('now', ?) * 1000)
		GROUP BY date
		ORDER BY date ASC
	`, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, fmt.Errorf("query daily usage: %w", err)
	}
	defer rows.Close()

	var results []DailyUsage
	for rows.Next() {
		var d DailyUsage
		if err := rows.Scan(&d.Date, &d.TotalTokens, &d.PromptTokens, &d.CompletionTokens, &d.CachedTokens, &d.SavedTokens, &d.RequestCount, &d.CacheHits); err != nil {
			return nil, fmt.Errorf("scan daily usage: %w", err)
		}
		results = append(results, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate daily usage: %w", err)
	}
	return results, nil
}

type durationStats struct {
	avg int64
	p50 int64
	p95 int64
}

func percentileSorted(sorted []int64, p float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := float64(n-1) * p
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if hi >= n {
		hi = n - 1
	}
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo] + int64(math.Round(float64(sorted[hi]-sorted[lo])*frac))
}

// durationStatsByGroup computes avg/p50/p95 duration (ms) for non-cache
// requests grouped by either "model" or "provider".
func (s *Storage) durationStatsByGroup(days int, column string) (map[string]durationStats, error) {
	var expr string
	switch column {
	case "model":
		expr = "COALESCE(NULLIF(rl.model, ''), '(unknown)')"
	case "provider":
		expr = "COALESCE(NULLIF(rl.provider, ''), '(unknown)')"
	default:
		return nil, fmt.Errorf("unsupported group column: %s", column)
	}

	rows, err := s.db.Query(`
		SELECT `+expr+` AS grp, rs.duration_ms
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		WHERE rl.created_at >= (unixepoch('now', ?) * 1000)
		  AND rs.from_cache = 0
	`, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, fmt.Errorf("query durations by %s: %w", column, err)
	}
	defer rows.Close()

	grouped := make(map[string][]int64)
	for rows.Next() {
		var key string
		var ms int64
		if err := rows.Scan(&key, &ms); err != nil {
			return nil, fmt.Errorf("scan duration by %s: %w", column, err)
		}
		grouped[key] = append(grouped[key], ms)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate durations by %s: %w", column, err)
	}

	stats := make(map[string]durationStats, len(grouped))
	for key, vals := range grouped {
		slices.Sort(vals)
		var sum int64
		for _, v := range vals {
			sum += v
		}
		stats[key] = durationStats{
			avg: sum / int64(len(vals)),
			p50: percentileSorted(vals, 0.50),
			p95: percentileSorted(vals, 0.95),
		}
	}
	return stats, nil
}

func (s *Storage) ModelUsageReports(days int) ([]ModelUsageReport, error) {
	rows, err := s.db.Query(`
		SELECT
			COALESCE(NULLIF(rl.model, ''), '(unknown)') AS model,
			COUNT(*) AS request_count,
			SUM(CASE WHEN rs.from_cache = 1 THEN 1 ELSE 0 END) AS cache_hits,
			SUM(COALESCE(ul.prompt_tokens, 0)) AS prompt_tokens,
			SUM(COALESCE(ul.completion_tokens, 0)) AS completion_tokens,
			SUM(COALESCE(ul.total_tokens, 0)) AS total_tokens,
			SUM(COALESCE(ul.cached_tokens, 0)) AS cached_tokens,
			SUM(CASE WHEN rs.from_cache = 1 THEN COALESCE((
				SELECT oul.total_tokens FROM usage_logs oul
				WHERE oul.request_id = rs.cache_hit_request_id
			), 0) ELSE 0 END) AS saved_tokens,
			SUM(CASE WHEN rs.status_code >= 400 THEN 1 ELSE 0 END) AS error_count,
			SUM(CASE WHEN rs.status_code = 429 THEN 1 ELSE 0 END) AS status_429_count,
			SUM(CASE WHEN rs.status_code = 499 THEN 1 ELSE 0 END) AS status_499_count
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		LEFT JOIN usage_logs ul ON ul.request_id = rl.id
		WHERE rl.created_at >= (unixepoch('now', ?) * 1000)
		GROUP BY rl.model
		ORDER BY total_tokens DESC, request_count DESC
	`, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, fmt.Errorf("query model usage report: %w", err)
	}
	defer rows.Close()

	reports := make([]ModelUsageReport, 0)
	for rows.Next() {
		var report ModelUsageReport
		if err := rows.Scan(
			&report.Model,
			&report.RequestCount,
			&report.CacheHits,
			&report.PromptTokens,
			&report.CompletionTokens,
			&report.TotalTokens,
			&report.CachedTokens,
			&report.SavedTokens,
			&report.ErrorCount,
			&report.Status429Count,
			&report.Status499Count,
		); err != nil {
			return nil, fmt.Errorf("scan model usage report: %w", err)
		}
		reports = append(reports, report)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate model usage report: %w", err)
	}

	durStats, err := s.durationStatsByGroup(days, "model")
	if err != nil {
		return nil, err
	}
	for i := range reports {
		if st, ok := durStats[reports[i].Model]; ok {
			reports[i].AvgDurationMS = st.avg
			reports[i].P50DurationMS = st.p50
			reports[i].P95DurationMS = st.p95
		}
	}

	return reports, nil
}

func (s *Storage) ProviderUsageReports(days int) ([]ProviderUsageReport, error) {
	rows, err := s.db.Query(`
		SELECT
			COALESCE(NULLIF(rl.provider, ''), '(unknown)') AS provider,
			COUNT(*) AS request_count,
			SUM(CASE WHEN rs.from_cache = 1 THEN 1 ELSE 0 END) AS cache_hits,
			SUM(COALESCE(ul.prompt_tokens, 0)) AS prompt_tokens,
			SUM(COALESCE(ul.completion_tokens, 0)) AS completion_tokens,
			SUM(COALESCE(ul.total_tokens, 0)) AS total_tokens,
			SUM(COALESCE(ul.cached_tokens, 0)) AS cached_tokens,
			SUM(CASE WHEN rs.from_cache = 1 THEN COALESCE((
				SELECT oul.total_tokens FROM usage_logs oul
				WHERE oul.request_id = rs.cache_hit_request_id
			), 0) ELSE 0 END) AS saved_tokens,
			SUM(CASE WHEN rs.status_code >= 400 THEN 1 ELSE 0 END) AS error_count,
			SUM(CASE WHEN rs.status_code = 429 THEN 1 ELSE 0 END) AS status_429_count,
			SUM(CASE WHEN rs.status_code = 499 THEN 1 ELSE 0 END) AS status_499_count
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		LEFT JOIN usage_logs ul ON ul.request_id = rl.id
		WHERE rl.created_at >= (unixepoch('now', ?) * 1000)
		GROUP BY rl.provider
		ORDER BY total_tokens DESC, request_count DESC
	`, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, fmt.Errorf("query provider usage report: %w", err)
	}
	defer rows.Close()

	reports := make([]ProviderUsageReport, 0)
	for rows.Next() {
		var report ProviderUsageReport
		if err := rows.Scan(
			&report.Provider,
			&report.RequestCount,
			&report.CacheHits,
			&report.PromptTokens,
			&report.CompletionTokens,
			&report.TotalTokens,
			&report.CachedTokens,
			&report.SavedTokens,
			&report.ErrorCount,
			&report.Status429Count,
			&report.Status499Count,
		); err != nil {
			return nil, fmt.Errorf("scan provider usage report: %w", err)
		}
		reports = append(reports, report)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate provider usage report: %w", err)
	}

	durStats, err := s.durationStatsByGroup(days, "provider")
	if err != nil {
		return nil, err
	}
	for i := range reports {
		if st, ok := durStats[reports[i].Provider]; ok {
			reports[i].AvgDurationMS = st.avg
			reports[i].P50DurationMS = st.p50
			reports[i].P95DurationMS = st.p95
		}
	}

	return reports, nil
}

// backfillSessionTurns synchronously indexes legacy request_logs rows that predate
// the session_turns table in small batches during startup before serving traffic.
func (s *Storage) backfillSessionTurns() {
	const (
		batchSize   = 200
		logInterval = 1000
	)
	total := 0
	lastLoggedTotal := 0
	started := false

	for {
		select {
		case <-s.closed:
			return
		default:
		}

		n, err := s.backfillSessionTurnsBatch(batchSize)
		if err != nil {
			logError("session backfill error: %v", err)
			return
		}
		if n > 0 && !started {
			started = true
			logInfo("Upgrading database: indexing legacy requests for sessions...")
		}
		total += n
		if started && n == batchSize && total-lastLoggedTotal >= logInterval {
			lastLoggedTotal = total
			logInfo("Upgrading database: indexed %d legacy requests so far...", total)
		}
		if n < batchSize {
			if total > 0 {
				logInfo("Session backfill completed: indexed %d legacy requests", total)
			}
			return
		}
	}
}

func (s *Storage) backfillSessionTurnsBatch(limit int) (int, error) {
	rows, err := s.db.Query(`
		SELECT
			rl.id, rl.created_at, rl.path, rs.status_code,
			COALESCE(rb.content, X''), COALESCE(rsb.content, X'')
		FROM request_logs rl
		JOIN response_logs rs ON rs.request_id = rl.id
		LEFT JOIN session_turns st ON st.request_id = rl.id
		LEFT JOIN request_bodies rb ON rb.request_id = rl.id
		LEFT JOIN response_bodies rsb ON rsb.request_id = rl.id
		WHERE st.request_id IS NULL AND rs.from_cache = 0
		ORDER BY rl.created_at ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return 0, fmt.Errorf("query unindexed session turns: %w", err)
	}

	metas := make([]sessionTurnMeta, 0, limit)
	for rows.Next() {
		var (
			id         string
			createdAt  int64
			path       string
			statusCode int
			reqBody    []byte
			respBody   []byte
		)
		if err := rows.Scan(&id, &createdAt, &path, &statusCode, &reqBody, &respBody); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan unindexed session turn: %w", err)
		}
		metas = append(metas, extractSessionTurnMeta(id, createdAt, path, statusCode, reqBody, respBody))
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterate unindexed session turns: %w", err)
	}
	rows.Close()

	if len(metas) == 0 {
		return 0, nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin backfill tx: %w", err)
	}
	defer tx.Rollback()

	for _, meta := range metas {
		if _, err := insertSessionTurnTx(tx, meta); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit backfill tx: %w", err)
	}
	return len(metas), nil
}

func (s *Storage) Sessions(days int, minTurns int, limit int, offset int) ([]SessionSummary, error) {
	return s.SessionsFiltered(days, minTurns, limit, offset, false, "")
}

// SessionsFiltered lists sessions, optionally restricted to those with errors
// and/or those that used a given provider. Filtering happens in SQL so it stays
// correct across pagination, not just within the loaded page.
func (s *Storage) SessionsFiltered(days int, minTurns int, limit int, offset int, errorsOnly bool, provider string) ([]SessionSummary, error) {
	if minTurns <= 0 {
		minTurns = 2
	}
	if limit <= 0 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	query := `
		SELECT
			st.session_id,
			COALESCE((SELECT st2.title FROM session_turns st2 WHERE st2.session_id = st.session_id ORDER BY st2.created_at ASC LIMIT 1), '') AS title,
			COUNT(*) AS turns,
			MAX(st.messages_count) AS messages_count,
			SUM(st.tool_calls) AS tool_calls,
			SUM(COALESCE(ul.total_tokens, 0)) AS total_tokens,
			SUM(COALESCE(ul.prompt_tokens, 0)) AS prompt_tokens,
			SUM(COALESCE(ul.completion_tokens, 0)) AS completion_tokens,
			SUM(COALESCE(ul.cached_tokens, 0)) AS cached_tokens,
			SUM(rs.duration_ms) AS total_duration_ms,
			MIN(st.created_at) AS started_at,
			MAX(st.created_at) AS last_active_at,
			SUM(st.has_error) AS error_count,
			SUM(st.compacted) AS compacted_count,
			COALESCE(GROUP_CONCAT(DISTINCT NULLIF(rl.provider, '')), '') AS providers,
			COALESCE(GROUP_CONCAT(DISTINCT NULLIF(rl.model, '')), '') AS models
		FROM session_turns st
		JOIN request_logs rl ON rl.id = st.request_id
		JOIN response_logs rs ON rs.request_id = st.request_id
		LEFT JOIN usage_logs ul ON ul.request_id = st.request_id
		WHERE st.session_id IN (
			SELECT session_id
			FROM session_turns
			WHERE created_at >= (unixepoch('now', ?) * 1000)
		)`
	args := []any{fmt.Sprintf("-%d days", days)}
	if provider != "" {
		query += ` AND st.session_id IN (
			SELECT st2.session_id FROM session_turns st2
			JOIN request_logs rl2 ON rl2.id = st2.request_id
			WHERE rl2.provider = ?
		)`
		args = append(args, provider)
	}
	query += ` GROUP BY st.session_id HAVING COUNT(*) >= ?`
	args = append(args, minTurns)
	if errorsOnly {
		query += ` AND SUM(st.has_error) > 0`
	}
	query += ` ORDER BY last_active_at DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("query sessions: %w", err)
	}
	defer rows.Close()

	summaries := make([]SessionSummary, 0)
	for rows.Next() {
		var (
			item         SessionSummary
			providersCSV string
			modelsCSV    string
		)
		if err := rows.Scan(
			&item.ID,
			&item.Title,
			&item.Turns,
			&item.MessagesCount,
			&item.ToolCalls,
			&item.TotalTokens,
			&item.PromptTokens,
			&item.CompletionTokens,
			&item.CachedTokens,
			&item.TotalDurationMS,
			&item.StartedAt,
			&item.LastActiveAt,
			&item.ErrorCount,
			&item.CompactedCount,
			&providersCSV,
			&modelsCSV,
		); err != nil {
			return nil, fmt.Errorf("scan session summary: %w", err)
		}
		item.Providers = splitSortedCSV(providersCSV)
		item.Models = splitSortedCSV(modelsCSV)
		summaries = append(summaries, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sessions: %w", err)
	}
	return summaries, nil
}

func splitSortedCSV(csv string) []string {
	if csv == "" {
		return nil
	}
	var out []string
	for part := range strings.SplitSeq(csv, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Storage) SessionDetail(sessionID string) (*SessionDetail, error) {
	// Phase 1: Load metadata and response bodies (skip request_bodies to avoid
	// reading O(N^2) duplicated conversation history).
	rows, err := s.db.Query(`
		SELECT
			rl.id, rl.created_at, rl.model, COALESCE(rl.provider, ''), rl.path,
			rs.status_code, rs.duration_ms, COALESCE(rs.from_cache, 0),
			st.compacted, st.messages_count, st.input_hash,
			COALESCE(ul.prompt_tokens, 0), COALESCE(ul.completion_tokens, 0),
			COALESCE(ul.total_tokens, 0), COALESCE(ul.cached_tokens, 0),
			COALESCE(rsb.content, X'')
		FROM session_turns st
		JOIN request_logs rl ON rl.id = st.request_id
		JOIN response_logs rs ON rs.request_id = st.request_id
		LEFT JOIN usage_logs ul ON ul.request_id = st.request_id
		LEFT JOIN response_bodies rsb ON rsb.request_id = st.request_id
		WHERE st.session_id = ?
		ORDER BY st.created_at ASC
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query session detail: %w", err)
	}
	defer rows.Close()

	var records []rawSessionRecord
	for rows.Next() {
		var (
			rec       rawSessionRecord
			fromCache int
			compacted int
		)
		if err := rows.Scan(
			&rec.ID, &rec.CreatedAt, &rec.Model, &rec.Provider, &rec.Path,
			&rec.StatusCode, &rec.DurationMS, &fromCache,
			&compacted, &rec.MessagesCount, &rec.InputHash,
			&rec.PromptTokens, &rec.CompletionTokens,
			&rec.TotalTokens, &rec.CachedTokens,
			&rec.ResponseBody,
		); err != nil {
			return nil, fmt.Errorf("scan session detail record: %w", err)
		}
		rec.FromCache = fromCache != 0
		rec.Compacted = compacted != 0
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate session detail records: %w", err)
	}
	if len(records) == 0 {
		return nil, sql.ErrNoRows
	}

	// Phase 2: Load request_bodies only for segment tail anchors (typically 1 row
	// for an uncompacted linear session instead of all N turns), chunked to stay
	// well below SQLite's bind parameter limit.
	const anchorBatchSize = 500
	anchorIndices := selectRequestBodyAnchorIndices(records)
	for start := 0; start < len(anchorIndices); start += anchorBatchSize {
		batch := anchorIndices[start:min(start+anchorBatchSize, len(anchorIndices))]
		placeholders := strings.Repeat("?,", len(batch))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(batch))
		idToIdx := make(map[string]int, len(batch))
		for i, recIdx := range batch {
			id := records[recIdx].ID
			args[i] = id
			idToIdx[id] = recIdx
		}
		if err := s.loadAnchorRequestBodies(placeholders, args, idToIdx, records); err != nil {
			return nil, err
		}
	}
	loadReqBody := func(reqID string) []byte {
		var body []byte
		_ = s.db.QueryRow(`SELECT content FROM request_bodies WHERE request_id = ?`, reqID).Scan(&body)
		return body
	}

	return buildSessionDetail(sessionID, records, loadReqBody), nil
}

func (s *Storage) loadAnchorRequestBodies(placeholders string, args []any, idToIdx map[string]int, records []rawSessionRecord) error {
	rbRows, err := s.db.Query(
		`SELECT request_id, content FROM request_bodies WHERE request_id IN (`+placeholders+`)`,
		args...,
	)
	if err != nil {
		return fmt.Errorf("query session anchor request bodies: %w", err)
	}
	defer rbRows.Close()
	for rbRows.Next() {
		var (
			reqID   string
			content []byte
		)
		if err := rbRows.Scan(&reqID, &content); err != nil {
			return fmt.Errorf("scan anchor request body: %w", err)
		}
		if idx, ok := idToIdx[reqID]; ok {
			records[idx].RequestBody = content
		}
	}
	if err := rbRows.Err(); err != nil {
		return fmt.Errorf("iterate anchor request bodies: %w", err)
	}
	return nil
}

func (s *Storage) Close() error {
	s.lifecycleMu.Lock()
	if s.stopping {
		s.lifecycleMu.Unlock()
		return nil
	}
	s.stopping = true
	close(s.closed)
	close(s.queue)
	s.lifecycleMu.Unlock()

	s.wg.Wait()
	return s.db.Close()
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}
