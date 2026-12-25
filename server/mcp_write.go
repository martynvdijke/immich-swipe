package main

// Opt-in, account-scoped MCP write tools.
//
// Writes are only exposed when MCP_WRITES is explicitly truthy and the static
// MCP identity is bound to exactly one stored Swipe account via
// MCP_ACCOUNT_SERVER_URL + MCP_ACCOUNT_USER_NAME. The bound account must exist
// and have a stored Immich API key. Tool arguments never select an account or
// carry credentials, and results never echo account identity or secrets.
//
// Supported actions mirror the swipe app's own asset operations:
//   - keep_asset:     record a keep in the swipe counters (no Immich mutation)
//   - trash_asset:    DELETE /api/assets {"ids":[id],"force":false}  (deleted +1)
//   - restore_asset:  POST /api/trash/restore/assets {"ids":[id]}   (deleted -1)
//   - favorite_asset: PUT /api/assets/{id} {"isFavorite":true}      (kept +1)
//
// Everything else (arbitrary Immich proxy calls, account deletion, credential
// or email/password/session changes, admin settings/secrets, push tests, cast
// link minting) is intentionally not exposed.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var mcpAssetIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func mcpWriteToolDefinitions() []map[string]any {
	assetSchema := func() map[string]any {
		return mcpInputSchema(map[string]any{
			"assetId": map[string]any{
				"type":        "string",
				"description": "Immich asset ID (letters, digits, underscore or hyphen; max 128 characters).",
				"minLength":   1,
				"maxLength":   128,
				"pattern":     "^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$",
			},
		}, "assetId")
	}
	return []map[string]any{
		{
			"name":        "keep_asset",
			"description": "Record an asset as kept in the swipe counters for the server-configured MCP account (mirrors the app's keep action; does not modify Immich).",
			"inputSchema": assetSchema(),
		},
		{
			"name":        "trash_asset",
			"description": "Move an asset to the Immich trash (force=false) using the server-configured MCP account's stored API key, and increment that account's deleted counter.",
			"inputSchema": assetSchema(),
		},
		{
			"name":        "restore_asset",
			"description": "Restore an asset from the Immich trash using the server-configured MCP account's stored API key, and decrement that account's deleted counter.",
			"inputSchema": assetSchema(),
		},
		{
			"name":        "favorite_asset",
			"description": "Mark an asset as a favorite in Immich using the server-configured MCP account's stored API key, and increment that account's kept counter.",
			"inputSchema": assetSchema(),
		},
	}
}

// mcpWritesAvailable reports whether write tools should be advertised and
// callable for this request.
func (s *Server) mcpWritesAvailable() bool {
	if !s.config.MCPWrites {
		return false
	}
	_, err := s.mcpBoundAccount()
	return err == nil
}

// mcpBoundAccount resolves the single account selected by environment config.
// It never includes selector values or credentials in returned errors.
func (s *Server) mcpBoundAccount() (Account, error) {
	if !s.config.MCPWrites {
		return Account{}, fmt.Errorf("MCP write tools are disabled")
	}
	serverURL := strings.TrimSpace(s.config.MCPAccountServerURL)
	userName := strings.TrimSpace(s.config.MCPAccountUserName)
	if serverURL == "" || userName == "" {
		return Account{}, fmt.Errorf("MCP write tools are not configured: set MCP_ACCOUNT_SERVER_URL and MCP_ACCOUNT_USER_NAME to bind one stored account")
	}
	account, ok := s.accounts.Get(serverURL, userName)
	if !ok {
		return Account{}, fmt.Errorf("configured MCP write account was not found")
	}
	if strings.TrimSpace(account.APIKey) == "" {
		return Account{}, fmt.Errorf("configured MCP write account has no Immich API key")
	}
	return account, nil
}

type mcpAssetArgs struct {
	AssetID string `json:"assetId"`
}

// mcpDecodeStrictArgs decodes a single JSON object and rejects unknown fields
// and trailing data so write arguments are validated exactly.
func mcpDecodeStrictArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return fmt.Errorf("tool arguments are required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return fmt.Errorf("invalid tool arguments: unknown field")
		}
		return fmt.Errorf("invalid tool arguments")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("invalid tool arguments: unexpected trailing data")
	}
	return nil
}

func mcpParseAssetArgs(raw json.RawMessage) (string, error) {
	var args mcpAssetArgs
	if err := mcpDecodeStrictArgs(raw, &args); err != nil {
		return "", err
	}
	if args.AssetID == "" {
		return "", fmt.Errorf("assetId is required")
	}
	if !mcpAssetIDPattern.MatchString(args.AssetID) {
		return "", fmt.Errorf("invalid assetId")
	}
	return args.AssetID, nil
}

// mcpImmichWrite performs one fixed, allowlisted Immich API request using the
// bound account's stored API key. The key is never logged or returned.
func (s *Server) mcpImmichWrite(account Account, method, path string, body any) (int, error) {
	base, err := parseServerURL(account.ServerURL)
	if err != nil {
		return 0, fmt.Errorf("bound account has an invalid Immich server URL")
	}
	target := *base
	target.Path = strings.TrimRight(base.Path, "/") + path
	target.RawQuery = ""
	target.Fragment = ""

	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("failed to encode upstream request")
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, target.String(), reader)
	if err != nil {
		return 0, fmt.Errorf("failed to build upstream request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-api-key", account.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := s.httpClient().Do(req)
	if err != nil {
		return 0, fmt.Errorf("immich request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return resp.StatusCode, fmt.Errorf("immich rejected the bound account credentials (status 401)")
		case http.StatusForbidden:
			return resp.StatusCode, fmt.Errorf("immich denied the request (status 403)")
		case http.StatusNotFound:
			return resp.StatusCode, fmt.Errorf("immich resource not found (status 404)")
		default:
			return resp.StatusCode, fmt.Errorf("immich request failed with status %d", resp.StatusCode)
		}
	}
	return resp.StatusCode, nil
}

func (s *Server) mcpCallWriteTool(name string, rawArgs json.RawMessage) (any, error) {
	account, err := s.mcpBoundAccount()
	if err != nil {
		return nil, err
	}
	switch name {
	case "keep_asset", "trash_asset", "restore_asset", "favorite_asset":
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
	assetID, err := mcpParseAssetArgs(rawArgs)
	if err != nil {
		return nil, err
	}

	switch name {
	case "keep_asset":
		// Mirrors the app's local keep action: counter update only.
		s.stats.IncrementKept(account.ServerURL, account.UserName, 1)
		return map[string]any{
			"assetId":        assetID,
			"action":         "keep",
			"kept":           true,
			"immichModified": false,
		}, nil

	case "trash_asset":
		if _, err := s.mcpImmichWrite(account, http.MethodDelete, "/api/assets", map[string]any{
			"ids":   []string{assetID},
			"force": false,
		}); err != nil {
			return nil, err
		}
		s.stats.IncrementDeleted(account.ServerURL, account.UserName, 1)
		return map[string]any{
			"assetId": assetID,
			"action":  "trash",
			"trashed": true,
			"force":   false,
		}, nil

	case "restore_asset":
		if _, err := s.mcpImmichWrite(account, http.MethodPost, "/api/trash/restore/assets", map[string]any{
			"ids": []string{assetID},
		}); err != nil {
			return nil, err
		}
		s.stats.IncrementDeleted(account.ServerURL, account.UserName, -1)
		return map[string]any{
			"assetId":  assetID,
			"action":   "restore",
			"restored": true,
		}, nil

	case "favorite_asset":
		if _, err := s.mcpImmichWrite(account, http.MethodPut, "/api/assets/"+url.PathEscape(assetID), map[string]any{
			"isFavorite": true,
		}); err != nil {
			return nil, err
		}
		s.stats.IncrementKept(account.ServerURL, account.UserName, 1)
		return map[string]any{
			"assetId":    assetID,
			"action":     "favorite",
			"isFavorite": true,
		}, nil
	}
	return nil, fmt.Errorf("unknown tool: %s", name)
}
