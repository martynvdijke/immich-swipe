package main

import (
	"crypto/subtle"
	"encoding/json"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func isDeviceCSRFExemptPath(path string) bool {
	switch path {
	case "/auth/device/start", "/auth/device/poll",
		"/api/auth/device/start", "/api/auth/device/poll",
		"/auth/device/approve", "/auth/device/deny":
		return true
	}
	return false
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		host = strings.TrimSpace(host)
		if host != "" {
			return host
		}
	}
	ip := strings.TrimSpace(r.RemoteAddr)
	if ip == "" {
		return "unknown"
	}
	return ip
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func writeDeviceError(w http.ResponseWriter, status int, code, description string) {
	payload := map[string]string{"error": code}
	if description != "" {
		payload["error_description"] = description
	}
	writeJSON(w, status, payload)
}

// ─── Public JSON endpoints ─────────────────────────────────────────────────

func (s *Server) deviceStartHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeDeviceError(w, http.StatusMethodNotAllowed, "invalid_request", "method not allowed")
		return
	}
	rec := &auditRecord{Action: "auth.device.start", ActorType: "device", AuthMethod: "device", EntityType: "device"}
	defer s.recordAudit(r, rec)
	now := time.Now()
	ip := truncateRunes(clientIP(r), 100)
	if !s.deviceAuth.AllowStart(ip, now) {
		rec.Outcome = "denied"
		rec.HTTPStatus = http.StatusTooManyRequests
		rec.Metadata = map[string]any{"reason": "slow_down"}
		w.Header().Set("Retry-After", "60")
		writeDeviceError(w, http.StatusTooManyRequests, "slow_down", "too many pairing requests; try again later")
		return
	}

	var req struct {
		DeviceName string `json:"device_name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeDeviceError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}

	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = strings.TrimSpace(r.UserAgent())
	}
	if deviceName == "" {
		deviceName = "Device on " + r.Host
	}
	deviceName = truncateRunes(deviceName, 200)

	s.deviceAuth.Cleanup(now)
	deviceCode, userCode, err := s.deviceAuth.Create(ip, deviceName, now)
	if err != nil {
		writeDeviceError(w, http.StatusInternalServerError, "server_error", "could not create pairing request")
		return
	}

	verificationURI := s.oauthPublicBase(r) + "/auth/device"
	complete := verificationURI + "?code=" + url.QueryEscape(userCode)
	rec.ActorName = deviceName
	rec.EntityID = deviceName
	rec.Metadata = map[string]any{"device_name": deviceName}
	rec.Summary = "Device pairing started for " + deviceName
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"device_code":               deviceCode,
		"user_code":                 userCode,
		"verification_uri":          verificationURI,
		"verification_uri_complete": complete,
		"expires_in":                int(deviceAuthTTL.Seconds()),
		"interval":                  deviceAuthCodeInterval,
	})
}

func (s *Server) devicePollHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeDeviceError(w, http.StatusMethodNotAllowed, "invalid_request", "method not allowed")
		return
	}
	// Routine polling is not an audit event; token issuance below records an
	// explicit row, so suppress the generic mutation fallback for this route.
	markRequestAudited(r)
	now := time.Now()
	if !s.deviceAuth.AllowPoll(clientIP(r), now) {
		w.Header().Set("Retry-After", "2")
		writeDeviceError(w, http.StatusTooManyRequests, "slow_down", "too many poll requests; slow down")
		return
	}

	var req struct {
		DeviceCode string `json:"device_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.DeviceCode) == "" {
		writeDeviceError(w, http.StatusBadRequest, "invalid_request", "device_code is required")
		return
	}

	row, status := s.deviceAuth.Poll(req.DeviceCode, now)
	s.deviceAuth.Cleanup(now)

	switch status {
	case "pending":
		w.Header().Set("Retry-After", "2")
		writeDeviceError(w, http.StatusBadRequest, "authorization_pending", "authorization request is still pending")
		return
	case "slow_down":
		w.Header().Set("Retry-After", "5")
		writeDeviceError(w, http.StatusBadRequest, "slow_down", "polling too frequently")
		return
	case "denied":
		writeDeviceError(w, http.StatusBadRequest, "access_denied", "authorization request was denied")
		return
	case "expired":
		writeDeviceError(w, http.StatusBadRequest, "expired_token", "device code has expired")
		return
	case "approved":
		// The approving account may have been deleted between approval and poll.
		if row.AccountPresent {
			if _, ok := s.accounts.Get(row.ServerURL, row.UserName); !ok {
				s.recordAudit(r, &auditRecord{
					Action:        "auth.device.token",
					ActorType:     "user",
					ActorUsername: row.UserName,
					ActorName:     row.UserName,
					AuthMethod:    "device",
					EntityType:    "device",
					EntityID:      row.UserName,
					Summary:       "Device token issuance failed: approving account no longer exists",
					Outcome:       "failure",
					HTTPStatus:    http.StatusBadRequest,
					Metadata:      map[string]any{"reason": "account_missing"},
				})
				writeDeviceError(w, http.StatusBadRequest, "access_denied", "the approving account no longer exists")
				return
			}
		}
		var token string
		switch AuthMode(row.SessionMode) {
		case AuthModeAPIKey:
			token = s.session.CreateAPIKey(row.UserName, row.APIKey, row.ServerURL)
		case AuthModeAccessToken:
			token = s.session.CreateAccessToken(row.UserName, row.AccessToken, row.ServerURL, row.UserEmail, row.UserID)
		default:
			writeDeviceError(w, http.StatusBadRequest, "access_denied", "the approving session is no longer valid")
			return
		}
		s.recordAudit(r, &auditRecord{
			Action:        "auth.device.token",
			ActorType:     "user",
			ActorUsername: row.UserName,
			ActorName:     row.UserName,
			AuthMethod:    "device",
			EntityType:    "device",
			EntityID:      row.UserName,
			Summary:       row.UserName + " device pairing completed and issued a session",
			Outcome:       "success",
			HTTPStatus:    http.StatusOK,
			Metadata:      map[string]any{"mode": row.SessionMode, "server_host": redactServerLog(row.ServerURL)},
		})
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"token":      token,
			"token_type": "Bearer",
			"expires_in": int(sessionTTL.Seconds()),
			"userName":   row.UserName,
			"serverUrl":  row.ServerURL,
			"mode":       row.SessionMode,
			"hasApiKey":  row.APIKey != "",
			"user": map[string]interface{}{
				"id":       row.UserID,
				"name":     row.UserName,
				"username": row.UserName,
				"email":    row.UserEmail,
				"role":     "",
			},
		})
		return
	default:
		writeDeviceError(w, http.StatusBadRequest, "invalid_grant", "device code is invalid or was already used")
		return
	}
}

// ─── Browser approval page ─────────────────────────────────────────────────

type devicePageData struct {
	CodeInput   string
	CodeDisplay string
	Status      string
	CSRFToken   string
	DeviceName  string
	IP          string
	ExpiresAt   string
}

var devicePageTemplate = template.Must(template.New("device-page").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<title>Pair a device — Immich Swipe</title>
<style>
  :root { color-scheme: light dark; }
  * { box-sizing: border-box; }
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
         margin: 0; padding: 32px 18px; line-height: 1.5;
         background: #f8fafc; color: #0f172a; }
  @media (prefers-color-scheme: dark) {
    body { background: #0f172a; color: #e2e8f0; }
    .card { background: #1e293b; border-color: #334155; }
    input { background: #0f172a; color: #e2e8f0; border-color: #475569; }
    .muted { color: #94a3b8; }
    .warn { background: #422006; border-color: #92400e; color: #fde68a; }
    .success { background: #052e16; border-color: #166534; color: #bbf7d0; }
    .error { background: #450a0a; border-color: #991b1b; color: #fecaca; }
  }
  main { max-width: 30rem; margin: 0 auto; }
  h1 { font-size: 1.45rem; margin: 0 0 0.35rem; }
  p { margin: 0.65rem 0; }
  .muted { color: #64748b; font-size: 0.9rem; }
  .card { background: #ffffff; border: 1px solid #e2e8f0; border-radius: 14px;
          padding: 20px; margin-top: 18px; }
  .code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 2rem;
          font-weight: 800; letter-spacing: 0.12em; text-align: center; margin: 10px 0; }
  label { display: block; font-weight: 700; margin-bottom: 6px; }
  input[type=text] { width: 100%; padding: 12px 14px; font-size: 1.2rem;
          font-family: ui-monospace, SFMono-Regular, Menlo, monospace; letter-spacing: 0.12em;
          text-transform: uppercase; border: 1px solid #cbd5e1; border-radius: 10px; }
  .actions { display: flex; gap: 10px; margin-top: 16px; flex-wrap: wrap; }
  button { flex: 1 1 140px; padding: 12px 16px; border-radius: 10px; border: 1px solid transparent;
           font-size: 1rem; font-weight: 700; cursor: pointer; }
  .approve { background: #2563eb; color: #ffffff; }
  .deny { background: #ffffff; color: #b91c1c; border-color: #fca5a5; }
  @media (prefers-color-scheme: dark) {
    .deny { background: #1e293b; }
  }
  .warn, .success, .error { border: 1px solid; border-radius: 10px; padding: 12px 14px; margin-top: 12px; }
  .warn { background: #fffbeb; border-color: #fcd34d; color: #78350f; }
  .success { background: #f0fdf4; border-color: #86efac; color: #166534; }
  .error { background: #fef2f2; border-color: #fca5a5; color: #991b1b; }
  .meta { margin-top: 10px; font-size: 0.9rem; }
</style>
</head>
<body>
<main>
  <h1>Pair a device</h1>
  <p class="muted">Enter the six-character code shown on your TV or device, then approve it here. Only approve a code you started yourself.</p>

  {{if eq .Status "pending"}}
  <div class="warn">A device is waiting for approval. Only approve if you are signing in on your own device.</div>
  <div class="card">
    <div class="code">{{.CodeDisplay}}</div>
    <div class="meta">
      <p><strong>Device:</strong> {{.DeviceName}}</p>
      <p><strong>Requesting IP:</strong> {{.IP}}</p>
      {{if .ExpiresAt}}<p><strong>Expires:</strong> {{.ExpiresAt}}</p>{{end}}
    </div>
  </div>
  {{else if eq .Status "approved"}}
  <div class="success">This device request is approved. You can return to your device now.</div>
  {{else if eq .Status "denied"}}
  <div class="error">This device request was denied.</div>
  {{else if eq .Status "expired"}}
  <div class="error">This code has expired. Start pairing again on the device to get a new code.</div>
  {{else if eq .Status "invalid"}}
  <div class="error">That code is not valid.</div>
  {{else}}
  <p class="muted">Enter the code shown on your device below.</p>
  {{end}}

  <div class="card">
    <form method="post" action="/auth/device/approve">
      <label for="code-approve">Device code</label>
      <input id="code-approve" type="text" name="code" maxlength="9" autocomplete="off"
             autocapitalize="characters" spellcheck="false" placeholder="ABC123" value="{{.CodeInput}}">
      <input type="hidden" name="csrf" value="{{.CSRFToken}}">
      <div class="actions">
        <button class="approve" type="submit">Approve device</button>
      </div>
    </form>
    <form method="post" action="/auth/device/deny">
      <label for="code-deny" style="margin-top:16px">Deny this code</label>
      <input id="code-deny" type="text" name="code" maxlength="9" autocomplete="off"
             autocapitalize="characters" spellcheck="false" placeholder="ABC123" value="{{.CodeInput}}">
      <input type="hidden" name="csrf" value="{{.CSRFToken}}">
      <div class="actions">
        <button class="deny" type="submit">Deny</button>
      </div>
    </form>
  </div>
</main>
</body>
</html>
`))

func (s *Server) deviceSessionFromRequest(r *http.Request) *Session {
	token := sessionTokenFromRequest(r)
	if token == "" {
		return nil
	}
	session, ok := s.session.Get(token)
	if !ok {
		return nil
	}
	return session
}

func deviceLoginPath(next string) string {
	if next == "" {
		return "/login"
	}
	return "/login?next=" + url.QueryEscape(next)
}

func (s *Server) devicePageHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	session := s.deviceSessionFromRequest(r)
	if session == nil {
		http.Redirect(w, r, deviceLoginPath(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	csrfToken := s.ensureCSRFCookie(w, r)

	rawCode := strings.TrimSpace(r.URL.Query().Get("code"))
	data := devicePageData{CSRFToken: csrfToken}
	if rawCode != "" {
		if code, ok := normalizeDeviceUserCode(rawCode); ok {
			data.CodeInput = code
			data.CodeDisplay = formatDeviceUserCode(code)
			if row, found := s.deviceAuth.FindByUserCode(code); !found {
				data.Status = "invalid"
			} else if row.DeniedAt != 0 {
				data.Status = "denied"
			} else if row.ApprovedAt != 0 {
				data.Status = "approved"
			} else if row.ExpiresAt <= time.Now().Unix() {
				data.Status = "expired"
			} else {
				data.Status = "pending"
				data.DeviceName = row.DeviceName
				if row.IP != "" {
					data.IP = row.IP
				} else {
					data.IP = "unknown"
				}
				data.ExpiresAt = time.Unix(row.ExpiresAt, 0).UTC().Format(time.RFC3339)
			}
		} else {
			data.Status = "invalid"
			data.CodeInput = truncateRunes(rawCode, 9)
		}
	} else {
		status := strings.TrimSpace(r.URL.Query().Get("status"))
		switch status {
		case "approved", "denied", "expired", "invalid":
			data.Status = status
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := devicePageTemplate.Execute(w, data); err != nil {
		log.Printf("Warning: cannot render device pairing page: %v", err)
	}
}

func (s *Server) validateDeviceFormCSRF(r *http.Request, formToken string) bool {
	if !sameOriginRequest(r) {
		return false
	}
	cookie, err := r.Cookie(csrfCookieName)
	if err != nil || cookie.Value == "" || formToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(formToken), []byte(cookie.Value)) == 1
}

func (s *Server) parseDeviceForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form submission", http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) deviceApproveHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rec := &auditRecord{Action: "auth.device.approve", EntityType: "device"}
	defer s.recordAudit(r, rec)
	if !s.parseDeviceForm(w, r) {
		return
	}
	session := s.deviceSessionFromRequest(r)
	if session == nil {
		http.Redirect(w, r, deviceLoginPath("/auth/device"), http.StatusSeeOther)
		return
	}
	rec.ActorType = "user"
	rec.ActorUsername = session.UserName
	rec.ActorName = session.UserName
	rec.EntityID = session.UserName
	rec.AuthMethod = sessionAuthMethod(session)
	if !s.validateDeviceFormCSRF(r, r.PostForm.Get("csrf")) {
		http.Error(w, "invalid or missing CSRF token", http.StatusForbidden)
		return
	}

	now := time.Now()
	ip := clientIP(r)
	failKey := session.UserName + "|" + ip
	if s.deviceAuth.ApproveBlocked(failKey, now) {
		http.Error(w, "too many failed approval attempts; try again later", http.StatusTooManyRequests)
		return
	}

	code, ok := normalizeDeviceUserCode(r.PostForm.Get("code"))
	if !ok {
		s.deviceAuth.RecordApproveFailure(failKey, now)
		http.Error(w, "invalid device code", http.StatusBadRequest)
		return
	}

	_, accountPresent := s.accounts.Get(session.ServerURL, session.UserName)
	result := s.deviceAuth.Approve(deviceApproveParams{
		UserName:       session.UserName,
		ServerURL:      session.ServerURL,
		SessionMode:    string(session.Mode),
		APIKey:         session.APIKey,
		AccessToken:    session.AccessToken,
		UserEmail:      session.UserEmail,
		UserID:         session.UserID,
		AccountPresent: accountPresent,
	}, code, now)

	switch result {
	case "approved", "already_approved":
		http.Redirect(w, r, "/auth/device?code="+url.QueryEscape(code)+"&status=approved", http.StatusSeeOther)
	case "approved_other":
		s.deviceAuth.RecordApproveFailure(failKey, now)
		http.Error(w, "device code was already approved by another account", http.StatusBadRequest)
	case "denied":
		s.deviceAuth.RecordApproveFailure(failKey, now)
		http.Error(w, "device code was denied", http.StatusBadRequest)
	case "consumed":
		s.deviceAuth.RecordApproveFailure(failKey, now)
		http.Error(w, "device code was already used", http.StatusBadRequest)
	case "expired":
		s.deviceAuth.RecordApproveFailure(failKey, now)
		http.Error(w, "device code has expired", http.StatusBadRequest)
	default:
		s.deviceAuth.RecordApproveFailure(failKey, now)
		http.Error(w, "invalid device code", http.StatusBadRequest)
	}
	rec.Metadata = map[string]any{"result": result}
	if result == "approved" || result == "already_approved" {
		rec.Outcome = "success"
		rec.Summary = session.UserName + " approved device pairing"
	} else {
		rec.Outcome = "failure"
		rec.Summary = session.UserName + " device pairing approval failed: " + result
	}
}

func (s *Server) deviceDenyHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rec := &auditRecord{Action: "auth.device.deny", EntityType: "device"}
	defer s.recordAudit(r, rec)
	if !s.parseDeviceForm(w, r) {
		return
	}
	session := s.deviceSessionFromRequest(r)
	if session == nil {
		http.Redirect(w, r, deviceLoginPath("/auth/device"), http.StatusSeeOther)
		return
	}
	rec.ActorType = "user"
	rec.ActorUsername = session.UserName
	rec.ActorName = session.UserName
	rec.EntityID = session.UserName
	rec.AuthMethod = sessionAuthMethod(session)
	if !s.validateDeviceFormCSRF(r, r.PostForm.Get("csrf")) {
		http.Error(w, "invalid or missing CSRF token", http.StatusForbidden)
		return
	}

	code, ok := normalizeDeviceUserCode(r.PostForm.Get("code"))
	if !ok {
		http.Error(w, "invalid device code", http.StatusBadRequest)
		return
	}
	result := s.deviceAuth.Deny(code, time.Now())
	switch result {
	case "denied", "already_denied":
		http.Redirect(w, r, "/auth/device?code="+url.QueryEscape(code)+"&status=denied", http.StatusSeeOther)
	case "approved":
		http.Error(w, "device code was already approved", http.StatusBadRequest)
	case "consumed":
		http.Error(w, "device code was already used", http.StatusBadRequest)
	case "expired":
		http.Error(w, "device code has expired", http.StatusBadRequest)
	default:
		http.Error(w, "invalid device code", http.StatusBadRequest)
	}
	rec.Metadata = map[string]any{"result": result}
	if result == "denied" || result == "already_denied" {
		rec.Outcome = "success"
		rec.Summary = session.UserName + " denied device pairing"
	} else {
		rec.Outcome = "failure"
		rec.Summary = session.UserName + " device pairing denial failed: " + result
	}
}
