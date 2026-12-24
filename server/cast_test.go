package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newCastTestServer builds a server with one local account and an Immich stub
// that serves the preview and video endpoints. The handler can be swapped per
// test through the returned server.
func newCastTestServer(t *testing.T, upstream http.Handler, cfg Config) (*Server, string) {
	t.Helper()
	immich := httptest.NewServer(upstream)
	t.Cleanup(immich.Close)
	if cfg.ServerURL == "" {
		cfg.ServerURL = immich.URL
	}
	srv := NewServer(cfg)
	t.Cleanup(srv.session.Close)
	srv.accounts.SetPassword(immich.URL, "Alice", "secret-immich-key", "pw")
	token := srv.session.CreateAPIKey("Alice", "secret-immich-key", immich.URL)
	return srv, token
}

func postCastLink(srv *Server, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/cast/media-links", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func mintCastLink(t *testing.T, srv *Server, token, assetID, kind string) map[string]interface{} {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"assetId": assetID, "kind": kind})
	rr := postCastLink(srv, token, string(raw))
	if rr.Code != http.StatusOK {
		t.Fatalf("mint cast link: expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func castTokenFromURL(t *testing.T, raw string) string {
	t.Helper()
	u := strings.TrimPrefix(raw, "https://swipe.example")
	idx := strings.Index(raw, "/cast/media/")
	if idx < 0 {
		t.Fatalf("cast URL %q missing /cast/media/", raw)
	}
	tok := raw[idx+len("/cast/media/"):]
	if strings.Contains(tok, "/") || tok == "" {
		t.Fatalf("invalid cast token in %q", raw)
	}
	_ = u
	return tok
}

func TestCastMediaLink_RequiresAuth(t *testing.T) {
	srv, _ := newCastTestServer(t, http.NotFoundHandler(), Config{})

	rr := postCastLink(srv, "", `{"assetId":"a1","kind":"photo"}`)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d body=%s", rr.Code, rr.Body.String())
	}
	rr = postCastLink(srv, "bogus-token", `{"assetId":"a1","kind":"photo"}`)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad auth, got %d", rr.Code)
	}
}

func TestCastMediaLink_MethodAndValidation(t *testing.T) {
	srv, token := newCastTestServer(t, http.NotFoundHandler(), Config{})

	req := httptest.NewRequest(http.MethodGet, "/api/cast/media-links", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET mint, got %d", rr.Code)
	}
	if got := rr.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("expected Allow: POST, got %q", got)
	}

	for _, body := range []string{`not json`, `{}`, `{"assetId":"a1","kind":"audio"}`, `{"assetId":"","kind":"photo"}`} {
		rr = postCastLink(srv, token, body)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("body %q: expected 400, got %d body=%s", body, rr.Code, rr.Body.String())
		}
	}

	// Public media endpoint rejects writes.
	req = httptest.NewRequest(http.MethodPost, "/cast/media/abc", nil)
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /cast/media, got %d", rr.Code)
	}
	if got := rr.Header().Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("expected Allow: GET, HEAD, got %q", got)
	}
}

func TestCastMediaLink_MetadataAndAbsoluteURL(t *testing.T) {
	srv, token := newCastTestServer(t, http.NotFoundHandler(), Config{PublicURL: "https://swipe.example"})

	resp := mintCastLink(t, srv, token, "asset-123", "photo")
	rawURL, _ := resp["url"].(string)
	if !strings.HasPrefix(rawURL, "https://swipe.example/cast/media/") {
		t.Fatalf("unexpected cast url %q", rawURL)
	}
	tokenPart := castTokenFromURL(t, rawURL)
	if len(tokenPart) != 32 {
		t.Fatalf("expected 128-bit hex token (32 chars), got %d (%q)", len(tokenPart), tokenPart)
	}
	if resp["contentType"] != "image/jpeg" || resp["isVideo"] != false || resp["title"] == "" {
		t.Fatalf("unexpected metadata: %+v", resp)
	}
	expires, err := time.Parse(time.RFC3339, resp["expiresAt"].(string))
	if err != nil {
		t.Fatalf("bad expiresAt: %v", err)
	}
	if d := time.Until(expires); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("expected ~10m TTL, got %v", d)
	}

	// Without SWIPE_PUBLIC_URL the trusted forwarded host/scheme is honored.
	srv2, token2 := newCastTestServer(t, http.NotFoundHandler(), Config{})
	raw, _ := json.Marshal(map[string]string{"assetId": "a1", "kind": "video"})
	req := httptest.NewRequest(http.MethodPost, "/api/cast/media-links", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+token2)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "photos.example.org")
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv2.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	var fwd map[string]interface{}
	_ = json.Unmarshal(rr.Body.Bytes(), &fwd)
	if !strings.HasPrefix(fwd["url"].(string), "https://photos.example.org/cast/media/") {
		t.Fatalf("expected forwarded public URL, got %v", fwd["url"])
	}
	if !strings.Contains(rr.Body.String(), `"video/mp4"`) || !strings.Contains(rr.Body.String(), `"isVideo":true`) {
		t.Fatalf("expected video metadata, got %s", rr.Body.String())
	}
}

func TestCastMediaProxy_PhotoRangeAndHeaders(t *testing.T) {
	var seenPath, seenQuery, seenKey, seenRange, seenMethod string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery
		seenKey = r.Header.Get("x-api-key")
		seenRange = r.Header.Get("Range")
		seenMethod = r.Method
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", "bytes 0-4/10")
		w.Header().Set("Content-Length", "5")
		w.Header().Set("X-Secret-Header", "secret-immich-key")
		w.WriteHeader(http.StatusPartialContent)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte("12345"))
		}
	})
	srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
	resp := mintCastLink(t, srv, token, "asset-123", "photo")
	castURL := resp["url"].(string)

	req := httptest.NewRequest(http.MethodGet, castURL, nil)
	req.Host = "swipe.example"
	req.Header.Set("Range", "bytes=0-4")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	if rr.Code != http.StatusPartialContent {
		t.Fatalf("expected 206, got %d body=%s", rr.Code, rr.Body.String())
	}
	if seenPath != "/api/assets/asset-123/thumbnail" || seenQuery != "size=preview" {
		t.Fatalf("unexpected upstream path %q query %q", seenPath, seenQuery)
	}
	if seenKey != "secret-immich-key" {
		t.Fatalf("expected upstream x-api-key, got %q", seenKey)
	}
	if seenRange != "bytes=0-4" {
		t.Fatalf("expected Range forwarded, got %q", seenRange)
	}
	if seenMethod != http.MethodGet {
		t.Fatalf("expected GET upstream, got %q", seenMethod)
	}
	if rr.Body.String() != "12345" {
		t.Fatalf("unexpected body %q", rr.Body.String())
	}
	for k, want := range map[string]string{
		"Content-Range":  "bytes 0-4/10",
		"Content-Length": "5",
		"Content-Type":   "image/jpeg",
		"Accept-Ranges":  "bytes",
		"Cache-Control":  "no-store",
	} {
		if got := rr.Header().Get(k); got != want {
			t.Fatalf("header %s: expected %q, got %q", k, want, got)
		}
	}
	// Never leak credentials or arbitrary upstream headers.
	if got := rr.Header().Get("X-Secret-Header"); got != "" {
		t.Fatalf("unexpected leaked upstream header %q", got)
	}
	combined := rr.Header().Clone()
	flat := ""
	for k, vals := range combined {
		flat += k + ":" + strings.Join(vals, ",") + "\n"
	}
	if strings.Contains(flat, "secret-immich-key") || strings.Contains(rr.Body.String(), "secret-immich-key") {
		t.Fatal("response leaked the Immich API key")
	}
}

func TestCastMediaProxy_HeadPreservesHeadersNoBody(t *testing.T) {
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", "1234")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 1234))
		}
	})
	srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
	resp := mintCastLink(t, srv, token, "a1", "photo")
	req := httptest.NewRequest(http.MethodHead, resp["url"].(string), nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for HEAD, got %d", rr.Code)
	}
	if rr.Body.Len() != 0 {
		t.Fatalf("expected empty HEAD body, got %d bytes", rr.Body.Len())
	}
	if rr.Header().Get("Content-Length") != "1234" || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected HEAD headers: %+v", rr.Header())
	}
}

func TestCastMediaProxy_VideoPlaybackFallbackToOriginal(t *testing.T) {
	var paths []string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/video/playback") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("video-bytes"))
	})
	srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
	resp := mintCastLink(t, srv, token, "vid-1", "video")
	req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
	req.Header.Set("Range", "bytes=2-")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 after fallback, got %d body=%s", rr.Code, rr.Body.String())
	}
	if len(paths) != 2 || !strings.HasSuffix(paths[0], "/api/assets/vid-1/video/playback") || !strings.HasSuffix(paths[1], "/api/assets/vid-1/original") {
		t.Fatalf("unexpected upstream paths %v", paths)
	}
	if rr.Body.String() != "video-bytes" {
		t.Fatalf("unexpected body %q", rr.Body.String())
	}
}

func TestCastMediaProxy_VideoPrefersPlayback(t *testing.T) {
	var path string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("transcoded"))
	})
	srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
	resp := mintCastLink(t, srv, token, "vid-2", "video")
	req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || path != "/api/assets/vid-2/video/playback" {
		t.Fatalf("expected playback endpoint, code=%d path=%q", rr.Code, path)
	}
}

func TestCastMediaProxy_TokenExpirySessionAndAccountBinding(t *testing.T) {
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("ok"))
	})
	srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})

	t.Run("unknown token is 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/cast/media/does-not-exist", nil)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rr.Code)
		}
	})

	t.Run("expired token is rejected and pruned lazily", func(t *testing.T) {
		resp := mintCastLink(t, srv, token, "a-exp", "photo")
		castToken := castTokenFromURL(t, resp["url"].(string))
		origNow := srv.castLinks.now
		srv.castLinks.now = func() time.Time { return time.Now().Add(castLinkTTL + time.Minute) }
		defer func() { srv.castLinks.now = origNow }()

		req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for expired token, got %d", rr.Code)
		}
		if _, ok := srv.castLinks.Lookup(castToken); ok {
			t.Fatal("expected expired link to be pruned")
		}
		if n := srv.castLinks.Len(); n != 0 {
			t.Fatalf("expected lazy prune to clear store, got %d entries", n)
		}
	})

	t.Run("session deletion invalidates link", func(t *testing.T) {
		srv2, token2 := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
		resp := mintCastLink(t, srv2, token2, "a-sess", "photo")
		srv2.session.Delete(token2)
		req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
		rr := httptest.NewRecorder()
		srv2.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("expected 404 after session delete, got %d", rr.Code)
		}
		if n := srv2.castLinks.Len(); n != 0 {
			t.Fatalf("expected link removed with session, got %d", n)
		}
	})

	t.Run("account deletion invalidates link", func(t *testing.T) {
		srv3, token3 := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
		resp := mintCastLink(t, srv3, token3, "a-acct", "photo")
		srv3.accounts.Delete(immichURLFor(srv3, token3), "Alice")
		req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
		rr := httptest.NewRecorder()
		srv3.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("expected 404 after account deletion, got %d", rr.Code)
		}
	})
}

func immichURLFor(srv *Server, token string) string {
	if session, ok := srv.session.Get(token); ok {
		return session.ServerURL
	}
	return ""
}

func TestCastMediaProxy_UpstreamFailures(t *testing.T) {
	t.Run("upstream 500 maps to 502 without leaking body", func(t *testing.T) {
		upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "upstream secret-immich-key failure", http.StatusInternalServerError)
		})
		srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
		resp := mintCastLink(t, srv, token, "a1", "photo")
		req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d", rr.Code)
		}
		if strings.Contains(rr.Body.String(), "secret-immich-key") || strings.Contains(rr.Body.String(), "upstream secret") {
			t.Fatalf("response echoed upstream error body: %s", rr.Body.String())
		}
		if rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("expected no-store on error, got %q", rr.Header().Get("Cache-Control"))
		}
	})

	t.Run("upstream 404 maps to 404", func(t *testing.T) {
		upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		})
		srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
		resp := mintCastLink(t, srv, token, "a1", "photo")
		req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rr.Code)
		}
	})

	t.Run("unreachable upstream maps to 502", func(t *testing.T) {
		var calls atomic.Int32
		upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
		})
		srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
		resp := mintCastLink(t, srv, token, "a1", "photo")
		// Point session, link and account binding at a closed listener so the
		// outbound request fails at the transport layer.
		dead := "http://127.0.0.1:1"
		srv.config.ServerURL = dead
		srv.accounts.SetAPIKey(dead, "Alice", "secret-immich-key")
		session, _ := srv.session.Get(token)
		session.ServerURL = dead
		castToken := castTokenFromURL(t, resp["url"].(string))
		srv.castLinks.mu.Lock()
		srv.castLinks.links[castToken].ServerURL = dead
		srv.castLinks.mu.Unlock()
		req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadGateway {
			t.Fatalf("expected 502 for unreachable upstream, got %d body=%s", rr.Code, rr.Body.String())
		}
		if calls.Load() != 0 {
			t.Fatal("unexpected upstream call")
		}
	})
}

func TestCastMediaProxy_DoesNotForwardSwipeBearer(t *testing.T) {
	var auth, key, cookie string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		key = r.Header.Get("x-api-key")
		cookie = r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = io.WriteString(w, "img")
	})
	srv, token := newCastTestServer(t, upstream, Config{PublicURL: "https://swipe.example"})
	resp := mintCastLink(t, srv, token, "a1", "photo")
	req := httptest.NewRequest(http.MethodGet, resp["url"].(string), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Cookie", "swipe_csrf=leak")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if auth != "" {
		t.Fatalf("swipe bearer leaked upstream: %q", auth)
	}
	if key != "secret-immich-key" {
		t.Fatalf("expected server-side key upstream, got %q", key)
	}
	if cookie != "" {
		t.Fatalf("client cookie leaked upstream: %q", cookie)
	}
}

func TestCastMediaLink_NoApiKeyReturns428(t *testing.T) {
	immich := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(immich.Close)
	srv := NewServer(Config{ServerURL: immich.URL})
	t.Cleanup(srv.session.Close)
	srv.accounts.SetAPIKey(immich.URL, "NoKey", "")
	token := srv.session.CreateAPIKey("NoKey", "", immich.URL)
	rr := postCastLink(srv, token, `{"assetId":"a1","kind":"photo"}`)
	if rr.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428, got %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestCastMediaLink_PreservesMCPAndPairingRoutes(t *testing.T) {
	// Regression: the cast routes are registered before the /api/ catch-all
	// without shadowing the existing /api/mcp or pairing endpoints.
	srv := NewServer(Config{MCPToken: "mcp-secret"})
	req := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer mcp-secret")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code == http.StatusUnauthorized {
		t.Fatalf("/api/mcp route was shadowed: %s", rr.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/api/auth/device/start", nil)
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code == http.StatusNotFound {
		t.Fatalf("pairing route was shadowed")
	}
}
