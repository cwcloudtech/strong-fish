package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// initialize negotiates a known protocol version and reports strong-fish's serverInfo.
func TestMCPInitialize(t *testing.T) {
	h := &AIHandler{version: "9.9.9"}
	rec := httptest.NewRecorder()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	h.MCP(rec, httptest.NewRequest(http.MethodPost, "/v1/ai/mcp", strings.NewReader(body)))

	var resp struct {
		Result struct {
			ProtocolVersion string                         `json:"protocolVersion"`
			ServerInfo      struct{ Name, Version string } `json:"serverInfo"`
			Capabilities    map[string]any                 `json:"capabilities"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad json: %v (%s)", err, rec.Body.String())
	}
	if resp.Result.ProtocolVersion != "2025-06-18" {
		t.Errorf("protocolVersion = %q, want echoed 2025-06-18", resp.Result.ProtocolVersion)
	}
	if resp.Result.ServerInfo.Name != "strong-fish" || resp.Result.ServerInfo.Version != "9.9.9" {
		t.Errorf("serverInfo = %+v, want {strong-fish 9.9.9}", resp.Result.ServerInfo)
	}
	// The empty capability objects must survive (writeMCP bypasses null-stripping).
	for _, capability := range []string{"tools", "resources", "prompts"} {
		if _, ok := resp.Result.Capabilities[capability]; !ok {
			t.Errorf("capabilities missing %q: %s", capability, rec.Body.String())
		}
	}
}

// An unknown protocol version falls back to the newest the server speaks.
func TestMCPInitializeUnknownVersion(t *testing.T) {
	h := &AIHandler{}
	rec := httptest.NewRecorder()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`
	h.MCP(rec, httptest.NewRequest(http.MethodPost, "/v1/ai/mcp", strings.NewReader(body)))

	var resp struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad json: %v (%s)", err, rec.Body.String())
	}
	if resp.Result.ProtocolVersion != mcpVersions[0] {
		t.Errorf("protocolVersion = %q, want newest %q", resp.Result.ProtocolVersion, mcpVersions[0])
	}
}

// A GET/DELETE is 405 with Allow: POST.
func TestMCPNoStream(t *testing.T) {
	h := &AIHandler{}
	rec := httptest.NewRecorder()
	h.MCPNoStream(rec, httptest.NewRequest(http.MethodGet, "/v1/ai/mcp", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Errorf("GET = %d allow=%q, want 405 POST", rec.Code, rec.Header().Get("Allow"))
	}
}

// A notification (no id) is accepted with no body (202).
func TestMCPNotification(t *testing.T) {
	h := &AIHandler{}
	rec := httptest.NewRecorder()
	body := `{"jsonrpc":"2.0","method":"initialized"}`
	h.MCP(rec, httptest.NewRequest(http.MethodPost, "/v1/ai/mcp", strings.NewReader(body)))
	if rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != "" {
		t.Errorf("notification = %d body=%q, want 202 empty", rec.Code, rec.Body.String())
	}
}

// tools/list always exposes the synthetic skill tool, and the strong_fish_api tool only
// when a loopback base is wired (so it is actually callable).
func TestMCPToolsList(t *testing.T) {
	names := func(h *AIHandler) map[string]bool {
		out := map[string]bool{}
		for _, tool := range h.mcpTools() {
			out[tool["name"].(string)] = true
		}
		return out
	}

	bare := names(&AIHandler{})
	if !bare[mcpSkillToolName] {
		t.Errorf("tools/list missing %q", mcpSkillToolName)
	}
	if bare[toolSfAPIName] || bare[toolAthletesLastSessionsName] {
		t.Errorf("tools/list must NOT offer the API tools with no loopback base wired")
	}

	wired := names(&AIHandler{selfURL: "http://127.0.0.1:65535"})
	for _, want := range []string{mcpSkillToolName, toolSfAPIName, toolAthletesLastSessionsName} {
		if !wired[want] {
			t.Errorf("tools/list with loopback wired = %v, missing %q", wired, want)
		}
	}
}

// tools/call on the skill tool returns the skill bundle; an unknown tool is reported unknown;
// the API tool is unknown when no loopback base is wired.
func TestMCPCallSkillAndUnknown(t *testing.T) {
	h := &AIHandler{}
	req := httptest.NewRequest(http.MethodPost, "/v1/ai/mcp", nil)

	text, isErr, known := h.mcpCall(req, mcpSkillToolName, nil)
	if !known || isErr || text != mcpSkillBundle() {
		t.Errorf("skill tool: known=%v isErr=%v text==bundle=%v", known, isErr, text == mcpSkillBundle())
	}

	if _, _, known := h.mcpCall(req, "nope", nil); known {
		t.Errorf("unknown tool reported as known")
	}

	// The API tool is not offered (hence unknown) until a loopback base is wired.
	if _, _, known := h.mcpCall(req, toolSfAPIName, nil); known {
		t.Errorf("%q reported as known with no loopback base wired", toolSfAPIName)
	}
}

// A JWT-shaped Bearer token is left on Authorization; any other Bearer token is moved to
// X-Api-Key so the Auth middleware reads it as an API key.
func TestMCPBearerKey(t *testing.T) {
	run := func(authHeader, existingKey string) (apiKey, auth string) {
		var got *http.Request
		MCPBearerKey(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r })).
			ServeHTTP(httptest.NewRecorder(), func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/v1/ai/mcp", nil)
				if authHeader != "" {
					r.Header.Set("Authorization", authHeader)
				}
				if existingKey != "" {
					r.Header.Set("X-Api-Key", existingKey)
				}
				return r
			}())
		return got.Header.Get("X-Api-Key"), got.Header.Get("Authorization")
	}

	if key, auth := run("Bearer sfk_abc123", ""); key != "sfk_abc123" || auth != "" {
		t.Errorf("api-key bearer: X-Api-Key=%q Authorization=%q, want key moved", key, auth)
	}
	if key, auth := run("Bearer eyJhbGci.eyJzdWIi.sig", ""); key != "" || auth != "Bearer eyJhbGci.eyJzdWIi.sig" {
		t.Errorf("JWT bearer: X-Api-Key=%q Authorization=%q, want JWT left on Authorization", key, auth)
	}
	if key, _ := run("Bearer sfk_abc123", "sfk_existing"); key != "sfk_existing" {
		t.Errorf("existing X-Api-Key overwritten: %q", key)
	}
}

// resources/read returns a known skill and reports an unknown uri as not found.
func TestMCPResourcesRead(t *testing.T) {
	h := &AIHandler{}
	call := func(uri string) *mcpResponse {
		params, _ := json.Marshal(map[string]string{"uri": uri})
		return h.mcpHandle(httptest.NewRequest(http.MethodPost, "/v1/ai/mcp", nil),
			mcpRequest{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "resources/read", Params: params})
	}

	if resp := call("strong-fish://skills/coach"); resp.Error != nil {
		t.Errorf("reading a known resource errored: %+v", resp.Error)
	}
	if resp := call("strong-fish://skills/does-not-exist"); resp.Error == nil {
		t.Errorf("reading an unknown resource did not error")
	}
}
