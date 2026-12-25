package main

// Personal MCP (Model Context Protocol) server over Streamable HTTP.
//
// Endpoint: POST /api/mcp
// Auth:     Authorization: Bearer $MCP_TOKEN (constant-time compared; no Swipe
//           session or Immich credentials involved)
//
// Read-only tools are always exposed: swipe counters, account identities
// (never passwords/API keys/email), push device counts, health and non-secret
// configuration. When MCP_WRITES is explicitly enabled and a single stored
// account is bound via MCP_ACCOUNT_SERVER_URL + MCP_ACCOUNT_USER_NAME, a narrow
// set of asset actions (keep/trash/restore/favorite) is also exposed using that
// account's stored Immich API key. There is no arbitrary Immich proxy write,
// no account/credential/session management and no secret exposure.

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	mcpServerName     = "immich-swipe-mcp"
	mcpServerVersion  = "1.0.0"
	mcpLegacyProtocol = "2025-11-25"
	mcpMaxRequestBody = 4 << 20
)

// mcpSupportedLegacyProtocols lists the MCP revisions this server's
// initialize handshake supports. The latest one is the default when the
// client requests an unknown revision.
var mcpSupportedLegacyProtocols = []string{
	"2024-11-05",
	"2025-03-26",
	"2025-06-18",
	"2025-11-25",
}

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

var mcpNullID = json.RawMessage("null")

// mcpHandler is the HTTP entry point for /api/mcp. It implements the JSON-RPC
// 2.0 subset used by MCP Streamable HTTP: POST carries requests and
// notifications; other methods return 405 with Allow: POST.
func (s *Server) mcpHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		mcpWriteJSON(w, http.StatusMethodNotAllowed, mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      mcpNullID,
			Error:   &mcpRPCError{Code: -32600, Message: "method not allowed; use POST"},
		})
		return
	}

	// Authenticate before reading the body or touching any data.
	if !mcpAuthorized(r.Header.Get("Authorization"), s.config.MCPToken) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		mcpWriteJSON(w, http.StatusUnauthorized, mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      mcpNullID,
			Error:   &mcpRPCError{Code: -32001, Message: "unauthorized"},
		})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxRequestBody+1))
	if err != nil {
		mcpWriteJSON(w, http.StatusBadRequest, mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      mcpNullID,
			Error:   &mcpRPCError{Code: -32700, Message: "failed to read request body"},
		})
		return
	}
	if len(body) > mcpMaxRequestBody {
		mcpWriteJSON(w, http.StatusRequestEntityTooLarge, mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      mcpNullID,
			Error:   &mcpRPCError{Code: -32600, Message: "request body too large"},
		})
		return
	}

	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		mcpWriteJSON(w, http.StatusBadRequest, mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      mcpNullID,
			Error:   &mcpRPCError{Code: -32600, Message: "JSON-RPC batch requests are not supported"},
		})
		return
	}

	var req mcpRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		mcpWriteJSON(w, http.StatusBadRequest, mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      mcpNullID,
			Error:   &mcpRPCError{Code: -32700, Message: "parse error"},
		})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		id := req.ID
		if len(id) == 0 {
			id = mcpNullID
		}
		mcpWriteJSON(w, http.StatusBadRequest, mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &mcpRPCError{Code: -32600, Message: "invalid JSON-RPC request"},
		})
		return
	}

	// JSON-RPC notifications have no id and expect no response body.
	if len(req.ID) == 0 {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusAccepted)
		return
	}

	protocol := mcpNegotiateProtocol(req)
	w.Header().Set("MCP-Protocol-Version", protocol)

	result, rpcErr := s.mcpDispatch(req, protocol)
	if rpcErr != nil {
		mcpWriteJSON(w, http.StatusOK, mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr})
		return
	}
	mcpWriteJSON(w, http.StatusOK, mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
}

func mcpWriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// mcpAuthorized checks the Bearer token in constant time. An unset expected
// token always rejects, so the endpoint is disabled until MCP_TOKEN is set.
func mcpAuthorized(authHeader, expected string) bool {
	if expected == "" {
		return false
	}
	parts := strings.SplitN(strings.TrimSpace(authHeader), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	got := strings.TrimSpace(parts[1])
	if got == "" {
		return false
	}
	gotHash := sha256.Sum256([]byte(got))
	expHash := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(gotHash[:], expHash[:]) == 1
}

func mcpSupportedProtocol(version string) bool {
	for _, v := range mcpSupportedLegacyProtocols {
		if version == v {
			return true
		}
	}
	return false
}

func mcpNegotiateProtocol(req mcpRPCRequest) string {
	if req.Method == "initialize" && len(req.Params) > 0 {
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &params) == nil && mcpSupportedProtocol(params.ProtocolVersion) {
			return params.ProtocolVersion
		}
	}
	return mcpLegacyProtocol
}

func (s *Server) mcpDispatch(req mcpRPCRequest, protocol string) (any, *mcpRPCError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": protocol,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    mcpServerName,
				"version": mcpServerVersion,
			},
			"instructions": s.mcpInstructions(),
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": s.mcpAvailableTools()}, nil

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return nil, &mcpRPCError{Code: -32602, Message: "tools/call requires a tool name"}
		}
		if mcpReadToolExists(params.Name) {
			result, err := s.mcpCallTool(params.Name, params.Arguments)
			if err != nil {
				return mcpToolErrorResult(err.Error()), nil
			}
			return mcpToolResult(result), nil
		}
		if mcpWriteToolExists(params.Name) {
			if !s.config.MCPWrites {
				return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", params.Name)}
			}
			result, err := s.mcpCallWriteTool(params.Name, params.Arguments)
			if err != nil {
				return mcpToolErrorResult(err.Error()), nil
			}
			return mcpToolResult(result), nil
		}
		return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", params.Name)}

	case "notifications/initialized", "notifications/cancelled":
		return map[string]any{}, nil

	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			return map[string]any{}, nil
		}
		return nil, &mcpRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
}

func mcpToolErrorResult(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

func mcpToolResult(v any) map[string]any {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcpToolErrorResult("failed to encode tool result")
	}
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(b)}},
		"structuredContent": v,
	}
}

func mcpInputSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func mcpToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "get_swipe_stats",
			"description": "Get aggregate keep/delete swipe counters for this instance, with a per-account breakdown (server URL, user name and counters only).",
			"inputSchema": mcpInputSchema(nil),
		},
		{
			"name":        "list_accounts",
			"description": "List local Immich Swipe account identities: server URL and user name, plus whether a password or Immich API key is set. Never returns password hashes, API keys or email addresses.",
			"inputSchema": mcpInputSchema(nil),
		},
		{
			"name":        "count_push_devices",
			"description": "Count registered Android push notification devices: total, enabled, disabled and a per-platform breakdown. Never returns device tokens or names.",
			"inputSchema": mcpInputSchema(nil),
		},
		{
			"name":        "get_health",
			"description": "Get server health: status, version, whether the SQLite database is configured and whether push notifications are available.",
			"inputSchema": mcpInputSchema(nil),
		},
		{
			"name":        "get_config",
			"description": "Get non-secret server configuration: default Immich server URL, version, database/stat persistence flags and whether push or the demo account are enabled.",
			"inputSchema": mcpInputSchema(nil),
		},
	}
}

func mcpReadToolExists(name string) bool {
	for _, t := range mcpToolDefinitions() {
		if t["name"] == name {
			return true
		}
	}
	return false
}

func mcpWriteToolExists(name string) bool {
	for _, t := range mcpWriteToolDefinitions() {
		if t["name"] == name {
			return true
		}
	}
	return false
}

// mcpAvailableTools returns the read tools plus write tools only when the
// write gate is enabled and the configured account selector resolves to a
// stored account that has an Immich API key.
func (s *Server) mcpAvailableTools() []map[string]any {
	tools := mcpToolDefinitions()
	if s.mcpWritesAvailable() {
		tools = append(tools, mcpWriteToolDefinitions()...)
	}
	return tools
}

func (s *Server) mcpInstructions() string {
	base := "Read-only access to this Immich Swipe instance. Use get_swipe_stats for aggregate keep/delete counters (global and per account), list_accounts for local account identities (never passwords, API keys or email), count_push_devices for aggregate push device counts, get_health for server status and get_config for non-secret configuration. This server cannot modify anything and never proxies to Immich."
	if !s.mcpWritesAvailable() {
		return base
	}
	return base + " Opt-in write tools are enabled for the single server-configured MCP account: keep_asset (records a keep counter), trash_asset, restore_asset and favorite_asset (call Immich with that account's stored key). Account selection and credentials are never tool arguments."
}

func mcpDecodeArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid tool arguments: %v", err)
	}
	return nil
}

func (s *Server) mcpCallTool(name string, rawArgs json.RawMessage) (any, error) {
	var args struct{}
	if err := mcpDecodeArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	switch name {
	case "get_swipe_stats":
		kept, deleted, users, updatedAt := s.stats.Snapshot()
		return map[string]any{
			"keptCount":    kept,
			"deletedCount": deleted,
			"totalCount":   kept + deleted,
			"serverUrl":    s.config.ServerURL,
			"updatedAt":    updatedAt.UTC().Format(time.RFC3339),
			"users":        users,
		}, nil
	case "list_accounts":
		return s.mcpListAccounts(), nil
	case "count_push_devices":
		return s.mcpCountPushDevices()
	case "get_health":
		return s.mcpHealth(), nil
	case "get_config":
		return s.mcpConfig(), nil
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func (s *Server) mcpListAccounts() map[string]any {
	accounts := s.accounts.All()
	sort.Slice(accounts, func(i, j int) bool {
		if accounts[i].ServerURL != accounts[j].ServerURL {
			return accounts[i].ServerURL < accounts[j].ServerURL
		}
		return accounts[i].UserName < accounts[j].UserName
	})
	out := make([]map[string]any, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, map[string]any{
			"serverUrl":   a.ServerURL,
			"userName":    a.UserName,
			"hasPassword": a.PasswordHash != nil,
			"hasApiKey":   a.APIKey != "",
			"createdAt":   a.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	return map[string]any{
		"total":    len(out),
		"accounts": out,
	}
}

func (s *Server) mcpCountPushDevices() (map[string]any, error) {
	out := map[string]any{
		"available":  false,
		"total":      0,
		"enabled":    0,
		"disabled":   0,
		"byPlatform": map[string]int{},
	}
	if s.session == nil || s.session.db == nil {
		return out, nil
	}
	out["available"] = true
	ensurePushTables(s.session.db)
	rows, err := s.session.db.Query(`SELECT platform, notifications_enabled, disabled_at FROM push_devices`)
	if err != nil {
		return nil, fmt.Errorf("query push devices: %v", err)
	}
	defer rows.Close()

	total, enabled, disabled := 0, 0, 0
	byPlatform := make(map[string]int)
	for rows.Next() {
		var (
			platform   string
			notif      int
			disabledAt sql.NullInt64
		)
		if err := rows.Scan(&platform, &notif, &disabledAt); err != nil {
			return nil, fmt.Errorf("scan push devices: %v", err)
		}
		total++
		if notif == 1 && !disabledAt.Valid {
			enabled++
		} else {
			disabled++
		}
		platform = strings.TrimSpace(platform)
		if platform == "" {
			platform = "unknown"
		}
		byPlatform[platform]++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate push devices: %v", err)
	}
	out["total"] = total
	out["enabled"] = enabled
	out["disabled"] = disabled
	out["byPlatform"] = byPlatform
	return out, nil
}

func (s *Server) mcpHealth() map[string]any {
	return map[string]any{
		"status":             "ok",
		"version":            Version,
		"serverUrl":          s.config.ServerURL,
		"databaseConfigured": s.session != nil && s.session.db != nil,
		"pushAvailable":      s.pushAvailable(),
	}
}

func (s *Server) mcpConfig() map[string]any {
	ps, ok := s.effectivePushSettings()
	pushUsable := ok && ps.Enabled && ps.clientConfigConfigured()
	return map[string]any{
		"defaultServerUrl":   s.config.ServerURL,
		"version":            Version,
		"databaseConfigured": s.session != nil && s.session.db != nil,
		"statsPersistent":    s.config.StatsFile != "",
		"pushEnabled":        pushUsable,
		"demoEnabled":        s.config.DemoUserEnabled,
	}
}
