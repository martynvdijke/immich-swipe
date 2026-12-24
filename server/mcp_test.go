package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const testMCPToken = "test-mcp-token"

func newMCPTestServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	if cfg.MCPToken == "" {
		cfg.MCPToken = testMCPToken
	}
	srv := NewServer(cfg)
	if srv.session != nil {
		t.Cleanup(srv.session.Close)
	}
	return srv
}

func mcpDo(srv *Server, method, body, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func mcpPostRaw(srv *Server, body string) *httptest.ResponseRecorder {
	return mcpDo(srv, http.MethodPost, body, "Bearer "+testMCPToken)
}

func mcpPostJSON(t *testing.T, srv *Server, payload any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return mcpPostRaw(srv, string(b))
}

type mcpTestEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeMCPTestEnvelope(t *testing.T, rr *httptest.ResponseRecorder) mcpTestEnvelope {
	t.Helper()
	var env mcpTestEnvelope
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON-RPC envelope (%q): %v", rr.Body.String(), err)
	}
	return env
}

func mcpCallTool(t *testing.T, srv *Server, name string, args any) (map[string]any, bool, string, string) {
	t.Helper()
	params := map[string]any{"name": name}
	if args != nil {
		params["arguments"] = args
	}
	rr := mcpPostJSON(t, srv, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  params,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("tool %s: expected HTTP 200, got %d: %s", name, rr.Code, rr.Body.String())
	}
	env := decodeMCPTestEnvelope(t, rr)
	if env.Error != nil {
		t.Fatalf("tool %s: unexpected RPC error %+v", name, env.Error)
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent map[string]any `json:"structuredContent"`
		IsError           bool           `json:"isError"`
	}
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatalf("tool %s: invalid result: %v", name, err)
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	return result.StructuredContent, result.IsError, text, rr.Body.String()
}

func TestMCP_Auth(t *testing.T) {
	srv := newMCPTestServer(t, Config{})
	initBody := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	cases := []struct {
		name string
		auth string
	}{
		{"missing header", ""},
		{"wrong token", "Bearer wrong-token"},
		{"wrong scheme", "Basic " + testMCPToken},
		{"empty bearer", "Bearer "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Malformed body must not be parsed before auth succeeds.
			rr := mcpDo(srv, http.MethodPost, "{not json", tc.auth)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d: %s", rr.Code, rr.Body.String())
			}
			if got := rr.Header().Get("WWW-Authenticate"); got != "Bearer" {
				t.Fatalf("expected WWW-Authenticate: Bearer, got %q", got)
			}
			env := decodeMCPTestEnvelope(t, rr)
			if env.JSONRPC != "2.0" || string(env.ID) != "null" {
				t.Fatalf("expected jsonrpc 2.0 id null, got %s id=%s", env.JSONRPC, string(env.ID))
			}
			if env.Error == nil || env.Error.Code != -32001 || env.Error.Message != "unauthorized" {
				t.Fatalf("unexpected error: %+v body=%s", env.Error, rr.Body.String())
			}
		})
	}

	t.Run("unset MCP_TOKEN disables endpoint", func(t *testing.T) {
		disabled := NewServer(Config{})
		rr := mcpDo(disabled, http.MethodPost, initBody, "Bearer "+testMCPToken)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 with unset token, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("valid token accepted", func(t *testing.T) {
		rr := mcpPostRaw(srv, initBody)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
	})
}

func TestMCP_InitializeProtocolNegotiation(t *testing.T) {
	srv := newMCPTestServer(t, Config{})

	for _, version := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25", "1999-01-01"} {
		t.Run(version, func(t *testing.T) {
			rr := mcpPostJSON(t, srv, map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"method":  "initialize",
				"params":  map[string]any{"protocolVersion": version, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}},
			})
			if rr.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
			}
			want := version
			if version == "1999-01-01" {
				want = "2025-11-25"
			}
			if got := rr.Header().Get("MCP-Protocol-Version"); got != want {
				t.Fatalf("expected MCP-Protocol-Version %q, got %q", want, got)
			}
			if got := rr.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("expected Cache-Control no-store, got %q", got)
			}
			env := decodeMCPTestEnvelope(t, rr)
			if env.Error != nil {
				t.Fatalf("unexpected error: %+v", env.Error)
			}
			var result struct {
				ProtocolVersion string `json:"protocolVersion"`
				Capabilities    struct {
					Tools struct {
						ListChanged bool `json:"listChanged"`
					} `json:"tools"`
				} `json:"capabilities"`
				ServerInfo struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"serverInfo"`
				Instructions string `json:"instructions"`
			}
			if err := json.Unmarshal(env.Result, &result); err != nil {
				t.Fatalf("invalid initialize result: %v", err)
			}
			if result.ProtocolVersion != want {
				t.Fatalf("expected protocolVersion %q, got %q", want, result.ProtocolVersion)
			}
			if result.Capabilities.Tools.ListChanged {
				t.Fatal("expected tools.listChanged=false")
			}
			if result.ServerInfo.Name != "immich-swipe-mcp" || result.ServerInfo.Version != "1.0.0" {
				t.Fatalf("unexpected serverInfo: %+v", result.ServerInfo)
			}
			if strings.TrimSpace(result.Instructions) == "" {
				t.Fatal("expected non-empty instructions")
			}
		})
	}
}

func TestMCP_PingAndToolsList(t *testing.T) {
	srv := newMCPTestServer(t, Config{})

	rr := mcpPostJSON(t, srv, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if rr.Code != http.StatusOK {
		t.Fatalf("ping: expected 200, got %d", rr.Code)
	}
	env := decodeMCPTestEnvelope(t, rr)
	if env.Error != nil {
		t.Fatalf("ping error: %+v", env.Error)
	}
	var ping map[string]any
	if err := json.Unmarshal(env.Result, &ping); err != nil || len(ping) != 0 {
		t.Fatalf("expected empty ping result, got %s err=%v", string(env.Result), err)
	}

	rr = mcpPostJSON(t, srv, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if rr.Code != http.StatusOK {
		t.Fatalf("tools/list: expected 200, got %d", rr.Code)
	}
	env = decodeMCPTestEnvelope(t, rr)
	if env.Error != nil {
		t.Fatalf("tools/list error: %+v", env.Error)
	}
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &list); err != nil {
		t.Fatalf("invalid tools/list result: %v", err)
	}
	want := map[string]bool{
		"get_swipe_stats":    false,
		"list_accounts":      false,
		"count_push_devices": false,
		"get_health":         false,
		"get_config":         false,
	}
	for _, tool := range list.Tools {
		if _, ok := want[tool.Name]; !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		want[tool.Name] = true
		if strings.TrimSpace(tool.Description) == "" {
			t.Fatalf("tool %q missing description", tool.Name)
		}
		if tool.InputSchema["type"] != "object" {
			t.Fatalf("tool %q inputSchema type = %v", tool.Name, tool.InputSchema["type"])
		}
		if tool.InputSchema["additionalProperties"] != false {
			t.Fatalf("tool %q inputSchema additionalProperties = %v", tool.Name, tool.InputSchema["additionalProperties"])
		}
	}
	for name, seen := range want {
		if !seen {
			t.Fatalf("missing tool %q", name)
		}
	}
}

func TestMCP_ToolGetSwipeStats(t *testing.T) {
	srv := newMCPTestServer(t, Config{ServerURL: "http://immich.example"})
	srv.stats.IncrementKept("http://immich.example", "Alice", 4)
	srv.stats.IncrementDeleted("http://immich.example", "Alice", 2)
	srv.stats.IncrementKept("http://immich.example", "Bob", 1)

	sc, isErr, text, _ := mcpCallTool(t, srv, "get_swipe_stats", nil)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	if sc["keptCount"] != float64(5) || sc["deletedCount"] != float64(2) || sc["totalCount"] != float64(7) {
		t.Fatalf("unexpected stats: %+v", sc)
	}
	if sc["serverUrl"] != "http://immich.example" {
		t.Fatalf("unexpected serverUrl: %v", sc["serverUrl"])
	}
	users, ok := sc["users"].([]any)
	if !ok || len(users) != 2 {
		t.Fatalf("expected 2 user entries, got %+v", sc["users"])
	}
	if !strings.Contains(text, `"keptCount": 5`) {
		t.Fatalf("expected pretty JSON text content, got %q", text)
	}
}

func TestMCP_ToolListAccountsNoSecrets(t *testing.T) {
	srv := newMCPTestServer(t, Config{ServerURL: "http://immich.example"})
	srv.accounts.SetPassword("http://immich.example", "Alice", "super-secret-api-key", "super-secret-password")
	srv.accounts.SetEmail("http://immich.example", "Alice", "alice@private.example")

	sc, isErr, text, rawBody := mcpCallTool(t, srv, "list_accounts", map[string]any{})
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	if sc["total"] != float64(1) {
		t.Fatalf("expected total 1, got %+v", sc)
	}
	accounts, ok := sc["accounts"].([]any)
	if !ok || len(accounts) != 1 {
		t.Fatalf("expected 1 account, got %+v", sc["accounts"])
	}
	acc := accounts[0].(map[string]any)
	if acc["userName"] != "Alice" || acc["serverUrl"] != "http://immich.example" {
		t.Fatalf("unexpected account: %+v", acc)
	}
	if acc["hasPassword"] != true || acc["hasApiKey"] != true {
		t.Fatalf("expected hasPassword/hasApiKey true: %+v", acc)
	}
	for _, secret := range []string{
		"super-secret-api-key",
		"super-secret-password",
		"alice@private.example",
		"pbkdf2$",
		"passwordHash",
		"apiKey",
		"email",
	} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("MCP response leaked %q: %s", secret, rawBody)
		}
	}
}

func TestMCP_ToolCountPushDevices(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "swipe.db")
	srv := newMCPTestServer(t, Config{SessionDBFile: dbPath, ServerURL: "http://immich.example"})
	ctx := context.Background()
	if err := srv.upsertPushDevice(ctx, PushDevice{Token: "device-token-1", Platform: "android", DeviceName: "Pixel", UserName: "Alice"}); err != nil {
		t.Fatalf("upsert device 1: %v", err)
	}
	if err := srv.upsertPushDevice(ctx, PushDevice{Token: "device-token-2", Platform: "android", DeviceName: "Samsung", UserName: "Bob"}); err != nil {
		t.Fatalf("upsert device 2: %v", err)
	}
	if _, err := srv.session.db.Exec(`UPDATE push_devices SET notifications_enabled = 0, disabled_at = 1 WHERE token = ?`, "device-token-2"); err != nil {
		t.Fatalf("disable device 2: %v", err)
	}

	sc, isErr, text, rawBody := mcpCallTool(t, srv, "count_push_devices", nil)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	if sc["available"] != true || sc["total"] != float64(2) || sc["enabled"] != float64(1) || sc["disabled"] != float64(1) {
		t.Fatalf("unexpected counts: %+v", sc)
	}
	byPlatform, ok := sc["byPlatform"].(map[string]any)
	if !ok || byPlatform["android"] != float64(2) {
		t.Fatalf("unexpected byPlatform: %+v", sc["byPlatform"])
	}
	for _, secret := range []string{"device-token-1", "device-token-2", "Pixel", "Samsung", "Alice", "Bob"} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("count_push_devices leaked %q: %s", secret, rawBody)
		}
	}
}

func TestMCP_ToolCountPushDevicesWithoutDB(t *testing.T) {
	srv := newMCPTestServer(t, Config{})
	sc, isErr, text, _ := mcpCallTool(t, srv, "count_push_devices", nil)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	if sc["available"] != false || sc["total"] != float64(0) {
		t.Fatalf("expected unavailable with zero devices, got %+v", sc)
	}
}

func TestMCP_ToolsHealthAndConfig(t *testing.T) {
	srv := newMCPTestServer(t, Config{ServerURL: "http://immich.example"})

	sc, isErr, text, _ := mcpCallTool(t, srv, "get_health", nil)
	if isErr {
		t.Fatalf("unexpected health error: %s", text)
	}
	if sc["status"] != "ok" || sc["serverUrl"] != "http://immich.example" {
		t.Fatalf("unexpected health: %+v", sc)
	}
	if _, ok := sc["version"]; !ok {
		t.Fatalf("expected version field: %+v", sc)
	}

	cfg, isErr, text, _ := mcpCallTool(t, srv, "get_config", nil)
	if isErr {
		t.Fatalf("unexpected config error: %s", text)
	}
	if cfg["defaultServerUrl"] != "http://immich.example" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg["pushEnabled"] != false || cfg["statsPersistent"] != false {
		t.Fatalf("unexpected config flags: %+v", cfg)
	}
}

func TestMCP_ToolsCallErrors(t *testing.T) {
	srv := newMCPTestServer(t, Config{})

	t.Run("unknown tool", func(t *testing.T) {
		rr := mcpPostJSON(t, srv, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": "drop_database", "arguments": map[string]any{}},
		})
		if rr.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200, got %d", rr.Code)
		}
		env := decodeMCPTestEnvelope(t, rr)
		if env.Error == nil || env.Error.Code != -32602 {
			t.Fatalf("expected -32602, got %+v", env.Error)
		}
	})

	t.Run("missing tool name", func(t *testing.T) {
		rr := mcpPostJSON(t, srv, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{},
		})
		env := decodeMCPTestEnvelope(t, rr)
		if env.Error == nil || env.Error.Code != -32602 {
			t.Fatalf("expected -32602, got %+v", env.Error)
		}
	})

	t.Run("invalid arguments type", func(t *testing.T) {
		sc, isErr, text, _ := mcpCallTool(t, srv, "get_swipe_stats", "not-an-object")
		if !isErr {
			t.Fatalf("expected tool error, got %+v", sc)
		}
		if !strings.Contains(text, "invalid tool arguments") {
			t.Fatalf("expected invalid arguments message, got %q", text)
		}
	})
}

func TestMCP_ProtocolErrors(t *testing.T) {
	srv := newMCPTestServer(t, Config{})
	validBody := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	t.Run("non-POST", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			rr := mcpDo(srv, method, "", "Bearer "+testMCPToken)
			if rr.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s: expected 405, got %d: %s", method, rr.Code, rr.Body.String())
			}
			if got := rr.Header().Get("Allow"); got != "POST" {
				t.Fatalf("%s: expected Allow: POST, got %q", method, got)
			}
			env := decodeMCPTestEnvelope(t, rr)
			if env.Error == nil || env.Error.Code != -32600 {
				t.Fatalf("%s: expected -32600, got %+v", method, env.Error)
			}
		}
	})

	t.Run("batch rejected", func(t *testing.T) {
		rr := mcpPostRaw(srv, "["+validBody+","+validBody+"]")
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rr.Code)
		}
		env := decodeMCPTestEnvelope(t, rr)
		if env.Error == nil || env.Error.Code != -32600 {
			t.Fatalf("expected -32600, got %+v", env.Error)
		}
	})

	t.Run("malformed JSON", func(t *testing.T) {
		rr := mcpPostRaw(srv, "{not json")
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rr.Code)
		}
		env := decodeMCPTestEnvelope(t, rr)
		if env.Error == nil || env.Error.Code != -32700 {
			t.Fatalf("expected -32700, got %+v", env.Error)
		}
	})

	t.Run("invalid jsonrpc or missing method", func(t *testing.T) {
		for _, body := range []string{
			`{"jsonrpc":"1.0","id":1,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":1}`,
		} {
			rr := mcpPostRaw(srv, body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %s, got %d", body, rr.Code)
			}
			env := decodeMCPTestEnvelope(t, rr)
			if env.Error == nil || env.Error.Code != -32600 {
				t.Fatalf("expected -32600, got %+v", env.Error)
			}
		}
	})

	t.Run("oversized body", func(t *testing.T) {
		big := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("a", mcpMaxRequestBody+10) + `"}}`
		rr := mcpPostRaw(srv, big)
		if rr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413, got %d", rr.Code)
		}
		env := decodeMCPTestEnvelope(t, rr)
		if env.Error == nil || env.Error.Code != -32600 {
			t.Fatalf("expected -32600, got %+v", env.Error)
		}
	})

	t.Run("unknown method", func(t *testing.T) {
		rr := mcpPostJSON(t, srv, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "resources/list"})
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rr.Code)
		}
		env := decodeMCPTestEnvelope(t, rr)
		if env.Error == nil || env.Error.Code != -32601 {
			t.Fatalf("expected -32601, got %+v", env.Error)
		}
	})

	t.Run("notification returns 202 empty", func(t *testing.T) {
		rr := mcpPostRaw(srv, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		if rr.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d", rr.Code)
		}
		if rr.Body.Len() != 0 {
			t.Fatalf("expected empty body, got %q", rr.Body.String())
		}
	})

	t.Run("unknown notification returns 202", func(t *testing.T) {
		rr := mcpPostRaw(srv, `{"jsonrpc":"2.0","method":"notifications/whatever"}`)
		if rr.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d", rr.Code)
		}
	})
}

func TestMCP_ExistingRoutesUnchanged(t *testing.T) {
	srv := newMCPTestServer(t, Config{})

	// Public health endpoint still works exactly as before.
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"status":"ok"`) {
		t.Fatalf("health changed: %d %s", rr.Code, rr.Body.String())
	}

	// Public Trmnl stats endpoint still works and reports counters.
	srv.stats.IncrementKept("http://immich.example", "Alice", 2)
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/trmnl/stats", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"keptCount":2`) {
		t.Fatalf("trmnl stats changed: %d %s", rr.Code, rr.Body.String())
	}

	// Public auth config endpoint still works (no outbound call with empty ServerURL).
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/auth/config", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"csrfToken"`) {
		t.Fatalf("auth config changed: %d %s", rr.Code, rr.Body.String())
	}

	// Other /api/ routes still go through session auth and never proxy anonymously.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/users/me"},
		{http.MethodPost, "/api/some/other"},
	} {
		rr = httptest.NewRecorder()
		srv.ServeHTTP(rr, httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`)))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s: expected 401 from session auth, got %d: %s", tc.method, tc.path, rr.Code, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), "jsonrpc") {
			t.Fatalf("%s %s: routed to MCP instead of proxy/auth: %s", tc.method, tc.path, rr.Body.String())
		}
	}

	// MCP endpoint itself requires neither a Swipe session nor CSRF even when
	// the browser happens to carry a session cookie.
	sessionToken := srv.session.CreateAPIKey("Alice", "key-alice", "http://immich.example")
	req := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testMCPToken)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionToken})
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("MCP with session cookie: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
}
