package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func deviceStart(t *testing.T, srv *Server, deviceName string) map[string]interface{} {
	t.Helper()
	body := ""
	if deviceName != "" {
		raw, _ := json.Marshal(map[string]string{"device_name": deviceName})
		body = string(raw)
	}
	req := httptest.NewRequest(http.MethodPost, "/auth/device/start", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("start: expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("start: expected Cache-Control no-store, got %q", got)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("start: invalid JSON: %v", err)
	}
	return out
}

func devicePollRequest(srv *Server, deviceCode string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(map[string]string{"device_code": deviceCode})
	req := httptest.NewRequest(http.MethodPost, "/auth/device/poll", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func deviceGetPage(t *testing.T, srv *Server, target, sessionToken string) (*httptest.ResponseRecorder, string, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if sessionToken != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionToken})
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	csrf := ""
	for _, c := range rr.Result().Cookies() {
		if c.Name == csrfCookieName {
			csrf = c.Value
		}
	}
	if rr.Code == http.StatusOK {
		// The hidden form token must match the double-submit cookie.
		if csrf == "" || !strings.Contains(rr.Body.String(), `name="csrf" value="`+csrf+`"`) {
			t.Fatalf("page: missing matching hidden CSRF token (cookie=%q)", csrf)
		}
	}
	return rr, csrf, rr.Body.String()
}

func deviceFormPost(srv *Server, target, code, sessionToken, csrfToken string) *httptest.ResponseRecorder {
	form := url.Values{}
	form.Set("code", code)
	form.Set("csrf", csrfToken)
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if sessionToken != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionToken})
	}
	if csrfToken != "" {
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfToken})
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func TestNormalizeDeviceUserCode(t *testing.T) {
	valid := map[string]string{
		"K7M4QX":    "K7M4QX",
		"k7m4qx":    "K7M4QX",
		"K7M-4QX":   "K7M4QX",
		" K7M_4QX ": "K7M4QX",
		"K7M 4QX":   "K7M4QX",
	}
	for in, want := range valid {
		got, ok := normalizeDeviceUserCode(in)
		if !ok || got != want {
			t.Fatalf("normalize(%q) = %q, %v; want %q, true", in, got, ok, want)
		}
		if grouped := formatDeviceUserCode(got); grouped[:3] != want[:3] || grouped[3] != '-' || grouped[4:] != want[3:] {
			t.Fatalf("format(%q) = %q", got, grouped)
		}
	}
	invalid := []string{"", "K7M4Q", "K7M4QX1", "K7M4Q0", "K7M4QI", "K7M4QO", "K7M4Q!", "AB"}
	for _, in := range invalid {
		if got, ok := normalizeDeviceUserCode(in); ok {
			t.Fatalf("normalize(%q) accepted as %q", in, got)
		}
	}
}

func TestDeviceStartShape(t *testing.T) {
	srv := NewServer(Config{ServerURL: "http://immich.example"})
	out := deviceStart(t, srv, "Living Room TV")
	if out["device_name"] != nil {
		t.Fatalf("start must not echo device name")
	}
	userCode, _ := out["user_code"].(string)
	if len(userCode) != 6 {
		t.Fatalf("expected 6-char user_code, got %q", userCode)
	}
	for i := range userCode {
		if !strings.ContainsRune(deviceUserCodeAlphabet, rune(userCode[i])) {
			t.Fatalf("user_code %q contains invalid character %q", userCode, userCode[i])
		}
	}
	deviceCode, _ := out["device_code"].(string)
	if len(deviceCode) != 43 {
		t.Fatalf("expected 43-char base64url device_code, got len=%d", len(deviceCode))
	}
	verification, _ := out["verification_uri"].(string)
	if !strings.HasSuffix(verification, "/auth/device") {
		t.Fatalf("unexpected verification_uri %q", verification)
	}
	complete, _ := out["verification_uri_complete"].(string)
	if complete != verification+"?code="+url.QueryEscape(userCode) {
		t.Fatalf("unexpected verification_uri_complete %q", complete)
	}
	if out["expires_in"] != float64(600) || out["interval"] != float64(2) {
		t.Fatalf("unexpected TTL/interval: %v %v", out["expires_in"], out["interval"])
	}
	if _, ok := srv.deviceAuth.FindByUserCode(userCode); !ok {
		t.Fatal("expected stored pending device authorization")
	}
	// Hashes only: the raw device code must not be a key or stored field.
	row, _ := srv.deviceAuth.FindByUserCode(userCode)
	if row.DeviceCodeHash == deviceCode || row.DeviceCodeHash != hashDeviceSecret(deviceCode) {
		t.Fatalf("device code stored unhashed or with wrong hash")
	}
	if row.UserCodeHash == userCode || row.UserCodeHash != hashDeviceSecret(userCode) {
		t.Fatalf("user code stored unhashed or with wrong hash")
	}
}

func TestDeviceStartAliasAndDefaults(t *testing.T) {
	srv := NewServer(Config{ServerURL: "http://immich.example"})
	req := httptest.NewRequest(http.MethodPost, "/api/auth/device/start", strings.NewReader(""))
	req.Header.Set("User-Agent", "TestBrowser/1.0")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("alias start: expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	var out map[string]interface{}
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	userCode, _ := out["user_code"].(string)
	row, ok := srv.deviceAuth.FindByUserCode(userCode)
	if !ok {
		t.Fatal("missing row")
	}
	if row.DeviceName != "TestBrowser/1.0" {
		t.Fatalf("expected default device name from UA, got %q", row.DeviceName)
	}
}

func TestDeviceFullFlowAndSingleUse(t *testing.T) {
	immichURL := "http://immich.example"
	srv := NewServer(Config{ServerURL: immichURL})
	srv.accounts.SetPassword(immichURL, "Alice", "key-alice", "secret123")
	approverToken := srv.session.CreateAPIKey("Alice", "key-alice", immichURL)

	start := deviceStart(t, srv, "Living Room TV")
	deviceCode, _ := start["device_code"].(string)
	userCode, _ := start["user_code"].(string)

	// First poll is pending.
	rr := devicePollRequest(srv, deviceCode)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("pending poll: expected 400, got %d body=%s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("poll must set Cache-Control no-store")
	}
	if rr.Header().Get("Retry-After") != "2" {
		t.Fatalf("pending poll: expected Retry-After 2, got %q", rr.Header().Get("Retry-After"))
	}
	var errResp map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "authorization_pending" {
		t.Fatalf("pending poll: expected authorization_pending, got %v", errResp)
	}

	// A too-fast second poll reports slow_down.
	rr = devicePollRequest(srv, deviceCode)
	if rr.Code != http.StatusBadRequest || rr.Header().Get("Retry-After") != "5" {
		t.Fatalf("slow poll: expected 400 Retry-After 5, got %d %q", rr.Code, rr.Header().Get("Retry-After"))
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "slow_down" {
		t.Fatalf("slow poll: expected slow_down, got %v", errResp)
	}

	// Signed-in approval page renders pending details and CSRF form.
	pageRR, csrf, html := deviceGetPage(t, srv, "/auth/device?code="+strings.ToLower(userCode), approverToken)
	if pageRR.Code != http.StatusOK {
		t.Fatalf("page: expected 200, got %d", pageRR.Code)
	}
	for _, needle := range []string{
		"Living Room TV", "Approve device", "Deny", `maxlength="9"`, `autocomplete="off"`,
		`action="/auth/device/approve"`, `action="/auth/device/deny"`, formatDeviceUserCode(userCode),
		"192.0.2.1", "Only approve",
	} {
		if !strings.Contains(html, needle) {
			t.Fatalf("page missing %q", needle)
		}
	}

	// Approve (normalized input, grouped lower-case with a dash).
	approveRR := deviceFormPost(srv, "/auth/device/approve", strings.ToLower(formatDeviceUserCode(userCode)), approverToken, csrf)
	if approveRR.Code != http.StatusSeeOther {
		t.Fatalf("approve: expected 303, got %d body=%s", approveRR.Code, approveRR.Body.String())
	}
	if loc := approveRR.Header().Get("Location"); loc != "/auth/device?code="+userCode+"&status=approved" {
		t.Fatalf("approve redirect: got %q", loc)
	}

	// Poll now succeeds and returns a new session token.
	rr = devicePollRequest(srv, deviceCode)
	if rr.Code != http.StatusOK {
		t.Fatalf("approved poll: expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	var approved map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &approved); err != nil {
		t.Fatal(err)
	}
	token, _ := approved["token"].(string)
	if token == "" || token == approverToken {
		t.Fatalf("expected a fresh session token, got %q", token)
	}
	if approved["token_type"] != "Bearer" || approved["userName"] != "Alice" || approved["mode"] != "apiKey" {
		t.Fatalf("unexpected approved payload: %v", approved)
	}
	if approved["hasApiKey"] != true {
		t.Fatalf("expected hasApiKey true")
	}
	user, _ := approved["user"].(map[string]interface{})
	if user["username"] != "Alice" {
		t.Fatalf("unexpected user object: %v", user)
	}

	// The returned token is a normal session accepted by existing auth middleware.
	sessReq := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	sessReq.Header.Set("Authorization", "Bearer "+token)
	sessRR := httptest.NewRecorder()
	srv.ServeHTTP(sessRR, sessReq)
	if sessRR.Code != http.StatusOK {
		t.Fatalf("new session rejected: %d body=%s", sessRR.Code, sessRR.Body.String())
	}
	sess, ok := srv.session.Get(token)
	if !ok || sess.UserName != "Alice" || sess.Mode != AuthModeAPIKey || sess.APIKey != "key-alice" {
		t.Fatalf("unexpected cloned session: %+v ok=%v", sess, ok)
	}

	// Second poll is rejected: each approval can be consumed once only.
	rr = devicePollRequest(srv, deviceCode)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("replayed poll: expected 400, got %d", rr.Code)
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "invalid_grant" {
		t.Fatalf("replayed poll: expected invalid_grant, got %v", errResp)
	}
}

func TestDeviceApproveIdempotentAndOtherUser(t *testing.T) {
	immichURL := "http://immich.example"
	srv := NewServer(Config{ServerURL: immichURL})
	srv.accounts.SetPassword(immichURL, "Alice", "key-alice", "secret123")
	srv.accounts.SetPassword(immichURL, "Bob", "key-bob", "secret456")
	aliceToken := srv.session.CreateAPIKey("Alice", "key-alice", immichURL)
	bobToken := srv.session.CreateAPIKey("Bob", "key-bob", immichURL)

	userCode := deviceStart(t, srv, "TV")["user_code"].(string)
	_, csrf, _ := deviceGetPage(t, srv, "/auth/device?code="+userCode, aliceToken)
	rr := deviceFormPost(srv, "/auth/device/approve", userCode, aliceToken, csrf)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("first approve: expected 303, got %d", rr.Code)
	}
	// Same user repeating the approval is idempotent.
	rr = deviceFormPost(srv, "/auth/device/approve", userCode, aliceToken, csrf)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("idempotent approve: expected 303, got %d body=%s", rr.Code, rr.Body.String())
	}
	// A different account cannot re-approve.
	rr = deviceFormPost(srv, "/auth/device/approve", userCode, bobToken, csrf)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("other-user approve: expected 400, got %d", rr.Code)
	}
}

func TestDeviceDenyFlow(t *testing.T) {
	immichURL := "http://immich.example"
	srv := NewServer(Config{ServerURL: immichURL})
	srv.accounts.SetPassword(immichURL, "Alice", "key-alice", "secret123")
	token := srv.session.CreateAPIKey("Alice", "key-alice", immichURL)

	start := deviceStart(t, srv, "TV")
	deviceCode, userCode := start["device_code"].(string), start["user_code"].(string)
	_, csrf, _ := deviceGetPage(t, srv, "/auth/device?code="+userCode, token)
	rr := deviceFormPost(srv, "/auth/device/deny", userCode, token, csrf)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("deny: expected 303, got %d body=%s", rr.Code, rr.Body.String())
	}
	if loc := rr.Header().Get("Location"); loc != "/auth/device?code="+userCode+"&status=denied" {
		t.Fatalf("deny redirect: %q", loc)
	}
	pageRR, _, html := deviceGetPage(t, srv, "/auth/device?code="+userCode, token)
	if pageRR.Code != http.StatusOK || !strings.Contains(html, "was denied") {
		t.Fatalf("denied page not shown: %d", pageRR.Code)
	}
	rr = devicePollRequest(srv, deviceCode)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("denied poll: expected 400, got %d", rr.Code)
	}
	var errResp map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "access_denied" {
		t.Fatalf("denied poll: expected access_denied, got %v", errResp)
	}
}

func TestDeviceExpiryAndUnknownCode(t *testing.T) {
	srv := NewServer(Config{ServerURL: "http://immich.example"})
	start := deviceStart(t, srv, "TV")
	deviceCode, userCode := start["device_code"].(string), start["user_code"].(string)

	srv.deviceAuth.mu.Lock()
	row := srv.deviceAuth.rows[hashDeviceSecret(deviceCode)]
	row.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	srv.deviceAuth.saveRowLocked(row)
	srv.deviceAuth.mu.Unlock()

	rr := devicePollRequest(srv, deviceCode)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expired poll: expected 400, got %d", rr.Code)
	}
	var errResp map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "expired_token" {
		t.Fatalf("expired poll: expected expired_token, got %v", errResp)
	}
	// The expired row was cleaned up, so the next poll is invalid_grant.
	rr = devicePollRequest(srv, deviceCode)
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "invalid_grant" {
		t.Fatalf("after expiry poll: expected invalid_grant, got %v", errResp)
	}
	_ = userCode

	// Unknown device code.
	rr = devicePollRequest(srv, "totally-unknown-device-code")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown poll: expected 400, got %d", rr.Code)
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "invalid_grant" {
		t.Fatalf("unknown poll: expected invalid_grant, got %v", errResp)
	}
}

func TestDevicePageAuthAndCSRF(t *testing.T) {
	srv := NewServer(Config{ServerURL: "http://immich.example"})
	rr, _, _ := deviceGetPage(t, srv, "/auth/device?code=K7M4QX", "")
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("unauth page: expected 303, got %d", rr.Code)
	}
	if loc := rr.Header().Get("Location"); !strings.HasPrefix(loc, "/login?next=") {
		t.Fatalf("unauth page redirect: %q", loc)
	}

	// POST approve/deny without a session also redirects to login.
	for _, path := range []string{"/auth/device/approve", "/auth/device/deny"} {
		rr := deviceFormPost(srv, path, "K7M4QX", "", "")
		if rr.Code != http.StatusSeeOther {
			t.Fatalf("%s without auth: expected 303, got %d", path, rr.Code)
		}
		if loc := rr.Header().Get("Location"); !strings.HasPrefix(loc, "/login?next=") {
			t.Fatalf("%s unauth redirect: %q", path, loc)
		}
	}

	immichURL := "http://immich.example"
	srv.accounts.SetPassword(immichURL, "Alice", "key-alice", "secret123")
	token := srv.session.CreateAPIKey("Alice", "key-alice", immichURL)
	userCode := deviceStart(t, srv, "TV")["user_code"].(string)

	// Signed-in but missing / wrong CSRF form token is rejected.
	rr = deviceFormPost(srv, "/auth/device/approve", userCode, token, "")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: expected 403, got %d", rr.Code)
	}
	_, csrf, _ := deviceGetPage(t, srv, "/auth/device?code="+userCode, token)
	form := url.Values{"code": {userCode}, "csrf": {"not-the-cookie"}}
	req := httptest.NewRequest(http.MethodPost, "/auth/device/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
	wrongRR := httptest.NewRecorder()
	srv.ServeHTTP(wrongRR, req)
	if wrongRR.Code != http.StatusForbidden {
		t.Fatalf("wrong CSRF: expected 403, got %d", wrongRR.Code)
	}
	// Same-origin check: a cross-origin form is rejected even with the token.
	form = url.Values{"code": {userCode}, "csrf": {csrf}}
	req = httptest.NewRequest(http.MethodPost, "/auth/device/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
	originRR := httptest.NewRecorder()
	srv.ServeHTTP(originRR, req)
	if originRR.Code != http.StatusForbidden {
		t.Fatalf("cross-origin approve: expected 403, got %d", originRR.Code)
	}

	// Invalid code in the page renders invalid; approve returns 400.
	pageRR, _, html := deviceGetPage(t, srv, "/auth/device?code=ZZZZZZ", token)
	if pageRR.Code != http.StatusOK || !strings.Contains(html, "not valid") {
		t.Fatalf("invalid code page missing invalid message: %d", pageRR.Code)
	}
	rr = deviceFormPost(srv, "/auth/device/approve", "bad!", token, csrf)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("bad code approve: expected 400, got %d", rr.Code)
	}
}

func TestDeviceApproveFailureRateLimit(t *testing.T) {
	immichURL := "http://immich.example"
	srv := NewServer(Config{ServerURL: immichURL})
	srv.accounts.SetPassword(immichURL, "Alice", "key-alice", "secret123")
	token := srv.session.CreateAPIKey("Alice", "key-alice", immichURL)
	_, csrf, _ := deviceGetPage(t, srv, "/auth/device", token)
	for i := 0; i < deviceAuthApproveFails; i++ {
		rr := deviceFormPost(srv, "/auth/device/approve", "ABC234", token, csrf)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("failure %d: expected 400, got %d", i+1, rr.Code)
		}
	}
	rr := deviceFormPost(srv, "/auth/device/approve", "ABC234", token, csrf)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("after 10 failures: expected 429, got %d", rr.Code)
	}
}

func TestDeviceRateLimiters(t *testing.T) {
	srv := NewServer(Config{ServerURL: "http://immich.example"})
	now := time.Now()
	// Start: burst of 5 per minute even though 10/hour.
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "/auth/device/start", nil)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("start %d: expected 200, got %d", i+1, rr.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/auth/device/start", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("6th start in a minute: expected 429, got %d", rr.Code)
	}
	// Poll: 60/min allowed, 61st rejected.
	for i := 0; i < deviceAuthPollPerMin; i++ {
		raw, _ := json.Marshal(map[string]string{"device_code": "missing"})
		preq := httptest.NewRequest(http.MethodPost, "/auth/device/poll", bytes.NewReader(raw))
		prr := httptest.NewRecorder()
		srv.ServeHTTP(prr, preq)
		if prr.Code == http.StatusTooManyRequests {
			t.Fatalf("valid poll %d unexpectedly rate-limited", i+1)
		}
	}
	raw, _ := json.Marshal(map[string]string{"device_code": "missing"})
	preq := httptest.NewRequest(http.MethodPost, "/auth/device/poll", bytes.NewReader(raw))
	prr := httptest.NewRecorder()
	srv.ServeHTTP(prr, preq)
	if prr.Code != http.StatusTooManyRequests {
		t.Fatalf("61st poll in a minute: expected 429, got %d", prr.Code)
	}
	// Store-level approve limiter window.
	if srv.deviceAuth.ApproveBlocked("u|1.2.3.4", now) {
		t.Fatal("fresh key must not be blocked")
	}
	for i := 0; i < deviceAuthApproveFails; i++ {
		srv.deviceAuth.RecordApproveFailure("u|1.2.3.4", now)
	}
	if !srv.deviceAuth.ApproveBlocked("u|1.2.3.4", now) {
		t.Fatal("expected key blocked after 10 failures")
	}
	if srv.deviceAuth.ApproveBlocked("u|1.2.3.4", now.Add(deviceAuthApproveWin+time.Second)) {
		t.Fatal("expected window to expire")
	}
}

func TestDeviceDeletedApproverIsRejected(t *testing.T) {
	immichURL := "http://immich.example"
	srv := NewServer(Config{ServerURL: immichURL})
	srv.accounts.SetPassword(immichURL, "Alice", "key-alice", "secret123")
	token := srv.session.CreateAPIKey("Alice", "key-alice", immichURL)
	start := deviceStart(t, srv, "TV")
	deviceCode, userCode := start["device_code"].(string), start["user_code"].(string)
	_, csrf, _ := deviceGetPage(t, srv, "/auth/device?code="+userCode, token)
	if rr := deviceFormPost(srv, "/auth/device/approve", userCode, token, csrf); rr.Code != http.StatusSeeOther {
		t.Fatalf("approve: expected 303, got %d", rr.Code)
	}
	srv.accounts.Delete(immichURL, "Alice")
	rr := devicePollRequest(srv, deviceCode)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("poll after account deletion: expected 400, got %d body=%s", rr.Code, rr.Body.String())
	}
	var errResp map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "access_denied" {
		t.Fatalf("expected access_denied, got %v", errResp)
	}
}

func TestDeviceAuthPersistsInSQLite(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sessions.db")
	srv := NewServer(Config{ServerURL: "http://immich.example", SessionDBFile: dbPath})
	out := deviceStart(t, srv, "TV")
	deviceCode, userCode := out["device_code"].(string), out["user_code"].(string)

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := NewDeviceAuthStore(db)
	row, ok := st.FindByUserCode(userCode)
	if !ok {
		t.Fatal("expected persisted row after restart")
	}
	if row.DeviceCodeHash != hashDeviceSecret(deviceCode) || row.UserCodeHash != hashDeviceSecret(userCode) {
		t.Fatal("unexpected persisted hashes")
	}
	if row.DeviceName != "TV" {
		t.Fatalf("unexpected device name %q", row.DeviceName)
	}
}

func TestDeviceAccessTokenSessionCloned(t *testing.T) {
	immichURL := "http://immich.example"
	srv := NewServer(Config{ServerURL: immichURL})
	approverToken := srv.session.CreateAccessToken("Alice", "immich-access", immichURL, "alice@example.com", "immich-user-1")
	start := deviceStart(t, srv, "TV")
	deviceCode, userCode := start["device_code"].(string), start["user_code"].(string)
	_, csrf, _ := deviceGetPage(t, srv, "/auth/device?code="+userCode, approverToken)
	if rr := deviceFormPost(srv, "/auth/device/approve", userCode, approverToken, csrf); rr.Code != http.StatusSeeOther {
		t.Fatalf("approve: expected 303, got %d", rr.Code)
	}
	rr := devicePollRequest(srv, deviceCode)
	if rr.Code != http.StatusOK {
		t.Fatalf("poll: expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	var payload map[string]interface{}
	_ = json.Unmarshal(rr.Body.Bytes(), &payload)
	token, _ := payload["token"].(string)
	if payload["mode"] != "accessToken" {
		t.Fatalf("expected accessToken mode, got %v", payload["mode"])
	}
	sess, ok := srv.session.Get(token)
	if !ok || sess.Mode != AuthModeAccessToken || sess.AccessToken != "immich-access" ||
		sess.UserEmail != "alice@example.com" || sess.UserID != "immich-user-1" {
		t.Fatalf("unexpected cloned access-token session: %+v ok=%v", sess, ok)
	}
}
