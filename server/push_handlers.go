package main

// HTTP surface for push notifications.
//
//   GET    /api/push/config      public  — Firebase client options for the app
//   POST   /api/push/devices     authed  — register/refresh an FCM token
//   DELETE /api/push/devices     authed  — remove an FCM token
//   GET    /api/admin/push       authed  — current settings (secrets masked)
//   PUT    /api/admin/push       authed  — save settings
//   POST   /api/admin/push/test  authed  — deliver a test notification

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxPushBody = 64 << 10

// pushConfigResponse is the non-secret client capability the Android app reads
// after login. When Enabled is false the app leaves push alone.
type pushConfigResponse struct {
	Enabled  bool                `json:"enabled"`
	Firebase pushFirebaseOptions `json:"firebase"`
}

type pushFirebaseOptions struct {
	APIKey            string `json:"api_key"`
	AppID             string `json:"app_id"`
	MessagingSenderID string `json:"messaging_sender_id"`
	ProjectID         string `json:"project_id"`
}

// pushConfigHandler serves GET /api/push/config. Public: the payload only holds
// the Firebase values that are embedded in every Android build.
func (s *Server) pushConfigHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	ps, ok := s.effectivePushSettings()
	usable := ok && ps.Enabled && ps.clientConfigConfigured()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, pushConfigResponse{
		Enabled: usable,
		Firebase: pushFirebaseOptions{
			APIKey:            ps.FirebaseAPIKey,
			AppID:             ps.FirebaseAppID,
			MessagingSenderID: ps.FirebaseSenderID,
			ProjectID:         ps.ProjectID,
		},
	})
}

type pushDeviceRequest struct {
	Token      string `json:"token"`
	Platform   string `json:"platform"`
	DeviceName string `json:"device_name"`
	AppVersion string `json:"app_version"`
	// Camel-case aliases accepted for convenience.
	DeviceNameCamel string `json:"deviceName"`
	AppVersionCamel string `json:"appVersion"`
}

// pushDevicesHandler serves POST/DELETE /api/push/devices. It is wrapped in
// authMiddleware by the router.
func (s *Server) pushDevicesHandler(w http.ResponseWriter, r *http.Request) {
	action := "push.device.register"
	if r.Method == http.MethodDelete {
		action = "push.device.unregister"
	}
	switch r.Method {
	case http.MethodPost, http.MethodDelete:
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	rec := &auditRecord{Action: action, EntityType: "device"}
	defer s.recordAudit(r, rec)

	r.Body = http.MaxBytesReader(w, r.Body, maxPushBody)
	var req pushDeviceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request body must be JSON: {\"token\": \"...\"}"})
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "token is required"})
		return
	}

	if r.Method == http.MethodDelete {
		if err := s.deletePushDevice(r.Context(), token); err != nil {
			rec.Metadata = map[string]any{"reason": "push_unavailable"}
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "push is unavailable: no database configured"})
			return
		}
		rec.Summary = "Push device unregistered"
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if !s.pushAvailable() {
		rec.Metadata = map[string]any{"reason": "push_unavailable"}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "push is unavailable: no database configured"})
		return
	}
	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	if platform == "" {
		platform = "android"
	}
	if platform != "android" {
		rec.Metadata = map[string]any{"reason": "invalid_platform"}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "platform must be android"})
		return
	}
	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = strings.TrimSpace(req.DeviceNameCamel)
	}
	appVersion := strings.TrimSpace(req.AppVersion)
	if appVersion == "" {
		appVersion = strings.TrimSpace(req.AppVersionCamel)
	}
	var userName, serverURL string
	if session := sessionFromContext(r.Context()); session != nil {
		userName = session.UserName
		serverURL = session.ServerURL
	}
	if err := s.upsertPushDevice(r.Context(), PushDevice{
		Token:      token,
		Platform:   platform,
		DeviceName: deviceName,
		AppVersion: appVersion,
		UserName:   userName,
		ServerURL:  serverURL,
	}); err != nil {
		rec.Metadata = map[string]any{"reason": "push_unavailable"}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "push is unavailable: no database configured"})
		return
	}
	rec.Metadata = map[string]any{"platform": platform, "device_name": truncateRunes(deviceName, 100), "app_version": truncateRunes(appVersion, 40)}
	rec.Summary = "Push notification device registered"
	writeJSON(w, http.StatusCreated, map[string]string{"status": "ok"})
}

// pushAvailable reports whether the device tables can be written.
func (s *Server) pushAvailable() bool {
	return s.session != nil && s.session.db != nil
}

// pushSettingsPayload is the admin view: the service account is write-only, so
// only whether one is stored is reported.
type pushSettingsPayload struct {
	Enabled            bool   `json:"enabled"`
	ProjectID          string `json:"project_id"`
	FirebaseAPIKey     string `json:"firebase_api_key"`
	FirebaseAppID      string `json:"firebase_app_id"`
	FirebaseSenderID   string `json:"firebase_sender_id"`
	HasServiceAccount  bool   `json:"has_service_account"`
	Configured         bool   `json:"configured"`
	DatabaseConfigured bool   `json:"database_configured"`
}

func (s *Server) pushSettingsGetHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	ps, ok := s.effectivePushSettings()
	writeJSON(w, http.StatusOK, pushSettingsPayload{
		Enabled:            ps.Enabled,
		ProjectID:          ps.ProjectID,
		FirebaseAPIKey:     ps.FirebaseAPIKey,
		FirebaseAppID:      ps.FirebaseAppID,
		FirebaseSenderID:   ps.FirebaseSenderID,
		HasServiceAccount:  strings.TrimSpace(ps.ServiceAccountJSON) != "",
		Configured:         ps.serverConfigured(),
		DatabaseConfigured: ok && s.pushAvailable(),
	})
}

func (s *Server) pushSettingsPutHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	rec := &auditRecord{Action: "admin.push.settings.update", EntityType: "settings", EntityID: "push"}
	defer s.recordAudit(r, rec)
	if !s.pushAvailable() {
		rec.Metadata = map[string]any{"reason": "push_unavailable"}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "push needs a database (set IMMICH_SESSIONS_DB)"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPushBody)
	var req struct {
		Enabled             *bool  `json:"enabled"`
		ProjectID           string `json:"project_id"`
		FirebaseAPIKey      string `json:"firebase_api_key"`
		FirebaseAppID       string `json:"firebase_app_id"`
		FirebaseSenderID    string `json:"firebase_sender_id"`
		ServiceAccountJSON  string `json:"service_account_json"`
		ClearServiceAccount bool   `json:"clear_service_account"`
		// Camel-case aliases.
		ProjectIDCamel        string `json:"projectId"`
		FirebaseAPIKeyCamel   string `json:"firebaseApiKey"`
		FirebaseAppIDCamel    string `json:"firebaseAppId"`
		FirebaseSenderIDCamel string `json:"firebaseSenderId"`
		ServiceAccountCamel   string `json:"serviceAccountJson"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		rec.Metadata = map[string]any{"reason": "invalid_json"}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request body must be JSON"})
		return
	}

	current, _ := s.effectivePushSettings()
	next := PushSettings{
		Enabled:            current.Enabled,
		ProjectID:          strings.TrimSpace(req.ProjectID),
		FirebaseAPIKey:     strings.TrimSpace(req.FirebaseAPIKey),
		FirebaseAppID:      strings.TrimSpace(req.FirebaseAppID),
		FirebaseSenderID:   strings.TrimSpace(req.FirebaseSenderID),
		ServiceAccountJSON: current.ServiceAccountJSON,
	}
	if next.ProjectID == "" {
		next.ProjectID = strings.TrimSpace(req.ProjectIDCamel)
	}
	if next.FirebaseAPIKey == "" {
		next.FirebaseAPIKey = strings.TrimSpace(req.FirebaseAPIKeyCamel)
	}
	if next.FirebaseAppID == "" {
		next.FirebaseAppID = strings.TrimSpace(req.FirebaseAppIDCamel)
	}
	if next.FirebaseSenderID == "" {
		next.FirebaseSenderID = strings.TrimSpace(req.FirebaseSenderIDCamel)
	}
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}

	// The service account is write-only: an empty value keeps the stored one.
	serviceAccount := strings.TrimSpace(req.ServiceAccountJSON)
	if serviceAccount == "" {
		serviceAccount = strings.TrimSpace(req.ServiceAccountCamel)
	}
	if req.ClearServiceAccount {
		next.ServiceAccountJSON = ""
	} else if serviceAccount != "" {
		if _, err := parseServiceAccount(serviceAccount); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "service_account_json: " + err.Error()})
			return
		}
		next.ServiceAccountJSON = serviceAccount
	}

	if next.Enabled {
		if !next.clientConfigConfigured() {
			rec.Metadata = map[string]any{"reason": "client_config_required"}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "project ID, API key, app ID and sender ID are required to enable push"})
			return
		}
		if strings.TrimSpace(next.ServiceAccountJSON) == "" {
			rec.Metadata = map[string]any{"reason": "service_account_required"}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a service account is required to enable push"})
			return
		}
	}

	if err := s.savePushSettings(next); err != nil {
		rec.Metadata = map[string]any{"reason": "save_failed"}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot save push settings"})
		return
	}
	// Credentials may have changed; drop the cached OAuth2 token.
	s.pushMu.Lock()
	s.fcmToken = ""
	s.fcmTokenExpiry = time.Time{}
	s.pushMu.Unlock()
	rec.Metadata = map[string]any{
		"enabled":                  next.Enabled,
		"project_id":               next.ProjectID,
		"firebase_app_id":          next.FirebaseAppID,
		"firebase_sender_id":       next.FirebaseSenderID,
		"firebase_api_key_changed": strings.TrimSpace(req.FirebaseAPIKey) != "" || strings.TrimSpace(req.FirebaseAPIKeyCamel) != "",
		"service_account_updated":  serviceAccount != "" && !req.ClearServiceAccount,
		"service_account_cleared":  req.ClearServiceAccount,
	}
	rec.Summary = "Push notification settings updated"
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) pushTestHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	rec := &auditRecord{Action: "admin.push.test", EntityType: "settings", EntityID: "push"}
	defer s.recordAudit(r, rec)
	io.Copy(io.Discard, r.Body)
	sent, failed, err := s.sendTestPush(r.Context())
	if err != nil {
		rec.Metadata = map[string]any{"reason": "test_push_rejected"}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	rec.Metadata = map[string]any{"sent": sent, "failed": failed}
	rec.Summary = "Push test notification sent"
	writeJSON(w, http.StatusOK, map[string]int{"sent": sent, "failed": failed})
}
