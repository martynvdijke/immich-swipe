package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// castLinkTTL bounds how long a public cast media URL stays usable. It is long
// enough for a TV to start playback and seek, short enough that a leaked URL
// stops working soon after the swipe session moved on.
const castLinkTTL = 10 * time.Minute

// castLink is a short-lived, unguessable public capability URL for one asset
// variant of one swipe session. The capability itself is the map key; the
// session token is kept server-side only and never returned to callers.
type castLink struct {
	SessionToken string
	ServerURL    string
	UserName     string
	AssetID      string
	Kind         string // "photo" | "video"
	ContentType  string
	Title        string
	ExpiresAt    time.Time
}

// CastLinkStore keeps issued cast links in memory. Links are removed lazily on
// create/lookup (expired entries are pruned) and when a session becomes
// invalid. The token is a 128-bit random capability.
type CastLinkStore struct {
	mu    sync.Mutex
	links map[string]*castLink
	now   func() time.Time
}

func NewCastLinkStore() *CastLinkStore {
	return &CastLinkStore{
		links: make(map[string]*castLink),
		now:   time.Now,
	}
}

func (s *CastLinkStore) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// pruneLocked drops every expired link. Caller holds s.mu.
func (s *CastLinkStore) pruneLocked(now time.Time) {
	for token, link := range s.links {
		if !now.Before(link.ExpiresAt) {
			delete(s.links, token)
		}
	}
}

// Add stores a new link and returns its random token. Expired links are pruned
// in the same critical section so the map cannot grow without bound.
func (s *CastLinkStore) Add(link *castLink) (string, error) {
	buf := make([]byte, 16) // 128 bits
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	s.pruneLocked(now)
	link.ExpiresAt = now.Add(castLinkTTL)
	s.links[token] = link
	return token, nil
}

// Lookup returns the link for token when it exists and has not expired. Expired
// entries are removed lazily.
func (s *CastLinkStore) Lookup(token string) (*castLink, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	s.pruneLocked(now)
	link, ok := s.links[token]
	if !ok || !now.Before(link.ExpiresAt) {
		return nil, false
	}
	copied := *link
	return &copied, true
}

// Delete removes one link (used when its session is no longer active).
func (s *CastLinkStore) Delete(token string) {
	s.mu.Lock()
	delete(s.links, token)
	s.mu.Unlock()
}

// Len reports the number of stored (possibly not yet pruned) links.
func (s *CastLinkStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.links)
}

// castMediaLinkHandler issues a short-lived public media URL for the current
// review item. Authenticated by the normal swipe session/Bearer middleware.
func (s *Server) castMediaLinkHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	session := sessionFromContext(r.Context())
	if session == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no session"})
		return
	}

	var req struct {
		AssetID string `json:"assetId"`
		Kind    string `json:"kind"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	req.AssetID = strings.TrimSpace(req.AssetID)
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	if req.AssetID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "assetId is required"})
		return
	}
	if req.Kind != "photo" && req.Kind != "video" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kind must be photo or video"})
		return
	}

	// Resolve the current swipe account so a link is bound to the account's
	// live credentials, not a stale copy on the session.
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

	contentType := "image/jpeg"
	title := "Immich"
	isVideo := false
	if req.Kind == "video" {
		contentType = "video/mp4"
		title = "Immich video"
		isVideo = true
	}

	if s.castLinks == nil {
		s.castLinks = NewCastLinkStore()
	}
	token, err := s.castLinks.Add(&castLink{
		SessionToken: sessionTokenFromRequest(r),
		ServerURL:    session.ServerURL,
		UserName:     session.UserName,
		AssetID:      req.AssetID,
		Kind:         req.Kind,
		ContentType:  contentType,
		Title:        title,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create cast link"})
		return
	}
	link, _ := s.castLinks.Lookup(token)
	publicURL := s.oauthPublicBase(r) + "/cast/media/" + token
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"url":         publicURL,
		"assetId":     req.AssetID,
		"kind":        req.Kind,
		"contentType": contentType,
		"title":       title,
		"isVideo":     isVideo,
		"expiresAt":   link.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// castMediaProxyHandler serves the public cast capability URL. It validates the
// token TTL and that the bound swipe session/account is still active, then
// streams the asset from Immich with the account's stored credentials.
func (s *Server) castMediaProxyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	token := strings.TrimPrefix(r.URL.Path, "/cast/media/")
	if token == "" || strings.Contains(token, "/") {
		http.NotFound(w, r)
		return
	}
	if s.castLinks == nil {
		http.NotFound(w, r)
		return
	}
	link, ok := s.castLinks.Lookup(token)
	if !ok {
		http.NotFound(w, r)
		return
	}

	// The bound swipe session must still be active and belong to the same
	// identity. A logged-out/expired session invalidates the link immediately.
	session, ok := s.session.Get(link.SessionToken)
	if !ok || session.ServerURL != link.ServerURL || session.UserName != link.UserName {
		s.castLinks.Delete(token)
		http.NotFound(w, r)
		return
	}

	// Resolve the live account credentials. For API-key accounts the account
	// must still exist so deleting an account revokes outstanding links too.
	apiKey := session.APIKey
	accessToken := session.AccessToken
	if session.Mode != AuthModeAccessToken {
		account, exists := s.accounts.Get(session.ServerURL, session.UserName)
		if !exists || account.APIKey == "" {
			s.castLinks.Delete(token)
			http.NotFound(w, r)
			return
		}
		apiKey = account.APIKey
	} else if accessToken == "" {
		s.castLinks.Delete(token)
		http.NotFound(w, r)
		return
	}

	effective := *session
	effective.APIKey = apiKey
	effective.AccessToken = accessToken

	base := strings.TrimRight(session.ServerURL, "/")
	escapedAsset := url.PathEscape(link.AssetID)

	paths := []string{}
	if link.Kind == "video" {
		// Prefer Immich's transcoded playback endpoint, falling back to the
		// original when no transcode exists.
		paths = []string{
			base + "/api/assets/" + escapedAsset + "/video/playback",
			base + "/api/assets/" + escapedAsset + "/original",
		}
	} else {
		paths = []string{base + "/api/assets/" + escapedAsset + "/thumbnail?size=preview"}
	}

	var upstream *http.Response
	var lastErr error
	for i, target := range paths {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, target, nil)
		if err != nil {
			lastErr = err
			break
		}
		applySessionAuth(req, &effective)
		if rangeHeader := r.Header.Get("Range"); rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		req.Header.Set("Accept", "*/*")
		// Preserve the client's conditional/Range semantics if present.
		if ifRange := r.Header.Get("If-Range"); ifRange != "" {
			req.Header.Set("If-Range", ifRange)
		}

		resp, err := s.castHTTPClient().Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		// Retry the fallback path on a missing video rendition only.
		if link.Kind == "video" && i == 0 && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest) {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			continue
		}
		upstream = resp
		break
	}
	if upstream == nil {
		if lastErr != nil && !errors.Is(lastErr, r.Context().Err()) {
			log.Printf("Cast media proxy error: %v", lastErr)
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream media request failed"})
		return
	}
	defer upstream.Body.Close()

	switch upstream.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusNotModified, http.StatusRequestedRangeNotSatisfiable:
		// Stream through below.
	case http.StatusNotFound, http.StatusGone:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media not found"})
		return
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream media request failed"})
		return
	}

	// Copy only safe representation headers. Never copy upstream credentials,
	// cookies, or unknown headers that might reflect secrets.
	for _, h := range []string{
		"Content-Type",
		"Content-Length",
		"Content-Range",
		"Accept-Ranges",
		"Last-Modified",
		"ETag",
	} {
		if values := upstream.Header.Values(h); len(values) > 0 {
			for _, v := range values {
				w.Header().Add(h, v)
			}
		}
	}
	// Cache-Control is always no-store for capability URLs.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	if upstream.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(upstream.ContentLength, 10))
	}
	w.WriteHeader(upstream.StatusCode)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if r.Method == http.MethodHead {
		io.Copy(io.Discard, io.LimitReader(upstream.Body, 1))
		return
	}
	if _, err := io.Copy(w, upstream.Body); err != nil {
		// Headers are already sent; log without leaking URL tokens or keys.
		if !errors.Is(err, r.Context().Err()) {
			log.Printf("Cast media stream interrupted: %v", err)
		}
	}
}

// castHTTPClient is a streaming client without the global 30s total timeout
// (a video plays far longer). Redirects still pass through the SSRF guard and
// the request context cancels on client disconnect.
func (s *Server) castHTTPClient() *http.Client {
	return &http.Client{
		Transport:     s.safeTransport(),
		CheckRedirect: s.checkRedirect,
	}
}
