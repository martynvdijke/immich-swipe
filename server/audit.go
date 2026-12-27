package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ─── Audit log ─────────────────────────────────────────────────────────────
//
// audit_log is an append-only trail of account/auth events and mutating
// operations: who did what, to which record, from which IP, when and with what
// outcome. It is separate from operational logging and never stores secrets
// (passwords, session tokens, API keys, OAuth tokens, service-account JSON or
// raw request bodies).

// auditTimeFormat is a fixed-width UTC RFC3339 timestamp so that string
// ordering in SQLite matches chronological ordering.
const auditTimeFormat = "2006-01-02T15:04:05.000000000Z"

const auditSchema = `
CREATE TABLE IF NOT EXISTS audit_log (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at     TEXT NOT NULL,
	actor_type     TEXT NOT NULL DEFAULT '',
	actor_id       TEXT NOT NULL DEFAULT '',
	actor_username TEXT NOT NULL DEFAULT '',
	actor_name     TEXT NOT NULL DEFAULT '',
	actor_role     TEXT NOT NULL DEFAULT '',
	auth_method    TEXT NOT NULL DEFAULT '',
	ip             TEXT NOT NULL DEFAULT '',
	user_agent     TEXT NOT NULL DEFAULT '',
	action         TEXT NOT NULL,
	entity_type    TEXT NOT NULL DEFAULT '',
	entity_id      TEXT NOT NULL DEFAULT '',
	summary        TEXT NOT NULL DEFAULT '',
	metadata       TEXT NOT NULL DEFAULT '{}',
	outcome        TEXT NOT NULL DEFAULT '',
	http_status    INTEGER NOT NULL DEFAULT 0,
	method         TEXT NOT NULL DEFAULT '',
	path           TEXT NOT NULL DEFAULT ''
);`

var auditIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_audit_log_created_at ON audit_log (created_at);`,
	`CREATE INDEX IF NOT EXISTS idx_audit_log_actor_username ON audit_log (actor_username);`,
	`CREATE INDEX IF NOT EXISTS idx_audit_log_actor_id ON audit_log (actor_id);`,
	`CREATE INDEX IF NOT EXISTS idx_audit_log_action ON audit_log (action);`,
	`CREATE INDEX IF NOT EXISTS idx_audit_log_entity ON audit_log (entity_type, entity_id);`,
	`CREATE INDEX IF NOT EXISTS idx_audit_log_ip ON audit_log (ip);`,
}

func ensureAuditTable(db *sql.DB) {
	if db == nil {
		return
	}
	if _, err := db.Exec(auditSchema); err != nil {
		log.Printf("Warning: cannot migrate audit_log: %v", err)
		return
	}
	for _, stmt := range auditIndexes {
		if _, err := db.Exec(stmt); err != nil {
			log.Printf("Warning: cannot create audit_log index: %v", err)
		}
	}
}

// AuditEntry is one audit_log row as returned by the query API.
type AuditEntry struct {
	ID            int64           `json:"id"`
	CreatedAt     string          `json:"created_at"`
	ActorType     string          `json:"actor_type"`
	ActorID       string          `json:"actor_id"`
	ActorUsername string          `json:"actor_username"`
	ActorName     string          `json:"actor_name"`
	ActorRole     string          `json:"actor_role"`
	AuthMethod    string          `json:"auth_method"`
	IP            string          `json:"ip"`
	UserAgent     string          `json:"user_agent"`
	Action        string          `json:"action"`
	EntityType    string          `json:"entity_type"`
	EntityID      string          `json:"entity_id"`
	Summary       string          `json:"summary"`
	Metadata      json.RawMessage `json:"metadata"`
	Outcome       string          `json:"outcome"`
	HTTPStatus    int             `json:"http_status"`
	Method        string          `json:"method"`
	Path          string          `json:"path"`
}

// AuditFilter narrows audit_log queries. Empty fields are ignored.
type AuditFilter struct {
	Actor      string
	Action     string
	EntityType string
	EntityID   string
	IP         string
	Outcome    string
	From       *time.Time
	To         *time.Time
	Limit      int
	Offset     int
}

// AuditStore persists audit rows to SQLite when a database handle is
// configured, and falls back to an in-memory append-only list otherwise (the
// same degradation model as sessions/accounts).
type AuditStore struct {
	db *sql.DB

	mu      sync.Mutex
	mem     []AuditEntry
	memNext int64
}

func NewAuditStore(db *sql.DB) *AuditStore {
	return &AuditStore{db: db, mem: make([]AuditEntry, 0)}
}

func (a *AuditStore) Append(e AuditEntry) (int64, error) {
	if e.CreatedAt == "" {
		e.CreatedAt = time.Now().UTC().Format(auditTimeFormat)
	}
	if len(e.Metadata) == 0 || !json.Valid(e.Metadata) {
		e.Metadata = json.RawMessage(`{}`)
	}
	if a.db == nil {
		return a.appendMemory(e), nil
	}
	res, err := a.db.Exec(`INSERT INTO audit_log (
		created_at, actor_type, actor_id, actor_username, actor_name, actor_role,
		auth_method, ip, user_agent, action, entity_type, entity_id, summary,
		metadata, outcome, http_status, method, path
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.CreatedAt, e.ActorType, e.ActorID, e.ActorUsername, e.ActorName, e.ActorRole,
		e.AuthMethod, e.IP, e.UserAgent, e.Action, e.EntityType, e.EntityID, e.Summary,
		string(e.Metadata), e.Outcome, e.HTTPStatus, e.Method, e.Path)
	if err != nil {
		// Never lose the audit row silently on a database error: keep it in
		// memory for this process instead and report the failure to logs.
		a.appendMemory(e)
		return 0, err
	}
	id, _ := res.LastInsertId()
	return id, nil
}

func (a *AuditStore) appendMemory(e AuditEntry) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.memNext++
	e.ID = a.memNext
	a.mem = append(a.mem, e)
	return e.ID
}

func (a *AuditStore) Query(f AuditFilter) ([]AuditEntry, int, error) {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 200 {
		f.Limit = 200
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	if a.db == nil {
		return a.queryMemory(f), len(a.queryMemory(f)), nil
	}

	var where []string
	var args []any
	if v := strings.TrimSpace(f.Actor); v != "" {
		where = append(where, `(actor_username LIKE ? OR actor_name LIKE ? OR actor_id LIKE ?)`)
		like := "%" + v + "%"
		args = append(args, like, like, like)
	}
	if v := strings.TrimSpace(f.Action); v != "" {
		where = append(where, `action = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.EntityType); v != "" {
		where = append(where, `entity_type = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.EntityID); v != "" {
		where = append(where, `entity_id = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.IP); v != "" {
		where = append(where, `ip = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Outcome); v != "" {
		where = append(where, `outcome = ?`)
		args = append(args, v)
	}
	if f.From != nil {
		where = append(where, `created_at >= ?`)
		args = append(args, f.From.UTC().Format(auditTimeFormat))
	}
	if f.To != nil {
		where = append(where, `created_at <= ?`)
		args = append(args, f.To.UTC().Format(auditTimeFormat))
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM audit_log`+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	queryArgs := append(append([]any{}, args...), f.Limit, f.Offset)
	rows, err := a.db.Query(`SELECT id, created_at, actor_type, actor_id, actor_username, actor_name,
		actor_role, auth_method, ip, user_agent, action, entity_type, entity_id, summary,
		metadata, outcome, http_status, method, path
		FROM audit_log`+clause+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	entries := make([]AuditEntry, 0)
	for rows.Next() {
		var e AuditEntry
		var meta string
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.ActorType, &e.ActorID, &e.ActorUsername, &e.ActorName,
			&e.ActorRole, &e.AuthMethod, &e.IP, &e.UserAgent, &e.Action, &e.EntityType, &e.EntityID, &e.Summary,
			&meta, &e.Outcome, &e.HTTPStatus, &e.Method, &e.Path); err != nil {
			return nil, 0, err
		}
		e.Metadata = json.RawMessage(meta)
		if !json.Valid(e.Metadata) {
			e.Metadata = json.RawMessage(`{}`)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return entries, total, nil
}

func (a *AuditStore) queryMemory(f AuditFilter) []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]AuditEntry, 0)
	actor := strings.ToLower(strings.TrimSpace(f.Actor))
	for i := len(a.mem) - 1; i >= 0; i-- {
		e := a.mem[i]
		if actor != "" {
			if !strings.Contains(strings.ToLower(e.ActorUsername), actor) &&
				!strings.Contains(strings.ToLower(e.ActorName), actor) &&
				!strings.Contains(strings.ToLower(e.ActorID), actor) {
				continue
			}
		}
		if f.Action != "" && e.Action != f.Action {
			continue
		}
		if f.EntityType != "" && e.EntityType != f.EntityType {
			continue
		}
		if f.EntityID != "" && e.EntityID != f.EntityID {
			continue
		}
		if f.IP != "" && e.IP != f.IP {
			continue
		}
		if f.Outcome != "" && e.Outcome != f.Outcome {
			continue
		}
		if f.From != nil && e.CreatedAt < f.From.UTC().Format(auditTimeFormat) {
			continue
		}
		if f.To != nil && e.CreatedAt > f.To.UTC().Format(auditTimeFormat) {
			continue
		}
		out = append(out, e)
	}
	// Already newest-first. Apply pagination.
	if f.Offset >= len(out) {
		return []AuditEntry{}
	}
	out = out[f.Offset:]
	if f.Limit > 0 && f.Limit < len(out) {
		out = out[:f.Limit]
	}
	return out
}

// ─── Request-scoped audit context ──────────────────────────────────────────

type auditRequestState struct {
	mu       sync.Mutex
	recorded bool
}

func (s *auditRequestState) markRecorded() {
	s.mu.Lock()
	s.recorded = true
	s.mu.Unlock()
}

func (s *auditRequestState) isRecorded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recorded
}

type auditStateKey struct{}
type auditWriterKey struct{}

// markRequestAudited suppresses the generic fallback for a request whose
// handler recorded (or deliberately chose not to record) its own audit rows.
func markRequestAudited(r *http.Request) {
	if st := auditStateFromContext(r.Context()); st != nil {
		st.markRecorded()
	}
}

func auditStateFromContext(ctx context.Context) *auditRequestState {
	st, _ := ctx.Value(auditStateKey{}).(*auditRequestState)
	return st
}

func auditWriterFromContext(ctx context.Context) *auditResponseWriter {
	w, _ := ctx.Value(auditWriterKey{}).(*auditResponseWriter)
	return w
}

// auditResponseWriter records the final status code for the fallback audit
// row while staying transparent to the rest of the server (including the
// reverse proxy and ResponseController, via Unwrap).
type auditResponseWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *auditResponseWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *auditResponseWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	return w.ResponseWriter.Write(b)
}

func (w *auditResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *auditResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *auditResponseWriter) statusCode() int {
	if w.wrote && w.status != 0 {
		return w.status
	}
	return http.StatusOK
}

// ─── Recording ─────────────────────────────────────────────────────────────

// auditRecord is the handler-facing input to recordAudit. Empty fields are
// filled from the request (session actor, IP, User-Agent, method/path, status,
// outcome, metadata).
type auditRecord struct {
	ActorType     string
	ActorID       string
	ActorUsername string
	ActorName     string
	ActorRole     string
	AuthMethod    string
	Action        string
	EntityType    string
	EntityID      string
	Summary       string
	Metadata      map[string]any
	Outcome       string
	HTTPStatus    int
}

func isAuditMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func auditOutcomeForStatus(code int) string {
	switch {
	case code >= 200 && code < 400:
		return "success"
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return "denied"
	default:
		return "failure"
	}
}

func sessionAuthMethod(session *Session) string {
	if session == nil {
		return "none"
	}
	if session.Mode == AuthModeAccessToken {
		return "oidc"
	}
	return "password"
}

// recordAudit writes one explicit audit row and marks the request as audited
// so the generic fallback does not log it a second time. Safe to call in a
// defer: by then the response status is known to the audit writer.
func (s *Server) recordAudit(r *http.Request, rec *auditRecord) {
	if s == nil || s.audit == nil || rec == nil || rec.Action == "" || r == nil {
		return
	}
	if st := auditStateFromContext(r.Context()); st != nil {
		st.markRecorded()
	}

	e := AuditEntry{
		CreatedAt:     time.Now().UTC().Format(auditTimeFormat),
		ActorType:     strings.TrimSpace(rec.ActorType),
		ActorID:       strings.TrimSpace(rec.ActorID),
		ActorUsername: strings.TrimSpace(rec.ActorUsername),
		ActorName:     strings.TrimSpace(rec.ActorName),
		ActorRole:     strings.TrimSpace(rec.ActorRole),
		AuthMethod:    strings.TrimSpace(rec.AuthMethod),
		IP:            clientIP(r),
		UserAgent:     truncateRunes(r.UserAgent(), 256),
		Action:        rec.Action,
		EntityType:    rec.EntityType,
		EntityID:      rec.EntityID,
		Summary:       rec.Summary,
		Outcome:       rec.Outcome,
		HTTPStatus:    rec.HTTPStatus,
		Method:        r.Method,
		Path:          r.URL.Path,
	}

	// Actor from the authenticated session unless the caller set one
	// explicitly (anonymous login attempts, device pairing, system/MCP).
	if e.ActorUsername == "" && e.ActorName == "" && e.ActorID == "" && e.ActorType == "" {
		if session := sessionFromContext(r.Context()); session != nil {
			e.ActorType = "user"
			e.ActorID = session.UserID
			e.ActorUsername = session.UserName
			e.ActorName = session.UserName
			e.AuthMethod = sessionAuthMethod(session)
		}
	}
	if e.ActorType == "" {
		if e.ActorUsername != "" || e.ActorName != "" {
			e.ActorType = "user"
		} else {
			e.ActorType = "anonymous"
		}
	}
	if e.AuthMethod == "" {
		e.AuthMethod = "none"
	}

	if e.HTTPStatus == 0 {
		if aw := auditWriterFromContext(r.Context()); aw != nil {
			e.HTTPStatus = aw.statusCode()
		} else {
			e.HTTPStatus = http.StatusOK
		}
	}
	if e.Outcome == "" {
		e.Outcome = auditOutcomeForStatus(e.HTTPStatus)
	}

	if e.Summary == "" {
		e.Summary = defaultAuditSummary(e)
	}
	meta := sanitizeAuditMetadata(rec.Metadata)
	if raw, err := json.Marshal(meta); err == nil && json.Valid(raw) {
		e.Metadata = raw
	} else {
		e.Metadata = json.RawMessage(`{}`)
	}

	if _, err := s.audit.Append(e); err != nil {
		log.Printf("Warning: cannot persist audit entry action=%q: %v", e.Action, err)
	}
}

func auditActorLabel(e AuditEntry) string {
	if e.ActorUsername != "" {
		return e.ActorUsername
	}
	if e.ActorName != "" {
		return e.ActorName
	}
	if e.ActorID != "" {
		return e.ActorID
	}
	if e.ActorType != "" && e.ActorType != "anonymous" {
		return e.ActorType
	}
	return "anonymous"
}

func defaultAuditSummary(e AuditEntry) string {
	actor := auditActorLabel(e)
	if e.EntityType != "" && e.EntityID != "" {
		return fmt.Sprintf("%s performed %s on %s %s", actor, e.Action, e.EntityType, e.EntityID)
	}
	return fmt.Sprintf("%s performed %s", actor, e.Action)
}

// sanitizeAuditMetadata returns a JSON-safe copy of the metadata with any
// secret-looking key redacted. Non-boolean values under sensitive keys are
// never persisted; scalars are length-bounded.
func sanitizeAuditMetadata(in map[string]any) map[string]any {
	if len(in) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if isSensitiveAuditKey(k) {
			// Booleans such as "password_changed" are safe state flags; any
			// other value under a secret-looking key is never persisted.
			if b, ok := v.(bool); ok {
				out[k] = b
			} else {
				out[k] = "[redacted]"
			}
			continue
		}
		out[k] = sanitizeCleanValue(v)
	}
	return out
}

func sanitizeCleanValue(v any) any {
	switch val := v.(type) {
	case nil, bool, float64, int, int64, json.Number:
		return val
	case string:
		return truncateRunes(val, 512)
	case []string:
		out := make([]string, 0, len(val))
		for _, s := range val {
			out = append(out, truncateRunes(s, 200))
		}
		return out
	case []any:
		if len(val) > 100 {
			val = val[:100]
		}
		out := make([]any, 0, len(val))
		for _, item := range val {
			switch t := item.(type) {
			case string:
				out = append(out, truncateRunes(t, 200))
			case bool, float64, int, int64:
				out = append(out, t)
			default:
				out = append(out, "[redacted]")
			}
		}
		return out
	case map[string]any:
		return sanitizeAuditMetadata(val)
	default:
		return fmt.Sprintf("%v", val)
	}
}

var auditSensitiveKeyParts = []string{
	"password", "passwd", "secret", "token", "apikey", "api_key",
	"authorization", "cookie", "private_key", "service_account",
	"credential", "session", "code",
}

func isSensitiveAuditKey(key string) bool {
	k := strings.ToLower(key)
	for _, part := range auditSensitiveKeyParts {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

// ─── Fallback action / route template ──────────────────────────────────────

// isAuditRouteID reports whether a path segment looks like a record id: all
// digits, a UUID, or a longer token mixing letters and digits (Immich asset /
// album ids).
func isAuditRouteID(seg string) bool {
	if seg == "" {
		return false
	}
	allDigits := true
	hasDigit := false
	for _, r := range seg {
		if r >= '0' && r <= '9' {
			hasDigit = true
			continue
		}
		allDigits = false
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-' || r == '_') {
			return false
		}
	}
	if allDigits {
		return true
	}
	if strings.Count(seg, "-") == 4 && len(seg) == 36 {
		return true
	}
	return hasDigit && len(seg) >= 6
}

func normalizeAuditRoute(path string) string {
	if path == "" {
		return "/"
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if p == "" {
			continue
		}
		if isAuditRouteID(p) {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

func fallbackAuditAction(r *http.Request) string {
	return "http." + strings.ToLower(r.Method) + "." + normalizeAuditRoute(r.URL.Path)
}

// ─── Admin query API ───────────────────────────────────────────────────────

func parseAuditTime(raw string, endOfDay bool) (*time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		u := t.UTC()
		return &u, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		u := t.UTC()
		return &u, true
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		u := t.UTC()
		if endOfDay {
			u = u.Add(24*time.Hour - time.Nanosecond)
		}
		return &u, true
	}
	return nil, false
}

// auditLogHandler serves GET /api/admin/audit, gated by authMiddleware like
// the other /api/admin/* endpoints. Newest entries first.
func (s *Server) auditLogHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	q := r.URL.Query()
	f := AuditFilter{
		Actor:      q.Get("actor"),
		Action:     q.Get("action"),
		EntityType: q.Get("entity_type"),
		EntityID:   q.Get("entity_id"),
		IP:         q.Get("ip"),
		Outcome:    q.Get("status"),
		Limit:      50,
	}
	if f.Outcome == "" {
		f.Outcome = q.Get("outcome")
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		f.Limit = n
	}
	if f.Limit > 200 {
		f.Limit = 200
	}
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "offset must be a non-negative integer"})
			return
		}
		f.Offset = n
	}
	from, ok := parseAuditTime(q.Get("from"), false)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "from must be RFC3339 or YYYY-MM-DD"})
		return
	}
	to, ok := parseAuditTime(q.Get("to"), true)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to must be RFC3339 or YYYY-MM-DD"})
		return
	}
	f.From = from
	f.To = to

	entries, total, err := s.audit.Query(f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot query audit log"})
		return
	}
	if entries == nil {
		entries = []AuditEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
		"total":   total,
		"limit":   f.Limit,
		"offset":  f.Offset,
	})
}
