package main

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"sync"
	"time"
)

// Device pairing (RFC 8628-like) constants. A TV/device shows a six-character
// user code; the person approves it on an already signed-in browser and the
// device polls for a fresh normal swipe session.
const (
	deviceUserCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // excludes I, O, 0, 1
	deviceUserCodeLen      = 6
	deviceAuthTTL          = 600 * time.Second
	deviceAuthPollInterval = 2 * time.Second
	deviceAuthCodeInterval = 2 // seconds, sent to clients
	deviceAuthStartPerHour = 10
	deviceAuthStartBurst   = 5
	deviceAuthPollPerMin   = 60
	deviceAuthApproveFails = 10
	deviceAuthApproveWin   = 15 * time.Minute
)

const deviceAuthorizationsSchema = `
CREATE TABLE IF NOT EXISTS device_authorizations (
	device_code_hash TEXT PRIMARY KEY,
	user_code_hash   TEXT NOT NULL UNIQUE,
	device_name      TEXT NOT NULL DEFAULT '',
	ip               TEXT NOT NULL DEFAULT '',
	created_at       INTEGER NOT NULL,
	expires_at       INTEGER NOT NULL,
	user_id          TEXT,
	server_url       TEXT,
	session_mode     TEXT,
	api_key          TEXT,
	access_token     TEXT,
	user_email       TEXT,
	immich_user_id   TEXT,
	account_present  INTEGER NOT NULL DEFAULT 0,
	last_poll_at     INTEGER,
	approved_at      INTEGER,
	denied_at        INTEGER,
	consumed_at      INTEGER
);
CREATE INDEX IF NOT EXISTS idx_device_authorizations_expires_at ON device_authorizations(expires_at);`

type deviceAuthRow struct {
	DeviceCodeHash string
	UserCodeHash   string
	DeviceName     string
	IP             string
	CreatedAt      int64
	ExpiresAt      int64

	// Snapshot of the approving session, used to mint a fresh normal session
	// when the device polls after approval.
	UserName       string
	ServerURL      string
	SessionMode    string
	APIKey         string
	AccessToken    string
	UserEmail      string
	UserID         string
	AccountPresent bool

	LastPollAt int64 // unix nanoseconds (0 = never polled)
	ApprovedAt int64 // unix seconds (0 = NULL)
	DeniedAt   int64 // unix seconds (0 = NULL)
	ConsumedAt int64 // unix seconds (0 = NULL)
}

type deviceApproveParams struct {
	UserName       string
	ServerURL      string
	SessionMode    string
	APIKey         string
	AccessToken    string
	UserEmail      string
	UserID         string
	AccountPresent bool
}

// DeviceAuthStore persists pending device authorizations in memory with
// write-through to SQLite when the server has a session database. Only hashes
// of the device code and user code are ever stored; raw codes are returned once
// to the caller that generated them.
type DeviceAuthStore struct {
	mu   sync.Mutex
	db   *sql.DB
	rows map[string]*deviceAuthRow // keyed by device_code_hash

	rlMu            sync.Mutex
	startHits       map[string][]time.Time
	pollHits        map[string][]time.Time
	approveFailures map[string][]time.Time
}

func NewDeviceAuthStore(db *sql.DB) *DeviceAuthStore {
	st := &DeviceAuthStore{
		db:              db,
		rows:            make(map[string]*deviceAuthRow),
		startHits:       make(map[string][]time.Time),
		pollHits:        make(map[string][]time.Time),
		approveFailures: make(map[string][]time.Time),
	}
	if db != nil {
		if _, err := db.Exec(deviceAuthorizationsSchema); err != nil {
			log.Printf("Warning: cannot migrate device_authorizations: %v (continuing in-memory)", err)
			st.db = nil
		} else {
			st.loadRows()
			st.Cleanup(time.Now())
		}
	}
	return st
}

func (st *DeviceAuthStore) loadRows() {
	rows, err := st.db.Query(`SELECT device_code_hash, user_code_hash, device_name, ip, created_at, expires_at,
		COALESCE(user_id,''), COALESCE(server_url,''), COALESCE(session_mode,''),
		COALESCE(api_key,''), COALESCE(access_token,''), COALESCE(user_email,''), COALESCE(immich_user_id,''),
		account_present, COALESCE(last_poll_at,0), COALESCE(approved_at,0), COALESCE(denied_at,0), COALESCE(consumed_at,0)
		FROM device_authorizations`)
	if err != nil {
		log.Printf("Warning: cannot read device_authorizations: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var r deviceAuthRow
		var accountPresent int
		if err := rows.Scan(&r.DeviceCodeHash, &r.UserCodeHash, &r.DeviceName, &r.IP, &r.CreatedAt, &r.ExpiresAt,
			&r.UserName, &r.ServerURL, &r.SessionMode, &r.APIKey, &r.AccessToken, &r.UserEmail, &r.UserID,
			&accountPresent, &r.LastPollAt, &r.ApprovedAt, &r.DeniedAt, &r.ConsumedAt); err != nil {
			log.Printf("Warning: skipping malformed device authorization row: %v", err)
			continue
		}
		r.AccountPresent = accountPresent != 0
		copy := r
		st.rows[r.DeviceCodeHash] = &copy
	}
}

func (st *DeviceAuthStore) saveRowLocked(row *deviceAuthRow) {
	if st.db == nil {
		return
	}
	accountPresent := 0
	if row.AccountPresent {
		accountPresent = 1
	}
	_, err := st.db.Exec(`INSERT OR REPLACE INTO device_authorizations
		(device_code_hash, user_code_hash, device_name, ip, created_at, expires_at,
		 user_id, server_url, session_mode, api_key, access_token, user_email, immich_user_id,
		 account_present, last_poll_at, approved_at, denied_at, consumed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.DeviceCodeHash, row.UserCodeHash, row.DeviceName, row.IP, row.CreatedAt, row.ExpiresAt,
		nullIfEmpty(row.UserName), nullIfEmpty(row.ServerURL), nullIfEmpty(row.SessionMode),
		nullIfEmpty(row.APIKey), nullIfEmpty(row.AccessToken), nullIfEmpty(row.UserEmail), nullIfEmpty(row.UserID),
		accountPresent, int64OrNull(row.LastPollAt), int64OrNull(row.ApprovedAt), int64OrNull(row.DeniedAt), int64OrNull(row.ConsumedAt))
	if err != nil {
		log.Printf("Warning: cannot persist device authorization: %v", err)
	}
}

func int64OrNull(v int64) interface{} {
	if v == 0 {
		return nil
	}
	return v
}

func (st *DeviceAuthStore) deleteRowLocked(hash string) {
	delete(st.rows, hash)
	if st.db == nil {
		return
	}
	if _, err := st.db.Exec(`DELETE FROM device_authorizations WHERE device_code_hash = ?`, hash); err != nil {
		log.Printf("Warning: cannot delete device authorization: %v", err)
	}
}

func hashDeviceSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func normalizeDeviceUserCode(raw string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		switch r {
		case ' ', '\t', '\n', '\r', '-', '_':
			continue
		}
		b.WriteRune(r)
	}
	code := b.String()
	if len(code) != deviceUserCodeLen {
		return "", false
	}
	for i := 0; i < len(code); i++ {
		if !strings.ContainsRune(deviceUserCodeAlphabet, rune(code[i])) {
			return "", false
		}
	}
	return code, true
}

func formatDeviceUserCode(code string) string {
	if len(code) == deviceUserCodeLen {
		return code[:3] + "-" + code[3:]
	}
	return code
}

func generateDeviceUserCode() (string, error) {
	buf := make([]byte, deviceUserCodeLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	// len(deviceUserCodeAlphabet) is 32 and divides 256, so modulo is uniform.
	for i := range buf {
		buf[i] = deviceUserCodeAlphabet[int(buf[i])%len(deviceUserCodeAlphabet)]
	}
	return string(buf), nil
}

func generateDeviceCode() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// Create allocates a device code and a unique six-character user code. Raw
// codes are returned once; only their hashes are persisted.
func (st *DeviceAuthStore) Create(ip, deviceName string, now time.Time) (deviceCode, userCode string, err error) {
	for attempt := 0; attempt < 3; attempt++ {
		dc, err := generateDeviceCode()
		if err != nil {
			return "", "", err
		}
		uc, err := generateDeviceUserCode()
		if err != nil {
			return "", "", err
		}
		row := &deviceAuthRow{
			DeviceCodeHash: hashDeviceSecret(dc),
			UserCodeHash:   hashDeviceSecret(uc),
			DeviceName:     deviceName,
			IP:             ip,
			CreatedAt:      now.Unix(),
			ExpiresAt:      now.Add(deviceAuthTTL).Unix(),
		}
		st.mu.Lock()
		_, codeExists := st.rows[row.DeviceCodeHash]
		_, userExists := st.rows[row.UserCodeHash]
		if codeExists || userExists {
			st.mu.Unlock()
			continue
		}
		st.rows[row.DeviceCodeHash] = row
		st.saveRowLocked(row)
		st.mu.Unlock()
		return dc, uc, nil
	}
	return "", "", errors.New("could not allocate unique device pairing code")
}

func (st *DeviceAuthStore) findRowByUserCodeLocked(normalized string) (*deviceAuthRow, bool) {
	userHash := hashDeviceSecret(normalized)
	for _, row := range st.rows {
		if row.UserCodeHash == userHash {
			return row, true
		}
	}
	return nil, false
}

func (st *DeviceAuthStore) FindByUserCode(normalized string) (deviceAuthRow, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.findRowByUserCodeLocked(normalized)
	if !ok {
		return deviceAuthRow{}, false
	}
	return *row, true
}

// Poll advances one device poll. Returned statuses: pending, slow_down,
// approved, denied, expired, invalid. Approved rows are consumed exactly once.
func (st *DeviceAuthStore) Poll(deviceCode string, now time.Time) (deviceAuthRow, string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	hash := hashDeviceSecret(deviceCode)
	row, ok := st.rows[hash]
	if !ok {
		return deviceAuthRow{}, "invalid"
	}
	if row.ConsumedAt != 0 {
		return *row, "invalid"
	}
	if row.DeniedAt != 0 {
		return *row, "denied"
	}
	if row.ExpiresAt <= now.Unix() {
		rowCopy := *row
		st.deleteRowLocked(hash)
		return rowCopy, "expired"
	}
	if row.ApprovedAt == 0 || row.UserName == "" {
		tooFast := row.LastPollAt != 0 && now.Sub(time.Unix(0, row.LastPollAt)) < deviceAuthPollInterval
		row.LastPollAt = now.UnixNano()
		st.saveRowLocked(row)
		if tooFast {
			return *row, "slow_down"
		}
		return *row, "pending"
	}
	row.ConsumedAt = now.Unix()
	st.saveRowLocked(row)
	return *row, "approved"
}

// Approve binds a pending request to the signed-in approver. It returns one of:
// approved, already_approved, approved_other, denied, consumed, expired, invalid.
func (st *DeviceAuthStore) Approve(params deviceApproveParams, normalized string, now time.Time) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.findRowByUserCodeLocked(normalized)
	if !ok {
		return "invalid"
	}
	if row.ApprovedAt != 0 {
		if row.UserName == params.UserName && row.ServerURL == params.ServerURL {
			if row.DeniedAt != 0 {
				return "denied"
			}
			return "already_approved"
		}
		return "approved_other"
	}
	if row.DeniedAt != 0 {
		return "denied"
	}
	if row.ConsumedAt != 0 {
		return "consumed"
	}
	if row.ExpiresAt <= now.Unix() {
		return "expired"
	}
	row.UserName = params.UserName
	row.ServerURL = params.ServerURL
	row.SessionMode = params.SessionMode
	row.APIKey = params.APIKey
	row.AccessToken = params.AccessToken
	row.UserEmail = params.UserEmail
	row.UserID = params.UserID
	row.AccountPresent = params.AccountPresent
	row.ApprovedAt = now.Unix()
	st.saveRowLocked(row)
	return "approved"
}

// Deny marks a pending request denied. Returned values: denied,
// already_denied, approved, consumed, expired, invalid.
func (st *DeviceAuthStore) Deny(normalized string, now time.Time) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.findRowByUserCodeLocked(normalized)
	if !ok {
		return "invalid"
	}
	if row.DeniedAt != 0 {
		return "already_denied"
	}
	if row.ApprovedAt != 0 {
		return "approved"
	}
	if row.ConsumedAt != 0 {
		return "consumed"
	}
	if row.ExpiresAt <= now.Unix() {
		return "expired"
	}
	row.DeniedAt = now.Unix()
	st.saveRowLocked(row)
	return "denied"
}

// Cleanup removes expired rows and prunes terminal rows older than 24h.
func (st *DeviceAuthStore) Cleanup(now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	nowUnix := now.Unix()
	pruneBefore := now.Add(-24 * time.Hour).Unix()
	for hash, row := range st.rows {
		expired := row.ExpiresAt <= nowUnix
		terminalOld := false
		if row.ConsumedAt != 0 && row.ConsumedAt <= pruneBefore {
			terminalOld = true
		}
		if row.DeniedAt != 0 && row.DeniedAt <= pruneBefore {
			terminalOld = true
		}
		if expired || terminalOld {
			st.deleteRowLocked(hash)
		}
	}
}

// ─── Per-server rate limiters ──────────────────────────────────────────────

func pruneHits(hits []time.Time, cutoff time.Time) []time.Time {
	kept := hits[:0]
	for _, t := range hits {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	return kept
}

func (st *DeviceAuthStore) AllowStart(ip string, now time.Time) bool {
	st.rlMu.Lock()
	defer st.rlMu.Unlock()
	list := pruneHits(st.startHits[ip], now.Add(-time.Hour))
	burstCutoff := now.Add(-time.Minute)
	burst := 0
	for _, t := range list {
		if t.After(burstCutoff) {
			burst++
		}
	}
	if len(list) >= deviceAuthStartPerHour || burst >= deviceAuthStartBurst {
		st.startHits[ip] = list
		return false
	}
	st.startHits[ip] = append(list, now)
	return true
}

func (st *DeviceAuthStore) AllowPoll(ip string, now time.Time) bool {
	st.rlMu.Lock()
	defer st.rlMu.Unlock()
	list := pruneHits(st.pollHits[ip], now.Add(-time.Minute))
	if len(list) >= deviceAuthPollPerMin {
		st.pollHits[ip] = list
		return false
	}
	st.pollHits[ip] = append(list, now)
	return true
}

func (st *DeviceAuthStore) ApproveBlocked(key string, now time.Time) bool {
	st.rlMu.Lock()
	defer st.rlMu.Unlock()
	list := pruneHits(st.approveFailures[key], now.Add(-deviceAuthApproveWin))
	st.approveFailures[key] = list
	return len(list) >= deviceAuthApproveFails
}

func (st *DeviceAuthStore) RecordApproveFailure(key string, now time.Time) {
	st.rlMu.Lock()
	defer st.rlMu.Unlock()
	list := pruneHits(st.approveFailures[key], now.Add(-deviceAuthApproveWin))
	st.approveFailures[key] = append(list, now)
}
