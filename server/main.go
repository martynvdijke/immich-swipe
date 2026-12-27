package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

// ─── Config ────────────────────────────────────────────────────────────────

// Version is set at build time via -ldflags (e.g. -X main.Version=1.2.5)
var Version = "dev"

// immichHTTPClient bounds all outbound calls to Immich/the IdP so a hung
// upstream cannot tie up a request or login indefinitely.
var immichHTTPClient = &http.Client{Timeout: 30 * time.Second}

type UserConfig struct {
	Name   string
	APIKey string
}

type Config struct {
	ServerURL     string
	ListenAddr    string
	StaticDir     string
	StatsFile     string // optional TRMNL stats persistence path ("" = memory only)
	SessionDBFile string // optional IMMICH_SESSIONS_DB SQLite path ("" = in-memory sessions)
	PublicURL     string // optional SWIPE_PUBLIC_URL override for the OAuth callback base URL ("" = derived from the request)
	SMTPHost      string
	SMTPPort      int
	SMTPUser      string
	SMTPPass      string
	SMTPFrom      string
	SMTPTLS       string // starttls|ssl|none

	// Legal operator identity published on the public /privacy, /terms and
	// /account/delete pages. All optional; empty values fall back to text that
	// does not invent a controller name or contact address.
	LegalControllerName string
	LegalContactEmail   string
	LegalContactAddress string
	LegalHostingRegion  string

	// Demo account (optional). When enabled, the server idempotently ensures a
	// local account with these credentials exists, and the public auth config
	// exposes them so app-store reviewers can sign in without Immich access.
	DemoUserEnabled   bool
	DemoUserName      string
	DemoUserPassword  string
	DemoUserAPIKey    string
	DemoUserServerURL string // "" = fall back to ServerURL
	DemoUserEmail     string

	// MCPToken is the bearer token for the personal MCP endpoint at /api/mcp.
	// Empty disables the endpoint (requests get 401). Read-only tools are always
	// available; mutating tools are opt-in via MCP_WRITES and are scoped to one
	// stored account selected by MCPAccountServerURL + MCPAccountUserName.
	MCPToken            string
	MCPWrites           bool
	MCPAccountServerURL string
	MCPAccountUserName  string

	Users []UserConfig
}

func loadConfig() Config {
	smtpPort := 0
	if v := os.Getenv("SMTP_PORT"); v != "" {
		if n, err := fmt.Sscanf(v, "%d", &smtpPort); n == 0 || err != nil {
			smtpPort = 0
		}
	}
	cfg := Config{
		ListenAddr:    getEnv("LISTEN_ADDR", ":8080"),
		StaticDir:     getEnv("STATIC_DIR", "./dist"),
		ServerURL:     os.Getenv("IMMICH_SERVER_URL"),
		StatsFile:     os.Getenv("TRMNL_STATS_FILE"),
		SessionDBFile: os.Getenv("IMMICH_SESSIONS_DB"),
		PublicURL:     os.Getenv("SWIPE_PUBLIC_URL"),
		SMTPHost:      os.Getenv("SMTP_HOST"),
		SMTPPort:      smtpPort,
		SMTPUser:      os.Getenv("SMTP_USER"),
		SMTPPass:      os.Getenv("SMTP_PASS"),
		SMTPFrom:      os.Getenv("SMTP_FROM"),
		SMTPTLS:       strings.ToLower(strings.TrimSpace(getEnv("SMTP_TLS", ""))),

		LegalControllerName: strings.TrimSpace(os.Getenv("LEGAL_CONTROLLER_NAME")),
		LegalContactEmail:   strings.TrimSpace(os.Getenv("LEGAL_CONTACT_EMAIL")),
		LegalContactAddress: strings.TrimSpace(os.Getenv("LEGAL_CONTACT_ADDRESS")),
		LegalHostingRegion:  strings.TrimSpace(os.Getenv("LEGAL_HOSTING_REGION")),

		DemoUserEnabled:   envBool("DEMO_USER_ENABLED", false),
		DemoUserName:      getEnv("DEMO_USER_NAME", "demo"),
		DemoUserPassword:  getEnv("DEMO_USER_PASSWORD", "demo"),
		DemoUserAPIKey:    strings.TrimSpace(os.Getenv("DEMO_USER_API_KEY")),
		DemoUserServerURL: strings.TrimSpace(os.Getenv("DEMO_USER_SERVER_URL")),
		DemoUserEmail:     strings.TrimSpace(os.Getenv("DEMO_USER_EMAIL")),

		MCPToken:            strings.TrimSpace(os.Getenv("MCP_TOKEN")),
		MCPWrites:           envMCPWritesEnabled(os.Getenv("MCP_WRITES")),
		MCPAccountServerURL: strings.TrimSpace(os.Getenv("MCP_ACCOUNT_SERVER_URL")),
		MCPAccountUserName:  strings.TrimSpace(os.Getenv("MCP_ACCOUNT_USER_NAME")),
	}
	for i := 1; ; i++ {
		// Primary naming: IMMICH_API_KEY_<N>_NAME / IMMICH_API_KEY_<N>_KEY
		name := os.Getenv(fmt.Sprintf("IMMICH_API_KEY_%d_NAME", i))
		key := os.Getenv(fmt.Sprintf("IMMICH_API_KEY_%d_KEY", i))

		// Fallback naming: IMMICH_USER_<N>_NAME / IMMICH_USER_<N>_API_KEY
		if name == "" {
			name = os.Getenv(fmt.Sprintf("IMMICH_USER_%d_NAME", i))
		}
		if key == "" {
			key = os.Getenv(fmt.Sprintf("IMMICH_USER_%d_API_KEY", i))
		}

		if name == "" || key == "" {
			break
		}
		cfg.Users = append(cfg.Users, UserConfig{Name: name, APIKey: key})
	}
	return cfg
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envBool parses a permissive boolean environment variable.
func envBool(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return fallback
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// envMCPWritesEnabled parses the opt-in MCP_WRITES gate. Only the explicit
// truthy values 1, true, yes and enabled (case-insensitive) enable writes.
func envMCPWritesEnabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "enabled":
		return true
	default:
		return false
	}
}

// ─── Session Store ─────────────────────────────────────────────────────────

type AuthMode string

const (
	AuthModeAPIKey      AuthMode = "apiKey"
	AuthModeAccessToken AuthMode = "accessToken"
)

type Session struct {
	UserName    string
	ServerURL   string
	ExpiresAt   time.Time
	Mode        AuthMode
	APIKey      string // set when Mode == AuthModeAPIKey
	AccessToken string // set when Mode == AuthModeAccessToken
	UserEmail   string
	UserID      string
}

// sessionTTL is the sliding session lifetime: every authenticated request
// extends the session by this amount.
const sessionTTL = 24 * time.Hour

// SessionStore keeps sessions in an in-memory map (the hot read path). When a
// database file path is configured, every mutation is additionally written
// through to a SQLite database so sessions survive server restarts.
type SessionStore struct {
	mu       sync.RWMutex
	sessions map[string]*Session
	db       *sql.DB // nil = in-memory only
	dbPath   string
}

const sessionsSchema = `
CREATE TABLE IF NOT EXISTS sessions (
	token        TEXT PRIMARY KEY,
	user_name    TEXT NOT NULL,
	server_url   TEXT NOT NULL,
	mode         TEXT NOT NULL,
	api_key      TEXT,
	access_token TEXT,
	user_email   TEXT,
	user_id      TEXT,
	expires_at   INTEGER NOT NULL
);`

// NewSessionStore returns a session store. When dbPath is non-empty it opens
// (creating if needed) a SQLite database, migrates the schema, purges expired
// rows, and restores all remaining sessions into memory. Any database error is
// logged and degrades to in-memory only — the server must keep working.
func NewSessionStore(dbPath string) *SessionStore {
	s := &SessionStore{sessions: make(map[string]*Session), dbPath: dbPath}
	if dbPath == "" {
		return s
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		log.Printf("Warning: cannot open session database %s: %v (continuing in-memory)", dbPath, err)
		return s
	}
	if err := db.Ping(); err != nil {
		log.Printf("Warning: cannot reach session database %s: %v (continuing in-memory)", dbPath, err)
		db.Close()
		return s
	}
	if _, err := db.Exec(sessionsSchema); err != nil {
		log.Printf("Warning: cannot migrate session database %s: %v (continuing in-memory)", dbPath, err)
		db.Close()
		return s
	}
	s.db = db

	// Startup restore + purge: load non-expired sessions, drop expired rows.
	now := time.Now().Unix()
	rows, err := db.Query(`SELECT token, user_name, server_url, mode, api_key, access_token, user_email, user_id, expires_at FROM sessions`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var (
				token, userName, serverURL, mode       string
				apiKey, accessToken, userEmail, userID sql.NullString
				expiresAt                              int64
			)
			if err := rows.Scan(&token, &userName, &serverURL, &mode, &apiKey, &accessToken, &userEmail, &userID, &expiresAt); err != nil {
				log.Printf("Warning: skipping malformed session row: %v", err)
				continue
			}
			if expiresAt <= now {
				continue // expired; purged below
			}
			session := &Session{
				UserName:    userName,
				ServerURL:   serverURL,
				Mode:        AuthMode(mode),
				APIKey:      apiKey.String,
				AccessToken: accessToken.String,
				UserEmail:   userEmail.String,
				UserID:      userID.String,
				ExpiresAt:   time.Unix(expiresAt, 0),
			}
			if session.Mode != AuthModeAPIKey && session.Mode != AuthModeAccessToken {
				log.Printf("Warning: skipping session row with unknown mode %q", mode)
				continue
			}
			s.sessions[token] = session
		}
	} else {
		log.Printf("Warning: cannot read session database %s: %v (continuing with empty store)", dbPath, err)
	}
	if _, err := db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now); err != nil {
		log.Printf("Warning: cannot purge expired sessions from %s: %v", dbPath, err)
	}
	return s
}

// Close releases the underlying database handle, if any.
func (s *SessionStore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		s.db.Close()
		s.db = nil
	}
}

// persistExpiry writes the session's current expiry to the database. Failures
// are logged and ignored: the session stays valid in memory for the process
// lifetime, it just may not survive the next restart.
func (s *SessionStore) persistExpiry(token string, expiresAt time.Time) {
	if s.db == nil {
		return
	}
	if _, err := s.db.Exec(`UPDATE sessions SET expires_at = ? WHERE token = ?`, expiresAt.Unix(), token); err != nil {
		log.Printf("Warning: cannot persist session expiry for %s…: %v", token[:12], err)
	}
}

func (s *SessionStore) CreateAPIKey(userName, apiKey, serverURL string) string {
	token := generateToken()
	now := time.Now().Add(sessionTTL)
	s.mu.Lock()
	s.sessions[token] = &Session{
		UserName:  userName,
		APIKey:    apiKey,
		ServerURL: serverURL,
		Mode:      AuthModeAPIKey,
		ExpiresAt: now,
	}
	s.mu.Unlock()
	s.insertRow(token, &Session{
		UserName:  userName,
		APIKey:    apiKey,
		ServerURL: serverURL,
		Mode:      AuthModeAPIKey,
		ExpiresAt: now,
	})
	return token
}

func (s *SessionStore) CreateAccessToken(userName, accessToken, serverURL, userEmail, userID string) string {
	token := generateToken()
	now := time.Now().Add(sessionTTL)
	s.mu.Lock()
	s.sessions[token] = &Session{
		UserName:    userName,
		AccessToken: accessToken,
		ServerURL:   serverURL,
		Mode:        AuthModeAccessToken,
		UserEmail:   userEmail,
		UserID:      userID,
		ExpiresAt:   now,
	}
	s.mu.Unlock()
	s.insertRow(token, &Session{
		UserName:    userName,
		AccessToken: accessToken,
		ServerURL:   serverURL,
		Mode:        AuthModeAccessToken,
		UserEmail:   userEmail,
		UserID:      userID,
		ExpiresAt:   now,
	})
	return token
}

// insertRow writes a session row to the database (INSERT OR REPLACE so
// re-created tokens overwrite stale rows). Failures degrade to in-memory.
func (s *SessionStore) insertRow(token string, session *Session) {
	if s.db == nil {
		return
	}
	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO sessions (token, user_name, server_url, mode, api_key, access_token, user_email, user_id, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		token,
		session.UserName,
		session.ServerURL,
		string(session.Mode),
		nullIfEmpty(session.APIKey),
		nullIfEmpty(session.AccessToken),
		nullIfEmpty(session.UserEmail),
		nullIfEmpty(session.UserID),
		session.ExpiresAt.Unix(),
	)
	if err != nil {
		log.Printf("Warning: cannot persist session %s…: %v", token[:12], err)
	}
}

func nullIfEmpty(v string) interface{} {
	if v == "" {
		return nil
	}
	return v
}

func (s *SessionStore) Get(token string) (*Session, bool) {
	s.mu.RLock()
	session, ok := s.sessions[token]
	s.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if time.Now().After(session.ExpiresAt) {
		s.mu.Lock()
		delete(s.sessions, token)
		s.mu.Unlock()
		s.deleteRow(token)
		return nil, false
	}
	// Sliding expiration
	s.mu.Lock()
	session.ExpiresAt = time.Now().Add(sessionTTL)
	s.mu.Unlock()
	s.persistExpiry(token, session.ExpiresAt)
	return session, true
}

// Find returns the most recent live session for a server/user pair. It is
// used by the multi-person switcher, which never sees raw session tokens.
func (s *SessionStore) Find(serverURL, userName string) (string, *Session, bool) {
	now := time.Now()
	s.mu.RLock()
	var bestToken string
	var bestExpiry time.Time
	for token, session := range s.sessions {
		if session.ServerURL != serverURL || session.UserName != userName {
			continue
		}
		if now.After(session.ExpiresAt) {
			continue
		}
		if session.ExpiresAt.After(bestExpiry) {
			bestToken, bestExpiry = token, session.ExpiresAt
		}
	}
	s.mu.RUnlock()
	if bestToken == "" {
		return "", nil, false
	}
	session, ok := s.Get(bestToken)
	if !ok {
		return "", nil, false
	}
	return bestToken, session, true
}

func (s *SessionStore) Delete(token string) {
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
	s.deleteRow(token)
}

// SessionsFor returns copies of every live session belonging to one
// (serverURL, userName) identity. It is used by account export (metadata only)
// and by account deletion to revoke credentials before the rows disappear.
func (s *SessionStore) SessionsFor(serverURL, userName string) []*Session {
	now := time.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Session, 0)
	for _, session := range s.sessions {
		if session.ServerURL != serverURL || session.UserName != userName {
			continue
		}
		if now.After(session.ExpiresAt) {
			continue
		}
		copied := *session
		out = append(out, &copied)
	}
	return out
}

// DeleteAllFor removes every in-memory and persisted session for one
// (serverURL, userName) identity and returns how many were deleted.
func (s *SessionStore) DeleteAllFor(serverURL, userName string) int {
	s.mu.Lock()
	deleted := 0
	for token, session := range s.sessions {
		if session.ServerURL == serverURL && session.UserName == userName {
			delete(s.sessions, token)
			deleted++
		}
	}
	s.mu.Unlock()
	if s.db != nil {
		if _, err := s.db.Exec(`DELETE FROM sessions WHERE server_url = ? AND user_name = ?`, serverURL, userName); err != nil {
			log.Printf("Warning: cannot delete sessions for %q: %v", userName, err)
		}
	}
	return deleted
}

func (s *SessionStore) deleteRow(token string) {
	if s.db == nil {
		return
	}
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE token = ?`, token); err != nil {
		log.Printf("Warning: cannot delete session %s… from database: %v", token[:12], err)
	}
}

func (s *SessionStore) Cleanup() {
	s.mu.Lock()
	now := time.Now()
	for token, session := range s.sessions {
		if now.After(session.ExpiresAt) {
			delete(s.sessions, token)
		}
	}
	s.mu.Unlock()
	if s.db == nil {
		return
	}
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now.Unix()); err != nil {
		log.Printf("Warning: cannot purge expired sessions: %v", err)
	}
}

func generateToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("failed to generate token: %v", err))
	}
	return hex.EncodeToString(b)
}

// ─── Server ────────────────────────────────────────────────────────────────

type Server struct {
	config     Config
	session    *SessionStore
	accounts   *AccountStore
	stats      *StatsStore
	audit      *AuditStore
	deviceAuth *DeviceAuthStore
	castLinks  *CastLinkStore
	transport  http.RoundTripper // optional instrumented transport for the reverse proxy
	// In-progress OAuth logins (state -> pending) and single-use browser
	// handoff codes (code -> session), both short-lived and in-memory only.
	oauthMu      sync.Mutex
	oauthPending map[string]oauthPending
	oauthCodes   map[string]oauthCode

	// Cached FCM OAuth2 access token (minted from the admin-configured
	// service account). Guarded by pushMu.
	pushMu         sync.Mutex
	fcmToken       string
	fcmTokenExpiry time.Time
}

func NewServer(cfg Config) *Server {
	s := &Server{
		config:       cfg,
		stats:        NewStatsStore(cfg.StatsFile),
		oauthPending: make(map[string]oauthPending),
		oauthCodes:   make(map[string]oauthCode),
	}
	// Sessions and accounts share one SQLite handle (both nil when running
	// in-memory); the account store migrates env-configured users into
	// accounts so existing users keep working.
	s.session = NewSessionStore(cfg.SessionDBFile)
	s.accounts = NewAccountStore(s.session.db, cfg.Users, cfg.ServerURL)
	s.deviceAuth = NewDeviceAuthStore(s.session.db)
	s.castLinks = NewCastLinkStore()
	s.ensureDemoAccount()
	// Push settings and device tokens share the same SQLite handle. Without a
	// database push is unavailable rather than lost on restart.
	ensurePushTables(s.session.db)
	// Account and operation audit trail: shares the sessions/accounts SQLite
	// handle and falls back to an in-memory list when no database is set.
	ensureAuditTable(s.session.db)
	s.audit = NewAuditStore(s.session.db)
	// Restore persisted stats on startup when a stats file is configured.
	// On any file error we log a warning and continue with in-memory only.
	if cfg.StatsFile != "" {
		if err := s.stats.LoadFromFile(cfg.StatsFile); err != nil {
			log.Printf("Warning: cannot load stats file %s: %v (continuing in-memory)", cfg.StatsFile, err)
		}
	}
	return s
}

// ServeHTTP wraps dispatch with the audit fallback: every mutating request
// that no handler explicitly audited gets a generic http.<method>.<route> row
// after the response, including failed and denied attempts.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	state := &auditRequestState{}
	aw := &auditResponseWriter{ResponseWriter: w}
	ctx := context.WithValue(r.Context(), auditStateKey{}, state)
	ctx = context.WithValue(ctx, auditWriterKey{}, aw)
	r = r.WithContext(ctx)

	s.serveHTTP(aw, r)

	if !isAuditMutatingMethod(r.Method) || state.isRecorded() {
		return
	}
	rec := &auditRecord{Action: fallbackAuditAction(r), EntityType: "route", EntityID: normalizeAuditRoute(r.URL.Path)}
	if r.URL.Path == "/api/mcp" {
		// The personal MCP endpoint authenticates with its own bearer token,
		// never a Swipe session.
		rec.ActorType = "api_token"
		rec.ActorName = "mcp"
		rec.AuthMethod = "api_token"
	}
	s.recordAudit(r, rec)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	s.setSecurityHeaders(w)

	// CSRF protection for cookie-authenticated mutations. Safe methods are
	// untouched; legacy Bearer-only clients (no cookies) keep working.
	// The OAuth callback is exempt: it is a cross-site form_post/redirect from
	// the IdP, protected by the single-use state + PKCE instead.
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions &&
		path != "/api/auth/oauth/callback" && path != "/api/mcp" && !isDeviceCSRFExemptPath(path) {
		if !s.allowUnsafeRequest(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid or missing CSRF token", "code": "csrf_failed"})
			return
		}
	}

	switch {
	case path == "/api/health":
		s.healthHandler(w, r)

	case path == "/api/auth/login":
		s.loginHandler(w, r)

	case path == "/api/auth/logout":
		s.logoutHandler(w, r)

	case path == "/api/auth/config":
		s.configHandler(w, r)

	case path == "/api/auth/oauth/start":
		s.oauthStartHandler(w, r)

	case path == "/api/auth/oauth/callback":
		s.oauthCallbackHandler(w, r)

	case path == "/api/auth/oauth/finish":
		s.oauthFinishHandler(w, r)

	case path == "/auth/device/start" || path == "/api/auth/device/start":
		s.deviceStartHandler(w, r)

	case path == "/auth/device/poll" || path == "/api/auth/device/poll":
		s.devicePollHandler(w, r)

	case path == "/auth/device":
		s.devicePageHandler(w, r)

	case path == "/auth/device/approve":
		s.deviceApproveHandler(w, r)

	case path == "/auth/device/deny":
		s.deviceDenyHandler(w, r)

	case path == "/oauth/mobile":
		s.oauthMobileHandler(w, r)

	case path == "/api/auth/account":
		if r.Method == http.MethodDelete {
			s.authMiddleware(http.HandlerFunc(s.deleteAccountHandler)).ServeHTTP(w, r)
		} else {
			s.authMiddleware(http.HandlerFunc(s.accountHandler)).ServeHTTP(w, r)
		}

	case path == "/api/auth/account/export":
		s.authMiddleware(http.HandlerFunc(s.exportAccountHandler)).ServeHTTP(w, r)

	case path == "/api/auth/account/apikey":
		s.authMiddleware(http.HandlerFunc(s.apiKeyHandler)).ServeHTTP(w, r)

	case path == "/api/auth/forgot-password":
		s.forgotPasswordHandler(w, r)

	case path == "/api/auth/reset-password":
		s.resetPasswordHandler(w, r)

	case path == "/api/auth/account/email":
		s.authMiddleware(http.HandlerFunc(s.accountEmailHandler)).ServeHTTP(w, r)

	case path == "/api/auth/session":
		s.authMiddleware(http.HandlerFunc(s.sessionInfoHandler)).ServeHTTP(w, r)

	case path == "/api/auth/session/activate":
		s.sessionActivateHandler(w, r)

	case path == "/api/auth/session/adopt":
		s.sessionAdoptHandler(w, r)

	case path == "/api/admin/audit":
		s.authMiddleware(http.HandlerFunc(s.auditLogHandler)).ServeHTTP(w, r)

	case path == "/api/admin/email/test":
		s.authMiddleware(http.HandlerFunc(s.emailTestHandler)).ServeHTTP(w, r)

	case path == "/api/admin/email":
		if r.Method == http.MethodGet {
			s.authMiddleware(http.HandlerFunc(s.emailSettingsGetHandler)).ServeHTTP(w, r)
		} else {
			s.authMiddleware(http.HandlerFunc(s.emailSettingsPutHandler)).ServeHTTP(w, r)
		}

	case path == "/api/legal":
		s.legalConfigHandler(w, r)

	case path == "/api/otel-settings":
		// Public: the mobile app reads the collector endpoint before login.
		s.otelSettingsHandler(w, r)

	case path == "/api/push/config":
		// Public: only the Firebase client options, which are public by nature.
		s.pushConfigHandler(w, r)

	case path == "/api/push/devices":
		s.authMiddleware(http.HandlerFunc(s.pushDevicesHandler)).ServeHTTP(w, r)

	case path == "/api/admin/push":
		if r.Method == http.MethodGet {
			s.authMiddleware(http.HandlerFunc(s.pushSettingsGetHandler)).ServeHTTP(w, r)
		} else {
			s.authMiddleware(http.HandlerFunc(s.pushSettingsPutHandler)).ServeHTTP(w, r)
		}

	case path == "/api/admin/push/test":
		s.authMiddleware(http.HandlerFunc(s.pushTestHandler)).ServeHTTP(w, r)

	case path == "/api/trmnl/stats":
		// Public Trmnl e-ink polling endpoint. Registered before the /api/
		// proxy catch-all so it is served locally and never proxied to Immich.
		s.trmnlStatsHandler(w, r)

	case path == "/api/mcp":
		// Read-only personal MCP endpoint. Authenticated by its own MCP_TOKEN
		// bearer (never a Swipe session) and registered before the /api/ proxy
		// catch-all so it is served locally and never proxied to Immich.
		s.mcpHandler(w, r)

	case path == "/api/cast/media-links":
		// Authenticated mint for a short-lived public cast capability URL.
		// Registered before the /api/ proxy catch-all so it is served locally.
		s.authMiddleware(http.HandlerFunc(s.castMediaLinkHandler)).ServeHTTP(w, r)

	case strings.HasPrefix(path, "/cast/media/"):
		// Public, capability-token-gated cast media stream (no swipe session
		// cookie needed; Chromecast fetches it directly).
		s.castMediaProxyHandler(w, r)

	case strings.HasPrefix(path, "/api/"):
		s.authMiddleware(http.HandlerFunc(s.proxyHandler)).ServeHTTP(w, r)

	default:
		s.staticHandler(w, r)
	}
}

// ─── Health ────────────────────────────────────────────────────────────────

func (s *Server) healthHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ─── Config ────────────────────────────────────────────────────────────────

func (s *Server) configHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	oauthEnabled, oauthButtonText := s.immichOAuthConfig(s.config.ServerURL)

	csrfToken := s.ensureCSRFCookie(w, r)

	payload := map[string]interface{}{
		"defaultServerUrl": s.config.ServerURL,
		"version":          Version,
		"oauthEnabled":     oauthEnabled,
		"oauthButtonText":  oauthButtonText,
		"csrfToken":        csrfToken,
	}
	// Demo credentials are intentionally public (Play reviewers need them).
	// The API key is never exposed.
	if serverURL, userName, password, ok := s.config.demoCredentials(); ok {
		payload["demoEnabled"] = true
		payload["demoUserName"] = userName
		payload["demoPassword"] = password
		payload["demoServerUrl"] = serverURL
	}

	writeJSON(w, http.StatusOK, payload)
}

// ─── Session helpers ───────────────────────────────────────────────────────

// sessionPayload is the non-secret identity returned to the SPA. Session
// tokens live only in the HttpOnly cookie.
func sessionPayload(session *Session) map[string]interface{} {
	return map[string]interface{}{
		"userName":  session.UserName,
		"serverUrl": session.ServerURL,
		"mode":      string(session.Mode),
	}
}

// sessionInfoHandler reports the identity behind the current cookie/Bearer
// session so the SPA can drop stale local metadata after a restart or expiry.
func (s *Server) sessionInfoHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	session := sessionFromContext(r.Context())
	if session == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no session"})
		return
	}
	writeJSON(w, http.StatusOK, sessionPayload(session))
}

// sessionActivateHandler switches the browser's active session cookie to a
// locally remembered identity (the multi-person session UX). No token is
// returned; the server finds the stored session for that identity.
func (s *Server) sessionActivateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		UserName  string `json:"userName"`
		ServerURL string `json:"serverUrl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if req.UserName == "" || req.ServerURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "userName and serverUrl are required"})
		return
	}
	token, session, ok := s.session.Find(req.ServerURL, req.UserName)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "session expired", "code": "session_expired"})
		return
	}
	s.setSessionCookie(w, r, token)
	writeJSON(w, http.StatusOK, sessionPayload(session))
}

// sessionAdoptHandler migrates a pre-cookie (localStorage) session token into
// the HttpOnly cookie. The token itself is the credential; the CSRF check
// applied by ServeHTTP prevents a cross-site page from planting a session.
func (s *Server) sessionAdoptHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "token is required"})
		return
	}
	session, ok := s.session.Get(req.Token)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired session"})
		return
	}
	s.setSessionCookie(w, r, req.Token)
	writeJSON(w, http.StatusOK, sessionPayload(session))
}

// ─── Trmnl Stats ───────────────────────────────────────────────────────────

// trmnlStatsHandler serves the public Trmnl e-ink polling endpoint. It is
// unauthenticated on purpose (Trmnl devices have no Immich session) and only
// exposes aggregate keep/delete counters, never credentials or asset data.
func (s *Server) trmnlStatsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	kept, deleted, users, updatedAt := s.stats.Snapshot()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"keptCount":    kept,
		"deletedCount": deleted,
		"totalCount":   kept + deleted,
		"serverUrl":    s.config.ServerURL,
		"updatedAt":    updatedAt.Format(time.RFC3339),
		"users":        users,
	})
}

// ─── Auth ──────────────────────────────────────────────────────────────────

func (s *Server) loginHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot read request body"})
		s.recordAudit(r, &auditRecord{Action: "auth.login.failure", AuthMethod: "password", Outcome: "failure", HTTPStatus: http.StatusBadRequest, Metadata: map[string]any{"reason": "body_unreadable"}})
		return
	}
	defer r.Body.Close()

	var req struct {
		UserName  string `json:"userName"`
		APIKey    string `json:"apiKey"`
		ServerURL string `json:"serverUrl"`
		Password  string `json:"password"`
		Create    bool   `json:"create"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		s.recordAudit(r, &auditRecord{Action: "auth.login.failure", AuthMethod: "password", Outcome: "failure", HTTPStatus: http.StatusBadRequest, Metadata: map[string]any{"reason": "invalid_json"}})
		return
	}

	hasUserName := req.UserName != ""
	hasPassword := req.Password != ""

	// Only two login methods exist: local Swipe account (userName + password,
	// optionally creating the account) and Immich OAuth/SSO (separate routes).
	if req.Create {
		if !hasUserName || !hasPassword {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "userName and password are required to create an account"})
			s.recordAudit(r, &auditRecord{Action: "auth.login.failure", AuthMethod: "password", Outcome: "failure", HTTPStatus: http.StatusBadRequest, ActorUsername: req.UserName, Metadata: map[string]any{"reason": "missing_credentials", "create": true}})
			return
		}
		s.loginWithAccountCreate(w, r, req.UserName, req.Password, req.APIKey, req.ServerURL)
		return
	}

	if hasUserName && hasPassword {
		s.loginWithAccount(w, r, req.UserName, req.Password, req.ServerURL)
		return
	}

	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported login method; sign in with a user name and password or use SSO"})
	s.recordAudit(r, &auditRecord{Action: "auth.login.failure", AuthMethod: "none", Outcome: "failure", HTTPStatus: http.StatusBadRequest, ActorUsername: req.UserName, Metadata: map[string]any{"reason": "unsupported_method"}})
}

// loginWithAccount authenticates against the local accounts table: the
// userName/password pair must match an existing account. The account's Immich
// API key is NOT validated here — it may legitimately be empty until the
// person sets it in Settings. Never logs the password.
func (s *Server) loginWithAccount(w http.ResponseWriter, r *http.Request, userName, password, serverURL string) {
	rec := &auditRecord{
		Action:        "auth.login.failure",
		ActorType:     "anonymous",
		ActorUsername: userName,
		ActorName:     userName,
		AuthMethod:    "password",
		EntityType:    "user",
		EntityID:      userName,
		Outcome:       "failure",
	}
	defer s.recordAudit(r, rec)

	if serverURL == "" {
		serverURL = s.config.ServerURL
	}
	if serverURL == "" {
		rec.Metadata = map[string]any{"reason": "no_server_url"}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no server URL configured"})
		return
	}

	account, ok := s.accounts.VerifyPassword(serverURL, userName, password)
	if !ok {
		reason := "invalid_password"
		if _, exists := s.accounts.Get(serverURL, userName); !exists {
			reason = "unknown_user"
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown user", "code": "unknown_user"})
		} else if !s.accounts.HasPassword(serverURL, userName) {
			reason = "password_not_set"
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no password set for this account", "code": "password_not_set"})
		} else {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid password", "code": "invalid_password"})
		}
		rec.Metadata = map[string]any{"reason": reason}
		return
	}

	token := s.session.CreateAPIKey(account.UserName, account.APIKey, serverURL)
	s.setSessionCookie(w, r, token)
	s.ensureCSRFCookie(w, r)
	log.Printf("Login: mode=apiKey user=%q session=%s…", account.UserName, token[:12])
	rec.Action = "auth.login.success"
	rec.ActorType = "user"
	rec.ActorUsername = account.UserName
	rec.ActorName = account.UserName
	rec.Outcome = ""
	rec.Metadata = map[string]any{"mode": string(AuthModeAPIKey), "server_host": redactServerLog(serverURL)}
	rec.Summary = account.UserName + " signed in with password"
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"token":     token,
		"userName":  account.UserName,
		"serverUrl": serverURL,
		"mode":      "apiKey",
		"hasApiKey": account.APIKey != "",
	})
}

// loginWithAccountCreate creates or claims a local account in one step from
// the login page: userName + password (+ optional Immich API key). The API key
// is optional — a new account can be created without one and have it set later
// in Settings. Claim rules:
//   - the name already has a password   → reject (password changes live in Settings)
//   - the name exists without password  → only the API key bound to the account
//     (e.g. a migrated env user) may claim it; a foreign key is rejected
//   - the name is new                    → a provided API key is validated against Immich
//
// Never logs the password or the API key.
func (s *Server) loginWithAccountCreate(w http.ResponseWriter, r *http.Request, userName, password, apiKey, serverURL string) {
	rec := &auditRecord{
		Action:        "auth.login.failure",
		ActorType:     "anonymous",
		ActorUsername: userName,
		ActorName:     userName,
		AuthMethod:    "password",
		EntityType:    "user",
		EntityID:      userName,
		Outcome:       "failure",
	}
	defer s.recordAudit(r, rec)
	if len(password) < 8 {
		rec.Metadata = map[string]any{"reason": "weak_password", "create": true}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters", "code": "weak_password"})
		return
	}
	if serverURL == "" {
		serverURL = s.config.ServerURL
	}
	if serverURL == "" {
		rec.Metadata = map[string]any{"reason": "no_server_url", "create": true}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no server URL configured"})
		return
	}

	claimed := false
	if account, exists := s.accounts.Get(serverURL, userName); exists {
		claimed = true
		if account.PasswordHash != nil {
			rec.Metadata = map[string]any{"reason": "account_exists", "create": true}
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "this user name already has a password; sign in with it or change it in Settings",
				"code":  "account_exists",
			})
			return
		}
		if account.APIKey != apiKey {
			rec.Metadata = map[string]any{"reason": "invalid_api_key", "create": true}
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "this user name is reserved for another API key",
				"code":  "invalid_api_key",
			})
			return
		}
		// Migrated env user claiming their own account with the bound key.
	} else if apiKey != "" {
		valid, _, err := s.validateAPIKey(serverURL, apiKey)
		if err != nil {
			rec.Metadata = map[string]any{"reason": "immich_unreachable", "create": true}
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot reach Immich server"})
			return
		}
		if !valid {
			rec.Metadata = map[string]any{"reason": "invalid_api_key", "create": true}
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid API key", "code": "invalid_api_key"})
			return
		}
	}

	s.accounts.SetPassword(serverURL, userName, apiKey, password)
	token := s.session.CreateAPIKey(userName, apiKey, serverURL)
	s.setSessionCookie(w, r, token)
	s.ensureCSRFCookie(w, r)
	log.Printf("Login: mode=apiKey (account created/claimed) user=%q session=%s…", userName, token[:12])
	rec.Action = "auth.login.success"
	rec.ActorType = "user"
	rec.Outcome = ""
	rec.Metadata = map[string]any{"mode": string(AuthModeAPIKey), "account_created": true, "account_claimed": claimed, "server_host": redactServerLog(serverURL)}
	rec.Summary = userName + " created a local account and signed in"
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"token":     token,
		"userName":  userName,
		"serverUrl": serverURL,
		"mode":      "apiKey",
		"hasApiKey": apiKey != "",
	})
	s.recordAudit(r, &auditRecord{
		ActorType:     "user",
		ActorUsername: userName,
		ActorName:     userName,
		AuthMethod:    "password",
		Action:        "auth.account.create",
		EntityType:    "user",
		EntityID:      userName,
		Summary:       userName + " created a local account",
		Metadata:      map[string]any{"claimed": claimed, "server_host": redactServerLog(serverURL)},
		Outcome:       "success",
		HTTPStatus:    http.StatusOK,
	})
}

// ─── OAuth / OIDC login (Immich-native SSO) ────────────────────────────────
//
// Immich owns the IdP relationship: swipe only drives Immich's
// POST /api/oauth/authorize + POST /api/oauth/callback flow and converts the
// resulting Immich access token into a swipe accessToken-mode session.
// PKCE verifiers, state, and Immich OAuth cookies never leave the backend;
// the browser handoff uses a single-use code (no tokens in redirect URLs).
//
// # ponytail: in-memory pending/code maps with lazy purge; persist if logins
// regularly span restarts or multiple replicas.

// oauthPending is an in-progress login between /oauth/start and /oauth/callback.
type oauthPending struct {
	CodeVerifier string
	Cookies      []*http.Cookie // immich_oauth_* cookies set by Immich authorize
	ServerURL    string
	RedirectURI  string // exact redirect_uri sent to Immich at start; reused at callback
	Client       string // "" = browser/SPA, "mobile" = in-app WebView handoff
	ExpiresAt    time.Time
}

// oauthCode is a single-use browser handoff for a completed OAuth login.
type oauthCode struct {
	Token     string // swipe session token (not the Immich access token)
	UserName  string
	ServerURL string
	ExpiresAt time.Time
}

const (
	oauthPendingTTL = 15 * time.Minute
	oauthCodeTTL    = 5 * time.Minute
)

// immichOAuthConfig reports whether the Immich server has OAuth enabled.
// Unreachable or unconfigured servers report disabled (fail closed).
func (s *Server) immichOAuthConfig(serverURL string) (enabled bool, buttonText string) {
	if serverURL == "" {
		return false, ""
	}
	targetURL := strings.TrimRight(serverURL, "/") + "/api/public/config"
	req, err := http.NewRequest("GET", targetURL, nil)
	if err != nil {
		return false, ""
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, ""
	}
	var cfg struct {
		OAuth struct {
			Enabled    bool   `json:"enabled"`
			ButtonText string `json:"buttonText"`
		} `json:"oauth"`
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, ""
	}
	if err := json.Unmarshal(body, &cfg); err != nil {
		return false, ""
	}
	return cfg.OAuth.Enabled, cfg.OAuth.ButtonText
}

// oauthPublicBase is the external base URL of this server, used for the OAuth
// redirect_uri and the post-login browser redirects. Prefers SWIPE_PUBLIC_URL
// (including any configured path prefix); otherwise derives scheme+host from
// the request (honoring X-Forwarded-Proto/Host/Prefix behind reverse proxies).
func (s *Server) oauthPublicBase(r *http.Request) string {
	if s.config.PublicURL != "" {
		return strings.TrimRight(s.config.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = strings.ToLower(strings.TrimSpace(strings.Split(proto, ",")[0]))
	}
	host := r.Host
	if fwdHost := r.Header.Get("X-Forwarded-Host"); fwdHost != "" {
		host = strings.TrimSpace(strings.Split(fwdHost, ",")[0])
	}
	prefix := ""
	if fwdPrefix := r.Header.Get("X-Forwarded-Prefix"); fwdPrefix != "" {
		prefix = strings.TrimSpace(strings.Split(fwdPrefix, ",")[0])
	}
	prefix = strings.TrimRight(prefix, "/")
	if prefix != "" && !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	return scheme + "://" + host + prefix
}

// oauthPostJSON posts a JSON body to Immich, replaying cookies. It returns the
// response body on 200/201, the raw status otherwise. Never logs bodies.
func (s *Server) oauthPostJSON(targetURL string, payload interface{}, cookies []*http.Cookie) (body []byte, status int) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, http.StatusInternalServerError
	}
	req, err := http.NewRequest("POST", targetURL, bytes.NewReader(raw))
	if err != nil {
		return nil, http.StatusInternalServerError
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return nil, 0
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, resp.StatusCode
	}
	return respBody, resp.StatusCode
}

// oauthStartHandler begins an SSO login: it calls Immich authorize with a
// fresh state + PKCE challenge and returns the IdP URL for the browser.
func (s *Server) oauthStartHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	rec := &auditRecord{Action: "auth.oauth.start", ActorType: "anonymous", AuthMethod: "oidc", EntityType: "user"}
	defer s.recordAudit(r, rec)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot read request body"})
		return
	}
	defer r.Body.Close()
	var req struct {
		ServerURL string `json:"serverUrl"`
		Client    string `json:"client"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	serverURL := req.ServerURL
	if serverURL == "" {
		serverURL = s.config.ServerURL
	}
	if serverURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no server URL configured"})
		return
	}

	enabled, _ := s.immichOAuthConfig(serverURL)
	if !enabled {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "OAuth login is not enabled on this Immich server", "code": "oauth_not_enabled"})
		return
	}

	state := generateToken()
	verifierBytes := make([]byte, 32)
	if _, err := rand.Read(verifierBytes); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	redirectURI := s.oauthPublicBase(r) + "/api/auth/oauth/callback"

	raw, err := json.Marshal(map[string]string{
		"redirectUri":   redirectURI,
		"state":         state,
		"codeChallenge": challenge,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	authReq, err := http.NewRequest("POST", strings.TrimRight(serverURL, "/")+"/api/oauth/authorize", bytes.NewReader(raw))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	authReq.Header.Set("Content-Type", "application/json")
	authReq.Header.Set("Accept", "application/json")
	authResp, err := s.httpClient().Do(authReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot reach Immich server"})
		return
	}
	defer authResp.Body.Close()
	respBody, _ := io.ReadAll(authResp.Body)
	if authResp.StatusCode == http.StatusBadRequest {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "OAuth login is not enabled on this Immich server", "code": "oauth_not_enabled"})
		return
	}
	if authResp.StatusCode != http.StatusOK && authResp.StatusCode != http.StatusCreated {
		log.Printf("Immich OAuth authorize failed: status=%d", authResp.StatusCode)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot reach Immich server"})
		return
	}
	var authorize struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(respBody, &authorize); err != nil || authorize.URL == "" {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "unexpected response from Immich"})
		return
	}

	s.oauthMu.Lock()
	now := time.Now()
	for k, p := range s.oauthPending {
		if now.After(p.ExpiresAt) {
			delete(s.oauthPending, k)
		}
	}
	s.oauthPending[state] = oauthPending{
		CodeVerifier: verifier,
		Cookies:      authResp.Cookies(),
		ServerURL:    serverURL,
		RedirectURI:  redirectURI,
		Client:       strings.TrimSpace(req.Client),
		ExpiresAt:    now.Add(oauthPendingTTL),
	}
	s.oauthMu.Unlock()

	log.Printf("OAuth login started: server=%q state=%s…", serverURL, state[:12])
	rec.Summary = "OAuth login started"
	rec.Metadata = map[string]any{"client": strings.TrimSpace(req.Client), "server_host": redactServerLog(serverURL)}
	writeJSON(w, http.StatusOK, map[string]string{"url": authorize.URL, "state": state})
}

// oauthRedirect builds the absolute post-login redirect URL for the handoff
// client: "mobile" WebViews get a static page that does not consume the code,
// everything else gets the SPA's /login route.
func (s *Server) oauthRedirect(r *http.Request, client string, params url.Values) string {
	base := s.oauthPublicBase(r)
	if client == "mobile" {
		return base + "/oauth/mobile?" + params.Encode()
	}
	return base + "/login?" + params.Encode()
}

// oauthErrorParams forwards IdP error fields instead of collapsing every
// failure into an opaque invalid_state.
func oauthErrorParams(values url.Values) url.Values {
	params := url.Values{}
	params.Set("oauthError", values.Get("error"))
	if d := values.Get("error_description"); d != "" {
		params.Set("oauthErrorDescription", d)
	}
	if u := values.Get("error_uri"); u != "" {
		params.Set("oauthErrorUri", u)
	}
	return params
}

// oauthMobileTemplate is a standalone page (no SPA, no API calls, no JS) that
// hands the one-time code back to the in-app WebView without letting the Vue
// app burn it.
var oauthMobileTemplate = template.Must(template.New("oauth-mobile").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<title>Sign-in complete</title>
<style>
  :root { color-scheme: light dark; }
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
         margin: 0; padding: 32px 24px; line-height: 1.5;
         background: #0f172a; color: #e2e8f0; }
  main { max-width: 34rem; margin: 0 auto; }
  h1 { font-size: 1.35rem; margin: 0 0 0.75rem; }
  p { margin: 0.75rem 0; }
  code { display: block; margin: 1.25rem 0; padding: 0.9rem 1rem;
         background: #1e293b; border: 1px solid #334155; border-radius: 8px;
         font-size: 0.95rem; word-break: break-all; }
  .error { color: #fca5a5; }
  .hint { color: #94a3b8; font-size: 0.9rem; }
</style>
</head>
<body>
<main>
  <h1>{{if .Error}}Sign-in failed{{else}}Sign-in complete{{end}}</h1>
  {{if .Error}}
  <p class="error">The identity provider reported an error: <strong>{{.Error}}</strong></p>
  {{if .ErrorDescription}}<p class="error">{{.ErrorDescription}}</p>{{end}}
  <p class="hint">Close this page and try signing in again from the app.</p>
  {{else}}
  <p>Return to the Swipe app to finish signing in. You can close this page.</p>
  <p class="hint">If the app asks for a code, use:</p>
  <code>{{.Code}}</code>
  {{end}}
</main>
</body>
</html>
`))

// oauthMobileHandler serves the mobile handoff page. Public (no auth) because
// it is the IdP-facing WebView landing; the code inside is single-use and
// short-lived, and is never exchanged here.
func (s *Server) oauthMobileHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query()
	data := struct {
		Code             string
		Error            string
		ErrorDescription string
	}{
		Code:             query.Get("code"),
		Error:            query.Get("oauthError"),
		ErrorDescription: query.Get("oauthErrorDescription"),
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := oauthMobileTemplate.Execute(w, data); err != nil {
		log.Printf("Warning: cannot render mobile OAuth page: %v", err)
	}
}

// oauthCallbackHandler handles the IdP redirect (GET redirect or POST
// form_post): it validates state, completes the Immich callback, creates the
// swipe session, and hands the browser a single-use code.
func (s *Server) oauthCallbackHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	redirectStatus := http.StatusFound
	if r.Method == http.MethodPost {
		redirectStatus = http.StatusSeeOther
	}
	rec := &auditRecord{Action: "auth.oauth.callback", ActorType: "anonymous", AuthMethod: "oidc", EntityType: "user", Outcome: "failure"}
	defer s.recordAudit(r, rec)
	fail := func(reason string) {
		rec.Outcome = "failure"
		rec.Metadata = map[string]any{"reason": reason}
		rec.Summary = "OAuth callback failed: " + reason
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		fail("invalid_request")
		http.Redirect(w, r, s.oauthRedirect(r, "", url.Values{"oauthError": {"invalid_request"}}), redirectStatus)
		return
	}
	// Merge the query string and a form_post body into one set of values;
	// both are valid ways for an IdP to deliver the response.
	values := url.Values{}
	for k, vv := range r.URL.Query() {
		values[k] = append(values[k], vv...)
	}
	for k, vv := range r.PostForm {
		values[k] = append(values[k], vv...)
	}

	state := values.Get("state")
	code := values.Get("code")

	// Peek at (do not consume) the pending entry: a transient exchange
	// failure must still be retryable until the entry expires.
	s.oauthMu.Lock()
	pending, ok := s.oauthPending[state]
	if ok && time.Now().After(pending.ExpiresAt) {
		delete(s.oauthPending, state)
		ok = false
	}
	s.oauthMu.Unlock()

	redirect := func(params url.Values) {
		client := ""
		if ok {
			client = pending.Client
		}
		http.Redirect(w, r, s.oauthRedirect(r, client, params), redirectStatus)
	}

	// Forward IdP-reported errors verbatim rather than collapsing them.
	if idpErr := values.Get("error"); idpErr != "" {
		if ok {
			s.oauthMu.Lock()
			delete(s.oauthPending, state)
			s.oauthMu.Unlock()
		}
		fail("idp_error:" + truncateRunes(idpErr, 64))
		redirect(oauthErrorParams(values))
		return
	}

	if !ok || state == "" || code == "" {
		fail("invalid_state")
		redirect(url.Values{"oauthError": {"invalid_state"}})
		return
	}

	// Forward the IdP's exact parameters (query + form body), anchored to the
	// redirect_uri sent to Immich at start. Rebuilding only code+state drops
	// params the IdP sends (e.g. Authelia's RFC 9207 `iss`), which Immich's
	// oauth4webapi rejects as OAUTH_INVALID_RESPONSE; re-deriving the base from
	// this request's headers can differ behind a proxy and break the exchange.
	callbackURL := pending.RedirectURI + "?" + values.Encode()
	respBody, status := s.oauthPostJSON(
		strings.TrimRight(pending.ServerURL, "/")+"/api/oauth/callback",
		map[string]string{"url": callbackURL, "state": state, "codeVerifier": pending.CodeVerifier},
		pending.Cookies,
	)
	if status == 0 {
		log.Printf("Immich OAuth callback failed: unreachable")
		fail("oauth_exchange_failed")
		redirect(url.Values{"oauthError": {"oauth_exchange_failed"}})
		return
	}
	if respBody == nil {
		log.Printf("Immich OAuth callback failed: status=%d", status)
		fail("oauth_exchange_failed")
		redirect(url.Values{"oauthError": {"oauth_exchange_failed"}})
		return
	}
	var loginResult immichLoginResponse
	if err := json.Unmarshal(respBody, &loginResult); err != nil || loginResult.AccessToken == "" {
		log.Printf("Immich OAuth callback returned an unusable response: status=%d", status)
		fail("oauth_exchange_failed")
		redirect(url.Values{"oauthError": {"oauth_exchange_failed"}})
		return
	}

	valid, displayName, err := s.validateAccessToken(pending.ServerURL, loginResult.AccessToken)
	if err != nil || !valid {
		log.Printf("OAuth token validation failed: valid=%v err=%v", valid, err)
		fail("oauth_token_invalid")
		redirect(url.Values{"oauthError": {"oauth_token_invalid"}})
		return
	}
	userName := displayName
	if userName == "" {
		userName = loginResult.Name
	}
	if userName == "" {
		userName = loginResult.UserEmail
	}

	// Persist email on account store if available (for password reset)
	if loginResult.UserEmail != "" {
		// Create or update account email without clobbering password/apiKey
		s.accounts.SetEmail(pending.ServerURL, userName, loginResult.UserEmail)
	}
	token := s.session.CreateAccessToken(userName, loginResult.AccessToken, pending.ServerURL, loginResult.UserEmail, loginResult.UserID)
	oneTime := generateToken()

	// Success: consume the pending state and record the single-use code.
	s.oauthMu.Lock()
	delete(s.oauthPending, state)
	now := time.Now()
	for k, c := range s.oauthCodes {
		if now.After(c.ExpiresAt) {
			delete(s.oauthCodes, k)
		}
	}
	s.oauthCodes[oneTime] = oauthCode{
		Token:     token,
		UserName:  userName,
		ServerURL: pending.ServerURL,
		ExpiresAt: now.Add(oauthCodeTTL),
	}
	s.oauthMu.Unlock()

	log.Printf("Login: mode=accessToken(oauth) user=%q session=%s…", userName, token[:12])
	rec.Outcome = "success"
	rec.ActorType = "user"
	rec.ActorUsername = userName
	rec.ActorName = userName
	rec.EntityID = userName
	rec.Summary = userName + " signed in via Immich SSO"
	rec.Metadata = map[string]any{"client": pending.Client, "server_host": redactServerLog(pending.ServerURL)}
	codeParams := url.Values{"oauthCode": {oneTime}}
	if pending.Client == "mobile" {
		codeParams = url.Values{"code": {oneTime}}
	}
	http.Redirect(w, r, s.oauthRedirect(r, pending.Client, codeParams), redirectStatus)
}

// oauthFinishHandler exchanges a single-use handoff code for the swipe
// session payload the frontend stores via the normal success path.
func (s *Server) oauthFinishHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	rec := &auditRecord{Action: "auth.oauth.finish", ActorType: "anonymous", AuthMethod: "oidc", EntityType: "user"}
	defer s.recordAudit(r, rec)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot read request body"})
		return
	}
	defer r.Body.Close()
	var req struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Code == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid code", "code": "invalid_code"})
		return
	}

	s.oauthMu.Lock()
	entry, ok := s.oauthCodes[req.Code]
	if ok {
		delete(s.oauthCodes, req.Code)
	}
	s.oauthMu.Unlock()
	if !ok || time.Now().After(entry.ExpiresAt) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or expired code", "code": "invalid_code"})
		return
	}

	s.setSessionCookie(w, r, entry.Token)
	s.ensureCSRFCookie(w, r)
	rec.ActorUsername = entry.UserName
	rec.ActorName = entry.UserName
	rec.EntityID = entry.UserName
	rec.Metadata = map[string]any{"server_host": redactServerLog(entry.ServerURL)}
	rec.Summary = entry.UserName + " completed SSO sign-in"
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"token":     entry.Token,
		"userName":  entry.UserName,
		"serverUrl": entry.ServerURL,
		"mode":      "accessToken",
	})
}

// their local account, binding their session's Immich API key to it. Only
// API-key sessions can do this: access tokens are ephemeral and cannot be
// re-validated on later account logins.
func (s *Server) accountHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	rec := &auditRecord{Action: "account.password.change", EntityType: "user"}
	defer s.recordAudit(r, rec)

	session := sessionFromContext(r.Context())
	if session == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no session"})
		return
	}
	if session.Mode != AuthModeAPIKey {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "password accounts are only available for API-key sessions; log in with an Immich API key first",
			"code":  "unsupported_mode",
		})
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot read request body"})
		return
	}
	defer r.Body.Close()

	var req struct {
		Password        string `json:"password"`
		CurrentPassword string `json:"currentPassword"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if len(req.Password) < 8 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters", "code": "weak_password"})
		return
	}

	// Changing an existing password requires the current one.
	if s.accounts.HasPassword(session.ServerURL, session.UserName) {
		if _, ok := s.accounts.VerifyPassword(session.ServerURL, session.UserName, req.CurrentPassword); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "current password required", "code": "current_password_required"})
			return
		}
	}

	s.accounts.SetPassword(session.ServerURL, session.UserName, session.APIKey, req.Password)
	log.Printf("Account: password set for user=%q server=%q", session.UserName, session.ServerURL)
	rec.EntityID = session.UserName
	rec.Metadata = map[string]any{"password_changed": true}
	rec.Summary = session.UserName + " changed their account password"
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// apiKeyHandler stores the Immich API key for the authenticated person's local
// account. API-key sessions only: an access token cannot be re-validated on
// later account logins. The key is validated against Immich before saving.
func (s *Server) apiKeyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	rec := &auditRecord{Action: "account.apikey.update", EntityType: "user"}
	defer s.recordAudit(r, rec)

	session := sessionFromContext(r.Context())
	if session == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no session"})
		return
	}
	if session.Mode != AuthModeAPIKey {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "API keys are only available for local accounts; SSO sessions use Immich access tokens",
			"code":  "unsupported_mode",
		})
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot read request body"})
		return
	}
	defer r.Body.Close()

	var req struct {
		APIKey string `json:"apiKey"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if req.APIKey == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "API key is required", "code": "invalid_api_key"})
		return
	}

	valid, _, err := s.validateAPIKey(session.ServerURL, req.APIKey)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot reach Immich server"})
		return
	}
	if !valid {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid API key", "code": "invalid_api_key"})
		return
	}

	s.accounts.SetAPIKey(session.ServerURL, session.UserName, req.APIKey)
	session.APIKey = req.APIKey
	log.Printf("Account: API key set for user=%q server=%q", session.UserName, session.ServerURL)
	rec.EntityID = session.UserName
	rec.Metadata = map[string]any{"api_key_changed": true}
	rec.Summary = session.UserName + " updated their Immich API key"
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// immichLoginResponse is the subset of Immich's POST /api/auth/login response
// that the OAuth callback needs.
type immichLoginResponse struct {
	AccessToken string `json:"accessToken"`
	Name        string `json:"name"`
	UserEmail   string `json:"userEmail"`
	UserID      string `json:"userId"`
}

func (s *Server) validateAPIKey(serverURL, apiKey string) (valid bool, userName string, err error) {
	return s.validateUserMe(serverURL, func(req *http.Request) {
		req.Header.Set("x-api-key", apiKey)
	})
}

func (s *Server) validateAccessToken(serverURL, accessToken string) (valid bool, userName string, err error) {
	return s.validateUserMe(serverURL, func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	})
}

func (s *Server) validateUserMe(serverURL string, setAuth func(*http.Request)) (valid bool, userName string, err error) {
	base := strings.TrimRight(serverURL, "/")
	targetURL := base + "/api/users/me"

	req, err := http.NewRequest("GET", targetURL, nil)
	if err != nil {
		return false, "", err
	}
	setAuth(req)
	req.Header.Set("Accept", "application/json")

	resp, err := s.httpClient().Do(req)
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, "", nil
	}

	var userInfo struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if body, err := io.ReadAll(resp.Body); err == nil {
		_ = json.Unmarshal(body, &userInfo)
	}

	name := userInfo.Name
	if name == "" {
		name = userInfo.Email
	}
	return true, name, nil
}

func (s *Server) logoutHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	rec := &auditRecord{Action: "auth.logout", EntityType: "user", Outcome: "success"}
	defer s.recordAudit(r, rec)

	token := sessionTokenFromRequest(r)
	if token != "" {
		if session, ok := s.session.Get(token); ok {
			// Best-effort Immich logout for access-token sessions
			if session.Mode == AuthModeAccessToken && session.AccessToken != "" {
				s.immichLogout(session.ServerURL, session.AccessToken)
			}
			rec.ActorUsername = session.UserName
			rec.ActorName = session.UserName
			rec.EntityID = session.UserName
			rec.AuthMethod = sessionAuthMethod(session)
			rec.Summary = session.UserName + " signed out"
			rec.Metadata = map[string]any{"mode": string(session.Mode), "server_host": redactServerLog(session.ServerURL)}
		}
		s.session.Delete(token)
	}
	if rec.Summary == "" {
		rec.Summary = "Sign-out with no active session"
	}

	s.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// immichLogout best-effort calls Immich POST /api/auth/logout. Failures are ignored.
func (s *Server) immichLogout(serverURL, accessToken string) {
	base := strings.TrimRight(serverURL, "/")
	targetURL := base + "/api/auth/logout"
	req, err := http.NewRequest("POST", targetURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := sessionTokenFromRequest(r)
		if token == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid authorization header"})
			return
		}
		session, ok := s.session.Get(token)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired session"})
			return
		}

		ctx := context.WithValue(r.Context(), sessionKey{}, session)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type sessionKey struct{}

func sessionFromContext(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionKey{}).(*Session)
	return s
}

// ─── Proxy ─────────────────────────────────────────────────────────────────

// pendingStats holds counter deltas derived from a countable request body
// before it is forwarded upstream. Deltas are applied only when the upstream
// responds 2xx and at most once per request (design D1/D4).
type pendingStats struct {
	keptDelta    int
	deletedDelta int
	applied      bool

	// Audit detail parsed from the same body (never secrets):
	route      countRoute
	ids        []string
	force      bool
	isFavorite *bool
}

type pendingStatsKey struct{}

// countRoute identifies which (method, path) pair maps to a stats counter.
type countRoute int

const (
	countNone         countRoute = iota
	countTrashDelete             // DELETE /api/assets            -> deleted += len(ids)
	countTrashRestore            // POST  /api/trash/restore/assets -> deleted -= len(ids)
	countAlbumAdd                // PUT   /api/albums/<id>/assets -> kept += len(ids)
	countFavorite                // PUT   /api/assets/<id>        -> kept += 1 (isFavorite:true)
)

func classifyCountRoute(r *http.Request) countRoute {
	switch {
	case r.Method == http.MethodDelete && r.URL.Path == "/api/assets":
		return countTrashDelete
	case r.Method == http.MethodPost && r.URL.Path == "/api/trash/restore/assets":
		return countTrashRestore
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/albums/") && strings.HasSuffix(r.URL.Path, "/assets"):
		return countAlbumAdd
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/assets/"):
		return countFavorite
	default:
		return countNone
	}
}

// countRequestAndRewind inspects countable requests (design D4). For those it
// reads the request body, parses the JSON, rewinds the body with
// io.NopCloser so the upstream receives it byte-identical, and returns the
// pending deltas. It returns nil for non-countable requests, malformed JSON,
// and requests that must not change any counter (e.g. force:true deletes);
// those are still forwarded untouched.
func countRequestAndRewind(r *http.Request) *pendingStats {
	route := classifyCountRoute(r)
	if route == countNone {
		return nil
	}

	// Read and rewind the body unconditionally so upstream behavior is
	// unchanged regardless of whether we can parse it.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))

	var payload struct {
		IDs        []string `json:"ids"`
		Force      *bool    `json:"force"`
		IsFavorite *bool    `json:"isFavorite"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil // malformed bodies never change counters
	}

	pending := &pendingStats{route: route, ids: payload.IDs, force: payload.Force != nil && *payload.Force, isFavorite: payload.IsFavorite}
	switch route {
	case countTrashDelete:
		// Hard deletes (force:true) are not swipe trashes; ignore them.
		if pending.force {
			return pending
		}
		pending.deletedDelta = len(payload.IDs)
	case countTrashRestore:
		pending.deletedDelta = -len(payload.IDs)
	case countAlbumAdd:
		pending.keptDelta = len(payload.IDs)
	case countFavorite:
		if payload.IsFavorite != nil && *payload.IsFavorite {
			pending.keptDelta = 1
		}
	}
	// Always returned for countable routes so the audit trail can name the
	// affected ids even when no counter changes.
	return pending
}

// applyPendingCounts is the proxy ModifyResponse hook: it applies pending
// counter deltas only when the upstream responded 2xx. The pending state is
// marked applied on every invocation so a single request is never counted
// twice, even if the hook were to fire more than once (design D1).
func (s *Server) applyPendingCounts(resp *http.Response) {
	if resp == nil || resp.Request == nil {
		return
	}
	ctx := resp.Request.Context()
	pending, _ := ctx.Value(pendingStatsKey{}).(*pendingStats)
	if pending == nil || pending.applied {
		return
	}
	pending.applied = true

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return
	}
	session := sessionFromContext(ctx)
	if session == nil {
		return
	}
	if pending.keptDelta != 0 {
		s.stats.IncrementKept(session.ServerURL, session.UserName, pending.keptDelta)
	}
	if pending.deletedDelta != 0 {
		s.stats.IncrementDeleted(session.ServerURL, session.UserName, pending.deletedDelta)
	}
}

// proxyAuditRecord describes a proxied Immich mutation. The four swipe actions
// get rich entity detail; every other mutation keeps the generic route-based
// action so nothing is silently unaudited.
func proxyAuditRecord(r *http.Request, session *Session, pending *pendingStats) *auditRecord {
	rec := &auditRecord{
		Action:     fallbackAuditAction(r),
		EntityType: "route",
		EntityID:   normalizeAuditRoute(r.URL.Path),
	}
	route := classifyCountRoute(r)
	if pending != nil && pending.route != countNone {
		route = pending.route
	}
	actor := "unknown"
	if session != nil && session.UserName != "" {
		actor = session.UserName
	}
	switch route {
	case countTrashDelete:
		ids := []string{}
		force := false
		if pending != nil {
			ids = pending.ids
			force = pending.force
		}
		rec.Action = "asset.trash"
		rec.EntityType = "asset"
		rec.EntityID = singleAuditID(ids)
		rec.Metadata = map[string]any{"asset_ids": capAuditIDs(ids), "count": len(ids), "force": force}
		if force {
			rec.Summary = fmt.Sprintf("%s permanently deleted %d asset(s) on Immich", actor, len(ids))
		} else {
			rec.Summary = fmt.Sprintf("%s moved %d asset(s) to Immich trash", actor, len(ids))
		}
	case countTrashRestore:
		ids := []string{}
		if pending != nil {
			ids = pending.ids
		}
		rec.Action = "asset.restore"
		rec.EntityType = "asset"
		rec.EntityID = singleAuditID(ids)
		rec.Metadata = map[string]any{"asset_ids": capAuditIDs(ids), "count": len(ids)}
		rec.Summary = fmt.Sprintf("%s restored %d asset(s) from Immich trash", actor, len(ids))
	case countAlbumAdd:
		ids := []string{}
		if pending != nil {
			ids = pending.ids
		}
		albumID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/albums/"), "/assets")
		rec.Action = "album.asset.add"
		rec.EntityType = "album"
		rec.EntityID = albumID
		rec.Metadata = map[string]any{"album_id": albumID, "asset_ids": capAuditIDs(ids), "count": len(ids)}
		rec.Summary = fmt.Sprintf("%s added %d asset(s) to album %s", actor, len(ids), albumID)
	case countFavorite:
		assetID := strings.TrimPrefix(r.URL.Path, "/api/assets/")
		rec.Action = "asset.update"
		rec.EntityType = "asset"
		rec.EntityID = assetID
		meta := map[string]any{"asset_id": assetID}
		if pending != nil && pending.isFavorite != nil {
			meta["is_favorite"] = *pending.isFavorite
		}
		rec.Metadata = meta
		rec.Summary = fmt.Sprintf("%s updated asset %s", actor, assetID)
	}
	return rec
}

func singleAuditID(ids []string) string {
	if len(ids) == 1 {
		return ids[0]
	}
	return ""
}

func capAuditIDs(ids []string) []string {
	const max = 50
	if len(ids) > max {
		return ids[:max]
	}
	if ids == nil {
		return []string{}
	}
	return ids
}

func (s *Server) proxyHandler(w http.ResponseWriter, r *http.Request) {
	session := sessionFromContext(r.Context())
	if session == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no session"})
		return
	}
	var auditRec *auditRecord
	if isAuditMutatingMethod(r.Method) {
		auditRec = proxyAuditRecord(r, session, nil)
		defer func() { s.recordAudit(r, auditRec) }()
	}

	// Local accounts may exist without an Immich API key (it is set later in
	// Settings). Refresh the session's key from the account store and refuse to
	// proxy until one is present, so the frontend can send the person to
	// Settings. OAuth access-token sessions are unaffected.
	if session.Mode != AuthModeAccessToken {
		if account, ok := s.accounts.Get(session.ServerURL, session.UserName); ok && account.APIKey != "" {
			session.APIKey = account.APIKey
		}
		if session.APIKey == "" {
			writeJSON(w, http.StatusPreconditionRequired, map[string]interface{}{
				"error": "an Immich API key is required for this account",
				"code":  "api_key_required",
			})
			return
		}
	}

	// Inspect countable requests (design D4) and rewind the body so the
	// upstream receives it byte-identical.
	pending := countRequestAndRewind(r)
	if auditRec != nil {
		auditRec = proxyAuditRecord(r, session, pending)
	}

	targetRaw := strings.TrimRight(session.ServerURL, "/")
	target, err := url.Parse(targetRaw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server URL"})
		return
	}

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.Host = target.Host
			// Strip browser auth, then attach session Immich credentials.
			// Never forward the Swipe session Bearer to Immich.
			applySessionAuth(req, session)
		},
		Transport: s.transport,
		ModifyResponse: func(resp *http.Response) error {
			// Success-gated stats counting (design D1).
			s.applyPendingCounts(resp)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("Proxy error: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream request failed"})
		},
	}

	if pending != nil {
		ctx := context.WithValue(r.Context(), pendingStatsKey{}, pending)
		r = r.WithContext(ctx)
	}

	proxy.ServeHTTP(w, r)
}

// ─── Static Files ──────────────────────────────────────────────────────────

func (s *Server) staticHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	cleanPath := filepath.Clean(r.URL.Path)
	staticDir := filepath.Clean(s.config.StaticDir)

	if cleanPath == "/" || cleanPath == "." {
		http.ServeFile(w, r, filepath.Join(staticDir, "index.html"))
		return
	}

	fullPath := filepath.Join(staticDir, cleanPath)

	// Prevent directory traversal
	if !strings.HasPrefix(fullPath, staticDir) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() {
		// SPA fallback
		http.ServeFile(w, r, filepath.Join(staticDir, "index.html"))
		return
	}

	// Cache headers for static assets
	ext := strings.ToLower(filepath.Ext(fullPath))
	switch ext {
	case ".js", ".css", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".woff", ".woff2", ".ico":
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	}

	http.ServeFile(w, r, fullPath)
}

// stripClientAuthHeaders removes browser-supplied auth headers before the
// proxy attaches session credentials. Exported for tests via package-level use.
func stripClientAuthHeaders(req *http.Request) {
	req.Header.Del("Authorization")
	req.Header.Del("x-api-key")
	req.Header.Del("x-immich-user-token")
	req.Header.Del("x-immich-session-token")
	req.Header.Del("x-immich-share-key")
}

// applySessionAuth attaches Immich credentials from the session after stripping
// client auth headers. Used by the proxy Director and unit tests.
func applySessionAuth(req *http.Request, session *Session) {
	stripClientAuthHeaders(req)
	if session == nil {
		return
	}
	switch session.Mode {
	case AuthModeAccessToken:
		req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	default:
		req.Header.Set("x-api-key", session.APIKey)
	}
}

// ─── JSON Helpers ──────────────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

// ─── Main ──────────────────────────────────────────────────────────────────

func main() {
	cfg := loadConfig()
	srv := NewServer(cfg)

	// OpenTelemetry: initializes from OTEL_* env vars and degrades to a noop
	// instance when no OTLP endpoint is configured.
	tel := initTelemetry()
	slog.SetDefault(tel.logger)
	defer tel.shutdown(context.Background())

	// Wrap the server with OTel tracing + metrics middleware when enabled.
	var handler http.Handler = srv
	if !tel.disabled {
		handler = tel.metricsMiddleware(handler)
		handler = tel.middleware(handler)
	}
	srv.transport = tel.proxyTransport

	httpServer := &http.Server{
		Addr:    cfg.ListenAddr,
		Handler: handler,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	// Periodic session cleanup
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			srv.session.Cleanup()
		}
	}()

	go func() {
		log.Printf("Immich Swipe server v%s starting on %s", Version, cfg.ListenAddr)
		log.Printf("  Static dir: %s", cfg.StaticDir)
		log.Printf("  Users configured: %d", len(cfg.Users))
		if cfg.ServerURL != "" {
			log.Printf("  Default Immich URL: %s", cfg.ServerURL)
		}
		if cfg.StatsFile != "" {
			log.Printf("  Trmnl stats persistence: %s", cfg.StatsFile)
		} else {
			log.Printf("  Trmnl stats: in-memory only (no TRMNL_STATS_FILE)")
		}
		if cfg.SessionDBFile != "" {
			log.Printf("  Session persistence: %s", cfg.SessionDBFile)
		} else {
			log.Printf("  Sessions: in-memory only (no IMMICH_SESSIONS_DB; sessions lost on restart)")
		}
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server error: %v", err)
		}
	}()

	<-sigCh
	log.Println("Shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	httpServer.Shutdown(ctx)
	log.Println("Server stopped")
}
