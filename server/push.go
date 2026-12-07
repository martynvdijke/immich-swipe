package main

// Android push notifications through Firebase Cloud Messaging (FCM HTTP v1).
//
// Everything here is runtime-configurable: the Firebase *client* options and
// the service-account credential live in the database (admin UI) and are read
// on demand, so the mobile app ships without a google-services.json. Delivery
// is best-effort: callers log failures and never fail a request because a push
// could not be sent.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// ─── Settings ──────────────────────────────────────────────────────────────

// PushSettings is the singleton (id=1) FCM configuration. The three client
// fields plus the project ID are handed to the Android app at runtime; the
// service account JSON is only ever used server-side and is never rendered
// back to a client.
type PushSettings struct {
	Enabled            bool   `json:"enabled"`
	ProjectID          string `json:"project_id"`
	FirebaseAPIKey     string `json:"firebase_api_key"`
	FirebaseAppID      string `json:"firebase_app_id"`
	FirebaseSenderID   string `json:"firebase_sender_id"`
	ServiceAccountJSON string `json:"service_account_json"`
}

const pushSettingsSchema = `
CREATE TABLE IF NOT EXISTS push_settings (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	enabled INTEGER NOT NULL DEFAULT 0,
	project_id TEXT NOT NULL DEFAULT '',
	firebase_api_key TEXT NOT NULL DEFAULT '',
	firebase_app_id TEXT NOT NULL DEFAULT '',
	firebase_sender_id TEXT NOT NULL DEFAULT '',
	service_account_json TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);`

const pushDevicesSchema = `
CREATE TABLE IF NOT EXISTS push_devices (
	token TEXT PRIMARY KEY,
	platform TEXT NOT NULL DEFAULT 'android',
	device_name TEXT NOT NULL DEFAULT '',
	app_version TEXT NOT NULL DEFAULT '',
	user_name TEXT NOT NULL DEFAULT '',
	server_url TEXT NOT NULL DEFAULT '',
	notifications_enabled INTEGER NOT NULL DEFAULT 1,
	disabled_at INTEGER,
	created_at INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS push_devices_enabled ON push_devices (notifications_enabled, disabled_at);`

// ensurePushTables creates the push tables. It is safe to call repeatedly.
func ensurePushTables(db *sql.DB) {
	if db == nil {
		return
	}
	if _, err := db.Exec(pushSettingsSchema); err != nil {
		log.Printf("Warning: cannot migrate push_settings: %v", err)
	}
	if _, err := db.Exec(pushDevicesSchema); err != nil {
		log.Printf("Warning: cannot migrate push_devices: %v", err)
	}
}

// effectivePushSettings returns the stored configuration. ok is false when the
// server has no database (push is then unavailable rather than silently lost).
func (s *Server) effectivePushSettings() (PushSettings, bool) {
	if s.session == nil || s.session.db == nil {
		return PushSettings{}, false
	}
	ensurePushTables(s.session.db)
	var (
		enabled                            int
		projectID, apiKey, appID, senderID sql.NullString
		serviceAccount                     sql.NullString
	)
	err := s.session.db.QueryRow(
		`SELECT enabled, project_id, firebase_api_key, firebase_app_id, firebase_sender_id, service_account_json
		 FROM push_settings WHERE id = 1`).
		Scan(&enabled, &projectID, &apiKey, &appID, &senderID, &serviceAccount)
	if errors.Is(err, sql.ErrNoRows) {
		return PushSettings{}, true
	}
	if err != nil {
		log.Printf("Warning: cannot read push settings: %v", err)
		return PushSettings{}, false
	}
	return PushSettings{
		Enabled:            enabled == 1,
		ProjectID:          projectID.String,
		FirebaseAPIKey:     apiKey.String,
		FirebaseAppID:      appID.String,
		FirebaseSenderID:   senderID.String,
		ServiceAccountJSON: serviceAccount.String,
	}, true
}

// savePushSettings upserts the singleton row.
func (s *Server) savePushSettings(ps PushSettings) error {
	if s.session == nil || s.session.db == nil {
		return errors.New("no database configured")
	}
	ensurePushTables(s.session.db)
	now := time.Now().Unix()
	_, err := s.session.db.Exec(
		`INSERT INTO push_settings (id, enabled, project_id, firebase_api_key, firebase_app_id, firebase_sender_id, service_account_json, created_at, updated_at)
		 VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			project_id = excluded.project_id,
			firebase_api_key = excluded.firebase_api_key,
			firebase_app_id = excluded.firebase_app_id,
			firebase_sender_id = excluded.firebase_sender_id,
			service_account_json = excluded.service_account_json,
			updated_at = excluded.updated_at`,
		boolToInt(ps.Enabled), ps.ProjectID, ps.FirebaseAPIKey, ps.FirebaseAppID,
		ps.FirebaseSenderID, ps.ServiceAccountJSON, now, now)
	if err != nil {
		return fmt.Errorf("save push settings: %w", err)
	}
	return nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// clientConfigConfigured reports whether the values the Android app needs are
// present. Without them the app cannot initialise Firebase.
func (p PushSettings) clientConfigConfigured() bool {
	return strings.TrimSpace(p.ProjectID) != "" &&
		strings.TrimSpace(p.FirebaseAPIKey) != "" &&
		strings.TrimSpace(p.FirebaseAppID) != "" &&
		strings.TrimSpace(p.FirebaseSenderID) != ""
}

// serverConfigured reports whether delivery can be attempted: enabled, with
// both the client config and the service-account credential.
func (p PushSettings) serverConfigured() bool {
	return p.Enabled && p.clientConfigConfigured() && strings.TrimSpace(p.ServiceAccountJSON) != ""
}

// ─── Device tokens ─────────────────────────────────────────────────────────

// PushDevice is one registered Android client.
type PushDevice struct {
	Token      string
	Platform   string
	DeviceName string
	AppVersion string
	UserName   string
	ServerURL  string
	CreatedAt  time.Time
	LastSeenAt time.Time
}

// upsertPushDevice stores or refreshes a token. A token always belongs to the
// most recent (user, server) pair that registered it.
func (s *Server) upsertPushDevice(ctx context.Context, d PushDevice) error {
	if s.session == nil || s.session.db == nil {
		return errors.New("no database configured")
	}
	token := strings.TrimSpace(d.Token)
	if token == "" {
		return errors.New("push device token is required")
	}
	platform := strings.TrimSpace(d.Platform)
	if platform == "" {
		platform = "android"
	}
	ensurePushTables(s.session.db)
	now := time.Now().Unix()
	_, err := s.session.db.ExecContext(ctx,
		`INSERT INTO push_devices (token, platform, device_name, app_version, user_name, server_url, notifications_enabled, created_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)
		 ON CONFLICT(token) DO UPDATE SET
			platform = excluded.platform,
			device_name = excluded.device_name,
			app_version = excluded.app_version,
			user_name = excluded.user_name,
			server_url = excluded.server_url,
			notifications_enabled = 1,
			disabled_at = NULL,
			last_seen_at = excluded.last_seen_at`,
		token, platform, strings.TrimSpace(d.DeviceName), strings.TrimSpace(d.AppVersion),
		strings.TrimSpace(d.UserName), strings.TrimSpace(d.ServerURL), now, now)
	if err != nil {
		return fmt.Errorf("upsert push device: %w", err)
	}
	return nil
}

// deletePushDevice removes a token. Unknown tokens are ignored.
func (s *Server) deletePushDevice(ctx context.Context, token string) error {
	if s.session == nil || s.session.db == nil {
		return errors.New("no database configured")
	}
	ensurePushTables(s.session.db)
	if _, err := s.session.db.ExecContext(ctx,
		`DELETE FROM push_devices WHERE token = ?`, strings.TrimSpace(token)); err != nil {
		return fmt.Errorf("delete push device: %w", err)
	}
	return nil
}

// activePushDevices returns enabled, non-disabled tokens ordered by age.
func (s *Server) activePushDevices(ctx context.Context) ([]PushDevice, error) {
	if s.session == nil || s.session.db == nil {
		return nil, errors.New("no database configured")
	}
	ensurePushTables(s.session.db)
	rows, err := s.session.db.QueryContext(ctx,
		`SELECT token, platform, device_name, app_version, user_name, server_url, created_at, last_seen_at
		 FROM push_devices WHERE notifications_enabled = 1 AND disabled_at IS NULL ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("query push devices: %w", err)
	}
	defer rows.Close()
	devices := make([]PushDevice, 0)
	for rows.Next() {
		var (
			device                PushDevice
			createdAt, lastSeenAt int64
		)
		if err := rows.Scan(&device.Token, &device.Platform, &device.DeviceName,
			&device.AppVersion, &device.UserName, &device.ServerURL, &createdAt, &lastSeenAt); err != nil {
			return nil, err
		}
		device.CreatedAt = time.Unix(createdAt, 0)
		device.LastSeenAt = time.Unix(lastSeenAt, 0)
		devices = append(devices, device)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate push devices: %w", err)
	}
	return devices, nil
}

// deletePushDevicesFor removes every token registered by one account. Called
// when that local account is deleted, so no orphan device keeps receiving
// notifications for a person who no longer exists.
func (s *Server) deletePushDevicesFor(ctx context.Context, serverURL, userName string) error {
	if s.session == nil || s.session.db == nil {
		return nil
	}
	ensurePushTables(s.session.db)
	if _, err := s.session.db.ExecContext(ctx,
		`DELETE FROM push_devices WHERE server_url = ? AND user_name = ?`,
		strings.TrimSpace(serverURL), strings.TrimSpace(userName)); err != nil {
		return fmt.Errorf("delete push devices for account: %w", err)
	}
	return nil
}

// disablePushDevices marks tokens that FCM reported as gone.
func (s *Server) disablePushDevices(ctx context.Context, tokens []string) error {
	if s.session == nil || s.session.db == nil {
		return errors.New("no database configured")
	}
	clean := make([]any, 0, len(tokens))
	for _, token := range tokens {
		if t := strings.TrimSpace(token); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	ensurePushTables(s.session.db)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(clean)), ",")
	now := time.Now().Unix()
	if _, err := s.session.db.ExecContext(ctx,
		`UPDATE push_devices SET notifications_enabled = 0, disabled_at = ?
		 WHERE token IN (`+placeholders+`)`, append([]any{now}, clean...)...); err != nil {
		return fmt.Errorf("disable push devices: %w", err)
	}
	return nil
}

// ─── FCM HTTP v1 ───────────────────────────────────────────────────────────

const (
	fcmScope      = "https://www.googleapis.com/auth/firebase.messaging"
	fcmTokenURL   = "https://oauth2.googleapis.com/token"
	fcmSendURLFmt = "https://fcm.googleapis.com/v1/projects/%s/messages:send"
)

// fcmHTTPClient is dedicated (not the SSRF-guarded Immich client) because FCM
// is a fixed, trusted Google endpoint.
var fcmHTTPClient = &http.Client{Timeout: 20 * time.Second}

// fcmCredentials holds the service-account fields needed to mint an OAuth2
// token. Only these three are read; the rest of the JSON is ignored.
type fcmCredentials struct {
	ProjectID   string `json:"project_id"`
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
}

// parseServiceAccount accepts the full service-account JSON document.
func parseServiceAccount(raw string) (fcmCredentials, error) {
	var creds fcmCredentials
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &creds); err != nil {
		return fcmCredentials{}, fmt.Errorf("service account is not valid JSON: %w", err)
	}
	if creds.ClientEmail == "" || creds.PrivateKey == "" {
		return fcmCredentials{}, errors.New("service account needs client_email and private_key")
	}
	if _, err := parseRSAKey(creds.PrivateKey); err != nil {
		return fcmCredentials{}, err
	}
	return creds, nil
}

func parseRSAKey(pemKey string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemKey))
	if block == nil {
		return nil, errors.New("private key is not valid PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		// Older keys may be PKCS#1.
		if key, rsaErr := x509.ParsePKCS1PrivateKey(block.Bytes); rsaErr == nil {
			return key, nil
		}
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not an RSA key")
	}
	return key, nil
}

// fcmAccessToken returns a cached OAuth2 access token, minting a new one from
// the service-account JWT when the cached one is missing or nearly expired.
func (s *Server) fcmAccessToken(ctx context.Context, creds fcmCredentials) (string, error) {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	if s.fcmToken != "" && time.Now().Before(s.fcmTokenExpiry.Add(-60*time.Second)) {
		return s.fcmToken, nil
	}

	key, err := parseRSAKey(creds.PrivateKey)
	if err != nil {
		return "", err
	}
	now := time.Now()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iss":   creds.ClientEmail,
		"scope": fcmScope,
		"aud":   fcmTokenURL,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("marshal JWT claims: %w", err)
	}
	signingInput := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign JWT: %w", err)
	}
	assertion := signingInput + "." + base64.RawURLEncoding.EncodeToString(signature)

	form := "grant_type=" + "urn:ietf:params:oauth:grant-type:jwt-bearer" +
		"&assertion=" + assertion
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fcmTokenURL, strings.NewReader(form))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	var body struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := doJSON(fcmHTTPClient, req, &body); err != nil {
		return "", fmt.Errorf("request FCM access token: %w", err)
	}
	if body.AccessToken == "" {
		if body.Error != "" {
			return "", fmt.Errorf("FCM token endpoint: %s (%s)", body.Error, body.Description)
		}
		return "", errors.New("FCM token endpoint returned no access token")
	}
	expiresIn := body.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	s.fcmToken = body.AccessToken
	s.fcmTokenExpiry = now.Add(time.Duration(expiresIn) * time.Second)
	return s.fcmToken, nil
}

// sendFCM delivers one notification to every active device and prunes tokens
// FCM reports as permanently invalid. It returns how many succeeded/failed.
func (s *Server) sendFCM(ctx context.Context, ps PushSettings, title, body string, data map[string]string) (sent, failed int) {
	if !ps.serverConfigured() {
		return 0, 0
	}
	creds, err := parseServiceAccount(ps.ServiceAccountJSON)
	if err != nil {
		log.Printf("Warning: cannot use FCM service account: %v", err)
		return 0, 0
	}
	projectID := strings.TrimSpace(ps.ProjectID)
	if projectID == "" {
		projectID = creds.ProjectID
	}
	if projectID == "" {
		log.Printf("Warning: FCM project ID is not configured")
		return 0, 0
	}
	token, err := s.fcmAccessToken(ctx, creds)
	if err != nil {
		log.Printf("Warning: cannot obtain FCM access token: %v", err)
		return 0, 0
	}
	devices, err := s.activePushDevices(ctx)
	if err != nil {
		log.Printf("Warning: cannot list push devices: %v", err)
		return 0, 0
	}
	if len(devices) == 0 {
		return 0, 0
	}

	endpoint := fmt.Sprintf(fcmSendURLFmt, projectID)
	permanent := make([]string, 0)
	for _, device := range devices {
		ok, permanentFailure := s.sendFCMOne(ctx, endpoint, token, device.Token, title, body, data)
		if ok {
			sent++
			continue
		}
		failed++
		if permanentFailure {
			permanent = append(permanent, device.Token)
		}
	}
	if len(permanent) > 0 {
		if err := s.disablePushDevices(ctx, permanent); err != nil {
			log.Printf("Warning: cannot disable invalid push devices: %v", err)
		}
	}
	return sent, failed
}

func (s *Server) sendFCMOne(ctx context.Context, endpoint, accessToken, token, title, body string, data map[string]string) (ok, permanent bool) {
	fcmMessage := map[string]any{
		"token":        token,
		"notification": map[string]string{"title": title, "body": body},
		"android":      map[string]string{"priority": "high"},
	}
	if len(data) > 0 {
		fcmMessage["data"] = data
	}
	payload := map[string]any{"message": fcmMessage}
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return false, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := fcmHTTPClient.Do(req)
	if err != nil {
		log.Printf("Warning: FCM request failed: %v", err)
		return false, false
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true, false
	}

	var envelope struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(respBody, &envelope)
	message := strings.TrimSpace(envelope.Error.Message)
	if message == "" {
		message = strings.TrimSpace(string(respBody))
	}
	if len(message) > 300 {
		message = message[:300]
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		permanent = true
	case envelope.Error.Status == "NOT_FOUND" || envelope.Error.Status == "UNREGISTERED":
		permanent = true
	case envelope.Error.Status == "INVALID_ARGUMENT" && strings.Contains(strings.ToLower(message), "registration token"):
		permanent = true
	}
	log.Printf("Warning: FCM returned %d (permanent=%t): %s", resp.StatusCode, permanent, message)
	return false, permanent
}

// doJSON performs req and decodes a JSON response into out. Non-2xx responses
// are an error, but the body is still decoded so callers can read error fields.
func doJSON(client *http.Client, req *http.Request, out any) error {
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, out)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
	}
	return nil
}

// sendTestPush sends a test notification to every registered device and
// reports the outcome for the admin UI.
func (s *Server) sendTestPush(ctx context.Context) (sent, failed int, err error) {
	ps, ok := s.effectivePushSettings()
	if !ok {
		return 0, 0, errors.New("push is unavailable: no database configured")
	}
	if !ps.Enabled {
		return 0, 0, errors.New("push is disabled")
	}
	if !ps.serverConfigured() {
		return 0, 0, errors.New("push is not fully configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data := map[string]string{"type": "test"}
	sent, failed = s.sendFCM(ctx, ps, "Immich Swipe", "Test notification — notifications are working.", data)
	return sent, failed, nil
}
