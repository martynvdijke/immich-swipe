package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func newAuditTestServer(t *testing.T, extra ...func(*Config)) *Server {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{
		ServerURL:     "http://immich.example",
		SessionDBFile: filepath.Join(dir, "swipe.db"),
	}
	for _, fn := range extra {
		fn(&cfg)
	}
	return NewServer(cfg)
}

func auditDo(t *testing.T, srv *Server, method, path, body, bearer, remoteAddr, ua string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func auditEntries(t *testing.T, srv *Server, f AuditFilter) []AuditEntry {
	t.Helper()
	entries, _, err := srv.audit.Query(f)
	if err != nil {
		t.Fatalf("audit query failed: %v", err)
	}
	return entries
}

func TestAuditSchemaAndIdempotentMigration(t *testing.T) {
	srv := newAuditTestServer(t)
	db := srv.session.db
	if db == nil {
		t.Fatal("expected sqlite database")
	}
	// ensureAuditTable is idempotent and safe to call twice.
	ensureAuditTable(db)
	ensureAuditTable(nil)

	var name string
	if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='audit_log'`).Scan(&name); err != nil {
		t.Fatalf("audit_log table missing: %v", err)
	}
	for _, idx := range []string{
		"idx_audit_log_created_at",
		"idx_audit_log_actor_username",
		"idx_audit_log_actor_id",
		"idx_audit_log_action",
		"idx_audit_log_entity",
		"idx_audit_log_ip",
	} {
		var got string
		if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&got); err != nil {
			t.Fatalf("expected index %s: %v", idx, err)
		}
	}

	// In-memory fallback (no database configured) still records and queries.
	mem := NewServer(Config{ServerURL: "http://immich.example"})
	if mem.audit == nil {
		t.Fatal("expected audit store even without a database")
	}
	mem.recordAudit(httptest.NewRequest(http.MethodPost, "/api/x", nil), &auditRecord{Action: "auth.logout", ActorUsername: "alice"})
	entries := auditEntries(t, mem, AuditFilter{Action: "auth.logout"})
	if len(entries) != 1 || entries[0].ActorUsername != "alice" {
		t.Fatalf("in-memory audit fallback failed: %+v", entries)
	}
}

func TestAuditLoginSuccessAndFailure(t *testing.T) {
	srv := newAuditTestServer(t)
	srv.accounts.SetPassword(srv.config.ServerURL, "Alice", "key-alice", "secret123")

	rr := auditDo(t, srv, http.MethodPost, "/api/auth/login",
		`{"userName":"Alice","password":"secret123"}`, "", "203.0.113.7:5678", "audit-test/1.0")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}

	rr = auditDo(t, srv, http.MethodPost, "/api/auth/login",
		`{"userName":"Alice","password":"wrong-password"}`, "", "203.0.113.8:1111", "audit-test/2.0")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}

	success := auditEntries(t, srv, AuditFilter{Action: "auth.login.success"})
	if len(success) != 1 {
		t.Fatalf("expected exactly one login success row (no fallback duplicate), got %d: %+v", len(success), success)
	}
	e := success[0]
	if e.ActorUsername != "Alice" || e.ActorType != "user" || e.AuthMethod != "password" {
		t.Fatalf("unexpected actor fields: %+v", e)
	}
	if e.IP != "203.0.113.7" || e.UserAgent != "audit-test/1.0" {
		t.Fatalf("expected IP and UA snapshot, got ip=%q ua=%q", e.IP, e.UserAgent)
	}
	if e.Outcome != "success" || e.HTTPStatus != http.StatusOK || e.EntityType != "user" || e.EntityID != "Alice" {
		t.Fatalf("unexpected outcome/entity: %+v", e)
	}
	if strings.Contains(e.Summary, "secret123") || strings.Contains(string(e.Metadata), "secret123") {
		t.Fatalf("password leaked into audit: %+v", e)
	}

	failures := auditEntries(t, srv, AuditFilter{Action: "auth.login.failure"})
	if len(failures) != 1 {
		t.Fatalf("expected exactly one login failure row, got %d: %+v", len(failures), failures)
	}
	f := failures[0]
	if f.ActorUsername != "Alice" || f.ActorType != "anonymous" || f.Outcome != "failure" || f.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("unexpected failure row: %+v", f)
	}
	if f.IP != "203.0.113.8" || f.UserAgent != "audit-test/2.0" {
		t.Fatalf("expected failure IP/UA, got ip=%q ua=%q", f.IP, f.UserAgent)
	}
	if !strings.Contains(string(f.Metadata), "invalid_password") {
		t.Fatalf("expected metadata reason, got %s", f.Metadata)
	}
	if strings.Contains(string(f.Metadata), "wrong-password") || strings.Contains(f.Summary, "wrong-password") {
		t.Fatalf("attempted password leaked into audit: %+v", f)
	}

	// Two requests -> exactly two rows: explicit records suppress the fallback.
	all := auditEntries(t, srv, AuditFilter{})
	if len(all) != 2 {
		t.Fatalf("expected 2 audit rows total, got %d: %+v", len(all), all)
	}
}

func TestAuditLogoutAndAccountPasswordChange(t *testing.T) {
	srv := newAuditTestServer(t)
	srv.accounts.SetPassword(srv.config.ServerURL, "Alice", "key-alice", "secret123")

	login := auditDo(t, srv, http.MethodPost, "/api/auth/login",
		`{"userName":"Alice","password":"secret123"}`, "", "198.51.100.10:4000", "ua-login")
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body.String())
	}
	var resp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &resp); err != nil || resp.Token == "" {
		t.Fatalf("no session token: %v %s", err, login.Body.String())
	}
	token := resp.Token

	// Password change with the wrong current password is recorded as a failure.
	rr := auditDo(t, srv, http.MethodPost, "/api/auth/account",
		`{"currentPassword":"nope","password":"newpassword1"}`, token, "198.51.100.11:4000", "ua-pw")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
	rr = auditDo(t, srv, http.MethodPost, "/api/auth/account",
		`{"currentPassword":"secret123","password":"newpassword1"}`, token, "198.51.100.11:4000", "ua-pw")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	rows := auditEntries(t, srv, AuditFilter{Action: "account.password.change"})
	if len(rows) != 2 {
		t.Fatalf("expected 2 password change rows, got %d", len(rows))
	}
	okRow := rows[0]
	if okRow.Outcome != "success" || okRow.ActorUsername != "Alice" || okRow.ActorType != "user" {
		t.Fatalf("unexpected success row: %+v", okRow)
	}
	if okRow.EntityType != "user" || okRow.EntityID != "Alice" || okRow.IP != "198.51.100.11" || okRow.UserAgent != "ua-pw" {
		t.Fatalf("unexpected entity/ip: %+v", okRow)
	}
	for _, r := range rows {
		blob := string(r.Metadata) + r.Summary
		for _, secret := range []string{"secret123", "newpassword1", "nope"} {
			if strings.Contains(blob, secret) {
				t.Fatalf("password %q leaked into audit row: %s", secret, blob)
			}
		}
	}
	if rows[1].Outcome != "denied" || rows[1].HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("expected failure row for wrong current password: %+v", rows[1])
	}

	// Logout records the actor before the session is deleted.
	rr = auditDo(t, srv, http.MethodPost, "/api/auth/logout", "", token, "198.51.100.12:4000", "ua-out")
	if rr.Code != http.StatusOK {
		t.Fatalf("logout failed: %d", rr.Code)
	}
	logout := auditEntries(t, srv, AuditFilter{Action: "auth.logout"})
	if len(logout) != 1 || logout[0].ActorUsername != "Alice" || logout[0].IP != "198.51.100.12" || logout[0].Outcome != "success" {
		t.Fatalf("unexpected logout row: %+v", logout)
	}
}

func TestAuditProxyMutationEvents(t *testing.T) {
	upstream, _, _ := newUpstream(http.StatusOK)
	defer upstream.Close()

	srv := newAuditTestServer(t, func(c *Config) { c.ServerURL = upstream.URL })
	token := srv.session.CreateAPIKey("Alice", "key", upstream.URL)

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantAction string
		wantType   string
		wantID     string
		wantMeta   []string
	}{
		{"trash", http.MethodDelete, "/api/assets", `{"ids":["assetA","assetB"],"force":false}`, "asset.trash", "asset", "", []string{"assetA", "assetB", `"count":2`}},
		{"restore", http.MethodPost, "/api/trash/restore/assets", `{"ids":["assetC"]}`, "asset.restore", "asset", "assetC", []string{"assetC"}},
		{"album add", http.MethodPut, "/api/albums/album42/assets", `{"ids":["assetD","assetE"]}`, "album.asset.add", "album", "album42", []string{"album42", "assetD"}},
		{"favorite", http.MethodPut, "/api/assets/assetF", `{"isFavorite":true}`, "asset.update", "asset", "assetF", []string{`"is_favorite":true`}},
	}
	for i, tc := range cases {
		name := tc.name
		if name == "" {
			name = tc.path
		}
		t.Run(name, func(t *testing.T) {
			rr := auditDo(t, srv, tc.method, tc.path, tc.body, token, "198.51.100.20:5000", "ua-proxy")
			if rr.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
			}
			rows := auditEntries(t, srv, AuditFilter{Action: tc.wantAction})
			if len(rows) != 1 {
				t.Fatalf("expected exactly one %s row, got %d: %+v", tc.wantAction, len(rows), rows)
			}
			e := rows[0]
			if e.ActorUsername != "Alice" || e.ActorType != "user" || e.AuthMethod != "password" {
				t.Fatalf("unexpected actor: %+v", e)
			}
			if e.IP != "198.51.100.20" || e.UserAgent != "ua-proxy" {
				t.Fatalf("expected IP/UA, got %q/%q", e.IP, e.UserAgent)
			}
			if e.EntityType != tc.wantType || e.EntityID != tc.wantID {
				t.Fatalf("expected entity %s/%s, got %s/%s", tc.wantType, tc.wantID, e.EntityType, e.EntityID)
			}
			if e.Outcome != "success" || e.HTTPStatus != http.StatusOK {
				t.Fatalf("unexpected outcome/status: %+v", e)
			}
			if !strings.Contains(e.Summary, "Alice") {
				t.Fatalf("expected summary naming actor, got %q", e.Summary)
			}
			for _, want := range tc.wantMeta {
				if !strings.Contains(string(e.Metadata), want) {
					t.Fatalf("metadata %s missing %q", e.Metadata, want)
				}
			}
			_ = i
		})
	}

	// An upstream failure is recorded as failure, still with entity detail.
	failing, _, _ := newUpstream(http.StatusInternalServerError)
	defer failing.Close()
	srvFail := newAuditTestServer(t, func(c *Config) { c.ServerURL = failing.URL })
	tokenFail := srvFail.session.CreateAPIKey("Bob", "key", failing.URL)
	rr := auditDo(t, srvFail, http.MethodDelete, "/api/assets", `{"ids":["assetX"]}`, tokenFail, "198.51.100.21:5000", "ua-proxy")
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rr.Code)
	}
	rows := auditEntries(t, srvFail, AuditFilter{Action: "asset.trash"})
	if len(rows) != 1 || rows[0].Outcome != "failure" || rows[0].HTTPStatus != http.StatusInternalServerError || rows[0].EntityID != "assetX" {
		t.Fatalf("unexpected failed proxy audit row: %+v", rows)
	}
}

func TestAuditFallbackGenericMutation(t *testing.T) {
	srv := newAuditTestServer(t)

	// Unauthenticated mutating request on a route without explicit audit gets
	// the generic fallback row, including the denial.
	rr := auditDo(t, srv, http.MethodPost, "/api/mcp", `{}`, "", "203.0.113.50:9999", "ua-mcp")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
	rows := auditEntries(t, srv, AuditFilter{Action: "http.post./api/mcp"})
	if len(rows) != 1 {
		t.Fatalf("expected 1 fallback row, got %d: %+v", len(rows), rows)
	}
	e := rows[0]
	if e.ActorType != "api_token" || e.ActorName != "mcp" || e.AuthMethod != "api_token" {
		t.Fatalf("unexpected MCP actor: %+v", e)
	}
	if e.Outcome != "denied" || e.HTTPStatus != http.StatusUnauthorized || e.IP != "203.0.113.50" {
		t.Fatalf("unexpected fallback outcome/IP: %+v", e)
	}

	// Route ids are templated in the generic action.
	rr = auditDo(t, srv, http.MethodPost, "/api/unknown/abc123def456", `{}`, "", "203.0.113.51:9999", "ua-x")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
	rows = auditEntries(t, srv, AuditFilter{Action: "http.post./api/unknown/:id"})
	if len(rows) != 1 || rows[0].Outcome != "denied" || rows[0].EntityID != "/api/unknown/:id" {
		t.Fatalf("unexpected templated fallback row: %+v", rows)
	}

	// GET requests are not audit events by themselves.
	auditDo(t, srv, http.MethodGet, "/api/health", "", "", "203.0.113.52:1", "ua-get")
	if n := len(auditEntries(t, srv, AuditFilter{})); n != 2 {
		t.Fatalf("expected GET not to be audited, total rows=%d", n)
	}
}

func TestAuditQueryAPIAuthAndFilters(t *testing.T) {
	srv := newAuditTestServer(t)
	token := srv.session.CreateAPIKey("Admin", "key", srv.config.ServerURL)

	seed := []AuditEntry{
		{CreatedAt: "2026-01-01T10:00:00.000000000Z", ActorType: "user", ActorUsername: "alice", AuthMethod: "password", IP: "10.0.0.1", Action: "order.create", EntityType: "order", EntityID: "12", Outcome: "success", HTTPStatus: 200, Metadata: json.RawMessage(`{"count":2}`)},
		{CreatedAt: "2026-01-02T10:00:00.000000000Z", ActorType: "user", ActorUsername: "bob", AuthMethod: "password", IP: "10.0.0.2", Action: "order.create", EntityType: "order", EntityID: "13", Outcome: "success", HTTPStatus: 200, Metadata: json.RawMessage(`{"count":1}`)},
		{CreatedAt: "2026-01-03T10:00:00.000000000Z", ActorType: "anonymous", ActorUsername: "alice", AuthMethod: "password", IP: "10.0.0.3", Action: "auth.login.failure", EntityType: "user", EntityID: "alice", Outcome: "failure", HTTPStatus: 401, Metadata: json.RawMessage(`{"reason":"invalid_password"}`)},
		{CreatedAt: "2026-01-04T10:00:00.000000000Z", ActorType: "user", ActorUsername: "carol", AuthMethod: "oidc", IP: "10.0.0.4", Action: "asset.trash", EntityType: "asset", EntityID: "assetZ", Outcome: "success", HTTPStatus: 200, Metadata: json.RawMessage(`{"count":1}`)},
	}
	for _, e := range seed {
		if _, err := srv.audit.Append(e); err != nil {
			t.Fatalf("seed append failed: %v", err)
		}
	}

	// Unauthenticated requests are rejected and not leaked.
	rr := auditDo(t, srv, http.MethodGet, "/api/admin/audit", "", "", "", "")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without session, got %d", rr.Code)
	}
	rr = auditDo(t, srv, http.MethodGet, "/api/admin/audit", "", "bogus-token", "", "")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with bogus token, got %d", rr.Code)
	}

	type auditResponse struct {
		Entries []AuditEntry `json:"entries"`
		Total   int          `json:"total"`
		Limit   int          `json:"limit"`
		Offset  int          `json:"offset"`
	}
	get := func(query string) (*httptest.ResponseRecorder, auditResponse) {
		t.Helper()
		rr := auditDo(t, srv, http.MethodGet, "/api/admin/audit"+query, "", token, "", "")
		var resp auditResponse
		if rr.Code == http.StatusOK {
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode audit response: %v body=%s", err, rr.Body.String())
			}
		}
		return rr, resp
	}

	// Newest first, default page.
	rr, resp := get("")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	if resp.Total != 4 || len(resp.Entries) != 4 {
		t.Fatalf("expected 4 entries, got total=%d len=%d", resp.Total, len(resp.Entries))
	}
	if resp.Entries[0].Action != "asset.trash" || resp.Entries[3].Action != "order.create" {
		t.Fatalf("expected newest-first ordering, got first=%s last=%s", resp.Entries[0].Action, resp.Entries[3].Action)
	}
	if len(resp.Entries[0].Metadata) == 0 || !json.Valid(resp.Entries[0].Metadata) {
		t.Fatalf("expected JSON metadata, got %s", resp.Entries[0].Metadata)
	}

	// Filters: actor, action, entity, ip, status, date range, pagination.
	if _, resp = get("?actor=alice"); resp.Total != 2 || len(resp.Entries) != 2 {
		t.Fatalf("actor filter failed: %+v", resp)
	}
	if _, resp = get("?action=order.create"); resp.Total != 2 || len(resp.Entries) != 2 {
		t.Fatalf("action filter failed: %+v", resp)
	}
	if _, resp = get("?entity_type=order&entity_id=13"); resp.Total != 1 || resp.Entries[0].ActorUsername != "bob" {
		t.Fatalf("entity filter failed: %+v", resp)
	}
	if _, resp = get("?ip=10.0.0.3"); resp.Total != 1 || resp.Entries[0].Action != "auth.login.failure" {
		t.Fatalf("ip filter failed: %+v", resp)
	}
	if _, resp = get("?status=failure"); resp.Total != 1 || resp.Entries[0].EntityID != "alice" {
		t.Fatalf("status filter failed: %+v", resp)
	}
	if _, resp = get("?from=2026-01-02&to=2026-01-03"); resp.Total != 2 {
		t.Fatalf("date filter failed: %+v", resp)
	}
	if _, resp = get("?from=2026-01-02T10:00:00Z"); resp.Total != 3 {
		t.Fatalf("RFC3339 from filter failed: %+v", resp)
	}
	if _, resp = get("?limit=2&offset=1"); resp.Total != 4 || len(resp.Entries) != 2 || resp.Entries[0].Action != "auth.login.failure" || resp.Limit != 2 || resp.Offset != 1 {
		t.Fatalf("pagination failed: %+v", resp)
	}

	// Invalid inputs and methods are rejected.
	if rr, _ = get("?limit=abc"); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad limit, got %d", rr.Code)
	}
	if rr, _ = get("?from=not-a-date"); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad from, got %d", rr.Code)
	}
	rr = auditDo(t, srv, http.MethodPost, "/api/admin/audit", `{}`, token, "", "")
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", rr.Code)
	}
}

func TestAuditRedaction(t *testing.T) {
	srv := newAuditTestServer(t)
	rec := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	rec.RemoteAddr = "203.0.113.99:1234"
	rec.Header.Set("User-Agent", "ua-redact")
	srv.recordAudit(rec, &auditRecord{
		Action:     "test.redaction",
		EntityType: "test",
		Metadata: map[string]any{
			"password":             "hunter2-secret",
			"new_password":         "correcthorsebattery",
			"api_key":              "immich-api-key-xyz",
			"session_token":        "swipe-session-token-abc",
			"authorization":        "Bearer topsecret",
			"cookie":               "swipe_session=abc",
			"service_account_json": `{"private_key":"` + "-----BEGIN PRIVATE" + " KEY-----" + `"}`,
			"oauth_access_token":   "oauth-access-123",
			"password_changed":     true,
			"safe_field":           "kept",
			"nested": map[string]any{
				"client_secret": "nested-secret",
				"note":          "nested-safe",
			},
		},
	})

	rows := auditEntries(t, srv, AuditFilter{Action: "test.redaction"})
	if len(rows) != 1 {
		t.Fatalf("expected one row, got %d", len(rows))
	}
	blob := string(rows[0].Metadata)
	for _, secret := range []string{
		"hunter2-secret", "correcthorsebattery", "immich-api-key-xyz", "swipe-session-token-abc",
		"topsecret", "swipe_session=abc", "BEGIN PRIVATE" + " KEY", "oauth-access-123", "nested-secret",
	} {
		if strings.Contains(blob, secret) {
			t.Fatalf("secret %q leaked into metadata: %s", secret, blob)
		}
	}
	var meta map[string]any
	if err := json.Unmarshal(rows[0].Metadata, &meta); err != nil {
		t.Fatalf("metadata is not valid JSON: %v", err)
	}
	if meta["password_changed"] != true || meta["safe_field"] != "kept" {
		t.Fatalf("safe fields lost: %v", meta)
	}
	if meta["password"] != "[redacted]" || meta["api_key"] != "[redacted]" {
		t.Fatalf("sensitive values not redacted: %v", meta)
	}
	nested, ok := meta["nested"].(map[string]any)
	if !ok || nested["note"] != "nested-safe" || nested["client_secret"] != "[redacted]" {
		t.Fatalf("nested metadata not scrubbed: %v", meta["nested"])
	}

	// API keys/tokens used in real flows never appear in stored rows.
	srv.accounts.SetPassword(srv.config.ServerURL, "Alice", "immich-key-abc123", "password-abc123")
	rr := auditDo(t, srv, http.MethodPost, "/api/auth/login", `{"userName":"Alice","password":"password-abc123"}`, "", "203.0.113.98:1", "ua")
	if rr.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rr.Code, rr.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &loginResp)
	stored := auditEntries(t, srv, AuditFilter{Action: "auth.login.success"})
	if len(stored) != 1 {
		t.Fatalf("expected login row, got %d", len(stored))
	}
	raw, _ := json.Marshal(stored[0])
	for _, secret := range []string{loginResp.Token, "password-abc123", "immich-key-abc123"} {
		if secret != "" && strings.Contains(string(raw), secret) {
			t.Fatalf("credential %q leaked into stored audit row: %s", secret, raw)
		}
	}

	// Long user agents are truncated.
	longUA := strings.Repeat("x", 1000)
	recLong := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	recLong.Header.Set("User-Agent", longUA)
	srv.recordAudit(recLong, &auditRecord{Action: "test.ua", Outcome: "success", HTTPStatus: 200})
	uaRows := auditEntries(t, srv, AuditFilter{Action: "test.ua"})
	if len(uaRows) != 1 || len(uaRows[0].UserAgent) != 256 {
		t.Fatalf("expected truncated user agent of 256 runes, got len=%d", len(uaRows[0].UserAgent))
	}
}
