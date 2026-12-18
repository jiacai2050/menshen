-- menshen Mock Data Generator
-- Schema: request_logs, response_logs, request_bodies, response_bodies, usage_logs, session_turns
--
-- Usage:
--   1. Start menshen once against an empty database (creates the schema), then stop it.
--   2. sqlite3 data/menshen.db < e2e/mock.sql
--   3. Start menshen again: the session indexer backfills the three crafted
--      coding-agent sessions (A/B/C) on startup.
--
-- Contents:
--   * 1000 bulk requests over the last 30 days (Overview / Audit Logs screenshots),
--     with consistent model/provider pairs, mixed statuses (200/429/500/499) and cache hits.
--   * Session A: 6-turn OpenAI coding session with tool calls (Read / Edit / Bash).
--   * Session B: 4-turn Anthropic session with thinking, a 429 + retry, and a
--     context compaction (shows the "Context compacted" separator).
--   * Session C: 4-turn session switching provider/model mid-session.

PRAGMA foreign_keys = ON;

-- 1. Clear existing data (children first)
DELETE FROM session_turns;
DELETE FROM usage_logs;
DELETE FROM response_bodies;
DELETE FROM request_bodies;
DELETE FROM response_logs;
DELETE FROM request_logs;

-- ============================================================
-- 2. Bulk: 1000 requests spread over the last 30 days
-- ============================================================

INSERT INTO request_logs (id, created_at, path, model, provider, cache_key)
WITH RECURSIVE cnt(x) AS (
    SELECT 1 UNION ALL SELECT x + 1 FROM cnt WHERE x < 1000
)
SELECT
    'mock-req-' || x || '-' || lower(hex(randomblob(4))),
    (unixepoch('now') - (x % 30) * 86400 - (abs(random()) % 86400)) * 1000,
    CASE WHEN x % 3 = 2 THEN '/v1/messages' ELSE '/v1/chat/completions' END,
    CASE (x % 3)
        WHEN 0 THEN 'gpt-4o'
        WHEN 1 THEN 'gpt-4.1-mini'
        ELSE 'claude-sonnet-4-6'
    END,
    CASE WHEN x % 3 = 2 THEN 'anthropic' ELSE 'openai' END,
    'cache-key-' || (x % 200)
FROM cnt;

INSERT INTO response_logs (request_id, status_code, duration_ms, from_cache)
SELECT
    id,
    CASE
        WHEN abs(random()) % 23 = 0 THEN 429
        WHEN abs(random()) % 37 = 0 THEN 500
        WHEN abs(random()) % 41 = 0 THEN 499
        ELSE 200
    END,
    (abs(random()) % 2000) + 100,
    0
FROM request_logs WHERE id LIKE 'mock-req-%';

-- ~20% of successful requests are cache hits
UPDATE response_logs SET from_cache = 1
WHERE status_code = 200 AND abs(random()) % 5 = 0 AND request_id LIKE 'mock-req-%';

INSERT INTO request_bodies (request_id, content)
SELECT id,
    CASE WHEN path = '/v1/messages'
        THEN '{"model":"' || model || '","max_tokens":1024,"system":"You are a helpful assistant.","messages":[{"role":"user","content":"Mock question for ' || id || '"}]}'
        ELSE '{"model":"' || model || '","messages":[{"role":"system","content":"You are a helpful assistant."},{"role":"user","content":"Mock question for ' || id || '"}],"stream":false}'
    END
FROM request_logs WHERE id LIKE 'mock-req-%';

INSERT INTO response_bodies (request_id, content)
SELECT rl.id,
    CASE
        WHEN rs.status_code = 429 THEN '{"type":"error","error":{"type":"rate_limit_error","message":"Rate limit exceeded, please retry after 30s"}}'
        WHEN rs.status_code = 500 THEN '{"type":"error","error":{"type":"api_error","message":"Internal server error"}}'
        WHEN rs.status_code = 499 THEN ''
        WHEN rl.path = '/v1/messages' THEN
            '{"id":"msg_' || lower(hex(randomblob(8))) || '","type":"message","role":"assistant","model":"' || rl.model || '","content":[{"type":"text","text":"Mock response for ' || rl.id || '"}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":50}}'
        ELSE
            '{"id":"chatcmpl-' || lower(hex(randomblob(8))) || '","object":"chat.completion","model":"' || rl.model || '","choices":[{"index":0,"message":{"role":"assistant","content":"Mock response for ' || rl.id || '"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}'
    END
FROM request_logs rl JOIN response_logs rs ON rs.request_id = rl.id
WHERE rl.id LIKE 'mock-req-%';

INSERT INTO usage_logs (request_id, prompt_tokens, completion_tokens, total_tokens, cached_tokens)
SELECT rl.id,
    (abs(random()) % 1500) + 50,
    CASE WHEN rs.status_code = 200 THEN (abs(random()) % 1000) + 20 ELSE 0 END,
    0,
    CASE WHEN rs.from_cache = 1 THEN (abs(random()) % 200) ELSE 0 END
FROM request_logs rl JOIN response_logs rs ON rs.request_id = rl.id
WHERE rl.id LIKE 'mock-req-%';

UPDATE usage_logs SET total_tokens = prompt_tokens + completion_tokens
WHERE request_id LIKE 'mock-req-%';

-- Single-turn session index rows for bulk data (hidden by the default
-- "Multi-turn only" filter; keeps the startup backfill fast).
INSERT INTO session_turns (request_id, session_id, created_at, title, last_input_preview, messages_count, has_error)
SELECT rl.id,
    'mock-single-' || rl.id,
    rl.created_at,
    'Mock question for ' || rl.id,
    'Mock question for ' || rl.id,
    1,
    CASE WHEN rs.status_code >= 400 THEN 1 ELSE 0 END
FROM request_logs rl JOIN response_logs rs ON rs.request_id = rl.id
WHERE rl.id LIKE 'mock-req-%';

-- ============================================================
-- 3. Crafted coding-agent sessions (A / B / C)
--    session_turns rows are intentionally left to the gateway's
--    startup backfill so hashes and grouping use the real indexer.
-- ============================================================

CREATE TEMP TABLE msess (sess TEXT PRIMARY KEY, system TEXT, model TEXT, provider TEXT, path TEXT, base_ms INTEGER, gap_ms INTEGER);
CREATE TEMP TABLE mmsg (sess TEXT, turn INTEGER, seq INTEGER, role TEXT, body TEXT);
CREATE TEMP TABLE mrep (sess TEXT, turn INTEGER, status INTEGER, pt INTEGER, ct INTEGER, cached INTEGER, dur INTEGER, think TEXT, model TEXT, provider TEXT);

INSERT INTO msess VALUES
    ('A', 'You are a senior Go engineer working on the menshen gateway.',
     'gpt-4o', 'openai', '/v1/chat/completions',
     (unixepoch('now') - 3 * 3600) * 1000, 180000),
    ('B', 'You are a Go engineer debugging flaky tests in the menshen gateway.',
     'claude-sonnet-4-6', 'anthropic', '/v1/messages',
     (unixepoch('now') - 6 * 3600) * 1000, 120000),
    ('C', 'You are a Go engineer adding pagination to the menshen logs API.',
     'gpt-4o', 'openai', '/v1/chat/completions',
     (unixepoch('now') - 3600) * 1000, 240000);

-- Session A: refactor with tool calls (OpenAI format)
INSERT INTO mmsg VALUES
    ('A', 1, 0, 'user', '{"role":"user","content":"Refactor the auth middleware to support token rotation without dropping active requests."}'),
    ('A', 1, 1, 'assistant', '{"role":"assistant","content":null,"tool_calls":[{"id":"call_a1","type":"function","function":{"name":"Read","arguments":"{\"file_path\":\"internal/auth/middleware.go\"}"}}]}'),
    ('A', 2, 0, 'tool', '{"role":"tool","tool_call_id":"call_a1","content":"package auth\n\nfunc Middleware(next http.Handler) http.Handler { ... } // 120 lines"}'),
    ('A', 2, 1, 'assistant', '{"role":"assistant","content":null,"tool_calls":[{"id":"call_a2","type":"function","function":{"name":"Edit","arguments":"{\"file_path\":\"internal/auth/middleware.go\",\"old_string\":\"token string\",\"new_string\":\"token atomic.Pointer[string]\"}"}}]}'),
    ('A', 3, 0, 'tool', '{"role":"tool","tool_call_id":"call_a2","content":"The file has been updated successfully."}'),
    ('A', 3, 1, 'assistant', '{"role":"assistant","content":"Done. The middleware now reads the active token from an atomic pointer, so rotation swaps credentials without dropping in-flight requests."}'),
    ('A', 4, 0, 'user', '{"role":"user","content":"Add unit tests for the rotation path."}'),
    ('A', 4, 1, 'assistant', '{"role":"assistant","content":null,"tool_calls":[{"id":"call_a4","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"go test ./internal/ -run TestTokenRotation -race\"}"}}]}'),
    ('A', 5, 0, 'tool', '{"role":"tool","tool_call_id":"call_a4","content":"ok  \tgithub.com/jiacai2050/menshen/internal\t0.42s"}'),
    ('A', 5, 1, 'assistant', '{"role":"assistant","content":"All tests pass, including the new rotation-during-flight case."}'),
    ('A', 6, 0, 'user', '{"role":"user","content":"Summarize the changes for the PR description."}'),
    ('A', 6, 1, 'assistant', '{"role":"assistant","content":"## Summary\n- Atomic token pointer for zero-downtime rotation\n- Rotation tests covering in-flight requests\n- No API surface changes"}');

INSERT INTO mrep (sess, turn, status, pt, ct, cached, dur) VALUES
    ('A', 1, 200, 850, 120, 0, 1400),
    ('A', 2, 200, 1400, 260, 0, 2600),
    ('A', 3, 200, 1900, 90, 1200, 900),
    ('A', 4, 200, 2300, 80, 1800, 1100),
    ('A', 5, 200, 2600, 60, 2200, 700),
    ('A', 6, 200, 3000, 150, 2600, 1200);

-- Session B: Anthropic format, thinking + 429 retry + compaction.
-- Turn 3 is an exact retry of turn 2 (no new input fragments).
-- Turn 4 request body is built separately (compacted history).
INSERT INTO mmsg VALUES
    ('B', 1, 0, 'user', '{"role":"user","content":"The cache test fails intermittently in CI. Can you find the race?"}'),
    ('B', 1, 1, 'assistant', '{"role":"assistant","content":[{"type":"text","text":"The race is in the test itself: parallel subtests share one Storage. Isolating each subtest with its own temp database should fix it."}]}'),
    ('B', 2, 0, 'user', '{"role":"user","content":"Apply the fix and run the cache tests."}'),
    ('B', 3, 1, 'assistant', '{"role":"assistant","content":[{"type":"text","text":"Fixed. Each subtest now opens its own temp database, and the suite passes with -race."}]}'),
    ('B', 4, 0, 'user', '{"role":"user","content":"Great. Open a PR with the change."}'),
    ('B', 4, 1, 'assistant', '{"role":"assistant","content":[{"type":"text","text":"PR opened: fix(cache): isolate subtest databases (#142)."}]}');

INSERT INTO mrep (sess, turn, status, pt, ct, cached, dur, think) VALUES
    ('B', 1, 200, 1200, 150, 0, 2100, 'CI runs the subtests in parallel; they share one Storage and assert on shared counters, so this is a test race, not a WAL issue.'),
    ('B', 2, 429, 1800, 0, 0, 300, NULL),
    ('B', 3, 200, 1800, 120, 1200, 1900, NULL),
    ('B', 4, 200, 900, 80, 600, 1500, NULL);

-- Session C: provider/model switch mid-session (turns 3-4 on openrouter)
INSERT INTO mmsg VALUES
    ('C', 1, 0, 'user', '{"role":"user","content":"Add limit/offset pagination to /__report/logs."}'),
    ('C', 1, 1, 'assistant', '{"role":"assistant","content":"I will add limit and offset query parameters with a total count, backed by a COUNT(*) query."}'),
    ('C', 2, 0, 'user', '{"role":"user","content":"What should the default page size be?"}'),
    ('C', 2, 1, 'assistant', '{"role":"assistant","content":"Default 100, capped at 1000, matching the sessions endpoint conventions."}'),
    ('C', 3, 0, 'user', '{"role":"user","content":"Implement it and update the dashboard."}'),
    ('C', 3, 1, 'assistant', '{"role":"assistant","content":"Done. The handler parses limit/offset, and the logs page now loads 100 rows at a time with a Load more button."}'),
    ('C', 4, 0, 'user', '{"role":"user","content":"Nice. Add a test for the offset boundary."}'),
    ('C', 4, 1, 'assistant', '{"role":"assistant","content":"Added TestRequestLogsPagination covering offset=total and empty pages."}');

INSERT INTO mrep (sess, turn, status, pt, ct, cached, dur, model, provider) VALUES
    ('C', 1, 200, 600, 90, 0, 1000, NULL, NULL),
    ('C', 2, 200, 1100, 70, 0, 800, NULL, NULL),
    ('C', 3, 200, 1600, 140, 900, 1300, 'gpt-4.1-mini', 'openrouter'),
    ('C', 4, 200, 2100, 110, 1400, 1000, 'gpt-4.1-mini', 'openrouter');

-- 3.1 Request metadata
INSERT INTO request_logs (id, created_at, path, model, provider, cache_key)
SELECT 'mock-' || s.sess || '-t' || r.turn,
       s.base_ms + (r.turn - 1) * s.gap_ms,
       s.path,
       COALESCE(r.model, s.model),
       COALESCE(r.provider, s.provider),
       NULL
FROM msess s JOIN mrep r ON r.sess = s.sess;

-- 3.2 Request bodies: cumulative history + this turn's new user/tool messages.
--     SQLite FROM-subqueries cannot correlate to outer columns, so build the
--     per-turn history with a recursive CTE over pre-aggregated fragments.
--     (B turn 4 is excluded here; its compacted body is built in 3.6)
CREATE TEMP TABLE mfrag AS
SELECT sess, turn,
       MAX(CASE WHEN role IN ('user', 'tool') THEN body END) AS input_msg,
       MAX(CASE WHEN role = 'assistant' THEN body END) AS assistant_msg
FROM mmsg GROUP BY sess, turn;

CREATE TEMP TABLE mhist (sess TEXT, turn INTEGER, hist TEXT);

INSERT INTO mhist
WITH RECURSIVE h(sess, turn, hist) AS (
    SELECT sess, 1, COALESCE(input_msg, '') FROM mfrag WHERE turn = 1
    UNION ALL
    SELECT f.sess, f.turn,
           h.hist ||
           CASE WHEN COALESCE(p.assistant_msg, '') = '' THEN '' ELSE ',' || p.assistant_msg END ||
           CASE WHEN COALESCE(f.input_msg, '') = '' THEN '' ELSE ',' || f.input_msg END
    FROM h
    JOIN mfrag f ON f.sess = h.sess AND f.turn = h.turn + 1
    LEFT JOIN mfrag p ON p.sess = h.sess AND p.turn = h.turn
)
SELECT sess, turn, hist FROM h;

INSERT INTO request_bodies (request_id, content)
SELECT 'mock-' || s.sess || '-t' || r.turn,
    CASE WHEN s.path = '/v1/messages'
        THEN '{"model":"' || COALESCE(r.model, s.model) || '","max_tokens":1024,"system":' || json_quote(s.system) || ',"messages":[' ||
             (SELECT hist FROM mhist hi WHERE hi.sess = s.sess AND hi.turn = r.turn) || ']}'
        ELSE '{"model":"' || COALESCE(r.model, s.model) || '","messages":[{"role":"system","content":' || json_quote(s.system) || '},' ||
             (SELECT hist FROM mhist hi WHERE hi.sess = s.sess AND hi.turn = r.turn) || '],"stream":false}'
    END
FROM msess s JOIN mrep r ON r.sess = s.sess
WHERE NOT (s.sess = 'B' AND r.turn = 4);

-- 3.3 Response metadata
INSERT INTO response_logs (request_id, status_code, duration_ms, from_cache)
SELECT 'mock-' || sess || '-t' || turn, status, dur, 0 FROM mrep;

-- 3.4 Response bodies (reconstructed from the assistant message fragments)
INSERT INTO response_bodies (request_id, content)
SELECT 'mock-' || s.sess || '-t' || r.turn,
    CASE
        WHEN r.status = 429 THEN
            CASE WHEN s.path = '/v1/messages'
                THEN '{"type":"error","error":{"type":"rate_limit_error","message":"Number of requests has exceeded the rate limit."}}'
                ELSE '{"error":{"message":"Rate limit reached for requests","type":"rate_limit_error"}}'
            END
        WHEN s.path = '/v1/messages' THEN
            '{"id":"msg_mock_' || s.sess || r.turn || '","type":"message","role":"assistant","model":"' || COALESCE(r.model, s.model) || '","content":' ||
            CASE WHEN r.think IS NOT NULL
                THEN '[{"type":"thinking","thinking":' || json_quote(r.think) || '},' || substr(json_extract(a.body, '$.content'), 2)
                ELSE json_extract(a.body, '$.content')
            END ||
            ',"stop_reason":"end_turn","usage":{"input_tokens":' || r.pt || ',"output_tokens":' || r.ct || '}}'
        ELSE
            '{"id":"chatcmpl-mock-' || s.sess || r.turn || '","object":"chat.completion","model":"' || COALESCE(r.model, s.model) || '","choices":[{"index":0,"message":' || a.body ||
            ',"finish_reason":' || CASE WHEN instr(a.body, 'tool_calls') > 0 THEN '"tool_calls"' ELSE '"stop"' END ||
            '}],"usage":{"prompt_tokens":' || r.pt || ',"completion_tokens":' || r.ct || ',"total_tokens":' || (r.pt + r.ct) || '}}'
    END
FROM msess s
JOIN mrep r ON r.sess = s.sess
LEFT JOIN mmsg a ON a.sess = s.sess AND a.turn = r.turn AND a.role = 'assistant';

-- 3.5 Usage
INSERT INTO usage_logs (request_id, prompt_tokens, completion_tokens, total_tokens, cached_tokens)
SELECT 'mock-' || sess || '-t' || turn, pt, ct, pt + ct, cached FROM mrep;

-- 3.6 Session B turn 4: compacted history.
-- Older turns are replaced by a summary, keeping the (user, assistant) pair
-- that the Tier-2 sliding-window matcher recognizes -> compacted = 1.
INSERT INTO request_bodies (request_id, content)
SELECT 'mock-B-t4',
    '{"model":"claude-sonnet-4-6","max_tokens":1024,"system":' || json_quote((SELECT system FROM msess WHERE sess = 'B')) || ',"messages":[' ||
    '{"role":"user","content":"[Context summary] Earlier we diagnosed a race in the cache test caused by a shared Storage across parallel subtests, and agreed to isolate each subtest with its own temp database."},' ||
    (SELECT body FROM mmsg WHERE sess = 'B' AND turn = 1 AND seq = 0) || ',' ||
    (SELECT body FROM mmsg WHERE sess = 'B' AND turn = 1 AND seq = 1) || ',' ||
    (SELECT body FROM mmsg WHERE sess = 'B' AND turn = 4 AND seq = 0) || ']}';

SELECT 'Mock data ready: ' || (SELECT COUNT(*) FROM request_logs) || ' requests, ' ||
       (SELECT COUNT(*) FROM session_turns) || ' pre-indexed turns. Restart menshen to backfill sessions A/B/C.' AS status;
