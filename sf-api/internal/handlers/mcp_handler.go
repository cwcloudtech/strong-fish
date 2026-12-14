package handlers

// Built-in MCP server (POST /v1/ai/mcp): exposes strong-fish's coaching assistant — its
// tool and its skills — to any external LLM (Claude Desktop, an IDE, a custom agent) over
// the Model Context Protocol. Streamable HTTP without sessions: POST carries every JSON-RPC
// request; GET/DELETE return 405 (no SSE stream, no Mcp-Session-Id). Ported from cwclock's
// and uprodit's /v*/ai/mcp. It is a thin JSON-RPC envelope over the existing chat machinery —
// tools()/runTool()/withToolKey() and the embedded assistant skills.
//
// Auth is the API's own, by key: an X-Api-Key, or an Authorization: Bearer the MCPBearerKey
// shim moves onto X-Api-Key (a JWT bearer is left for the Auth middleware to read natively).
// The LLM has exactly its member's rights; each tool call runs under a freshly minted,
// short-lived ai-agent-* key, deleted right after. Writes are still the strong_fish_api
// tool's own preview → the member's own yes → execute handshake, so nothing records a
// session without the member confirming the exact write — there is no separate irreversible
// tool to withhold here.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"strong-fish-api/internal/ai"
	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/templates"
)

const (
	mcpMaxBody       = 4 << 20 // 4 MiB request-body cap
	mcpBatchMax      = 20
	mcpSkillToolName = "strong_fish_skill"
	mcpPromptName    = "strong_fish_assistant"
)

// mcpVersions are the MCP protocol revisions this server understands, newest first.
var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const mcpInstructions = "strong-fish is a strength-training coach for athletes and clubs — programmes, " +
	"sessions, one-rep maxes, bar-speed (VBT) and fitness data. Call strong_fish_skill first: it gives " +
	"the assistant's coaching instructions and how its API tool is used (also available as the " +
	mcpPromptName + " prompt and as resources). Then use strong_fish_api to read the member's own data " +
	"(method GET) and, only to record a training session, to write (method POST/PUT). Every call runs " +
	"with the member's OWN permissions: when one is forbidden, say so and don't retry. A write is " +
	"two-step — preview without a confirm token, state the exact change to the member, and execute only " +
	"after their own next message says yes with the SAME confirm token. Never repeat nor keep a token, " +
	"an API key, a password or any other credential."

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

func mcpFail(id json.RawMessage, code int, message string) *mcpResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return &mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpError{Code: code, Message: message}}
}

// writeMCP encodes an MCP body verbatim — NOT via writeJSON, so the protocol's empty
// capability objects and a false isError survive rather than being stripped.
func writeMCP(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

// MCPBearerKey lets a client that can only send Authorization: Bearer present a strong-fish
// API key that way: it moves the Bearer token onto X-Api-Key (which the Auth middleware
// checks first), unless X-Api-Key is already set. A JWT-shaped token (three dot-separated
// segments) is left alone, since Auth reads a session JWT from Authorization: Bearer natively.
func MCPBearerKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			token = strings.TrimSpace(token)
			if token != "" && r.Header.Get("X-Api-Key") == "" && !looksLikeJWT(token) {
				r.Header.Set("X-Api-Key", token)
				r.Header.Del("Authorization")
			}
		}
		next.ServeHTTP(w, r)
	})
}

// looksLikeJWT is true for a compact JWS (header.payload.signature): exactly two dots and no
// spaces. A strong-fish API key has neither, so it is moved to X-Api-Key instead.
func looksLikeJWT(token string) bool {
	return strings.Count(token, ".") == 2 && !strings.ContainsAny(token, " \t")
}

// MCP is the POST handler: one JSON-RPC request or a batch array (max 20). A notification
// (no id) gets 202 with no body.
func (h *AIHandler) MCP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcpMaxBody))
	if err != nil {
		writeMCP(w, http.StatusRequestEntityTooLarge, mcpFail(nil, -32600, "The request is too large"))
		return
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '[' {
		var batch []mcpRequest
		if json.Unmarshal(raw, &batch) != nil || len(batch) == 0 || len(batch) > mcpBatchMax {
			writeMCP(w, http.StatusBadRequest, mcpFail(nil, -32600, "Invalid batch"))
			return
		}
		out := []*mcpResponse{}
		for _, req := range batch {
			if resp := h.mcpHandle(r, req); resp != nil {
				out = append(out, resp)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeMCP(w, http.StatusOK, out)
		return
	}
	var req mcpRequest
	if json.Unmarshal(raw, &req) != nil {
		writeMCP(w, http.StatusBadRequest, mcpFail(nil, -32700, "Parse error"))
		return
	}
	resp := h.mcpHandle(r, req)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeMCP(w, http.StatusOK, resp)
}

// MCPNoStream answers GET/DELETE on the MCP endpoint: there is no stream nor session.
func (h *AIHandler) MCPNoStream(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodPost)
	writeMCP(w, http.StatusMethodNotAllowed, mcpFail(nil, -32000, "Use POST: this server has no stream nor session"))
}

// mcpHandle dispatches one JSON-RPC request. A notification (no/null id) returns nil (→ 202).
func (h *AIHandler) mcpHandle(r *http.Request, req mcpRequest) *mcpResponse {
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return nil
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		return mcpFail(req.ID, -32600, "Invalid request")
	}
	ok := func(result any) *mcpResponse { return &mcpResponse{JSONRPC: "2.0", ID: req.ID, Result: result} }

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := mcpVersions[0]
		for _, v := range mcpVersions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		return ok(map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "prompts": map[string]any{}},
			"serverInfo":      map[string]any{"name": "strong-fish", "title": "strong-fish", "version": h.version},
			"instructions":    mcpInstructions,
		})
	case "ping":
		return ok(map[string]any{})
	case "tools/list":
		return ok(map[string]any{"tools": h.mcpTools()})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			return mcpFail(req.ID, -32602, "Invalid params")
		}
		text, isError, known := h.mcpCall(r, p.Name, p.Arguments)
		if !known {
			return mcpFail(req.ID, -32602, "Unknown tool: "+p.Name)
		}
		return ok(map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError})
	case "resources/list":
		list := []map[string]any{}
		for _, k := range mcpSkillResources() {
			list = append(list, map[string]any{"uri": k.uri, "name": k.name, "title": k.title, "description": k.description, "mimeType": "text/markdown"})
		}
		return ok(map[string]any{"resources": list})
	case "resources/templates/list":
		return ok(map[string]any{"resourceTemplates": []any{}})
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Params, &p)
		for _, k := range mcpSkillResources() {
			if k.uri == p.URI {
				return ok(map[string]any{"contents": []map[string]any{{"uri": k.uri, "mimeType": "text/markdown", "text": k.text}}})
			}
		}
		return mcpFail(req.ID, -32002, "Resource not found")
	case "prompts/list":
		return ok(map[string]any{"prompts": []map[string]any{{"name": mcpPromptName, "title": "strong-fish assistant",
			"description": "Work as strong-fish's coaching assistant: how it answers, and how it uses the API tool."}}})
	case "prompts/get":
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.Name != mcpPromptName {
			return mcpFail(req.ID, -32602, "Unknown prompt: "+p.Name)
		}
		return ok(map[string]any{"description": "strong-fish's coaching assistant", "messages": []map[string]any{{"role": "user",
			"content": map[string]any{"type": "text", "text": templates.CoachSkill + "\n\n" + templates.AssistantToolSkill}}}})
	}
	return mcpFail(req.ID, -32601, "Method not found: "+req.Method)
}

// mcpTools is tools/list: the synthetic read-only strong_fish_skill, then the assistant's
// own catalogue (the strong_fish_api tool, offered only when a loopback base is wired), each
// with its JSON input schema.
func (h *AIHandler) mcpTools() []map[string]any {
	out := []map[string]any{{
		"name":        mcpSkillToolName,
		"title":       "strong-fish skills",
		"annotations": map[string]any{"readOnlyHint": true, "openWorldHint": false},
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		"description": "The skills of strong-fish's coaching assistant: how it answers, and how its API tool is used (reads, and the preview → confirm → execute handshake for a write). Read it once, before the other tool.",
	}}
	for _, t := range h.tools() {
		out = append(out, map[string]any{
			"name": t.Name, "description": t.Description, "inputSchema": t.Parameters,
			"annotations": map[string]any{"readOnlyHint": false, "openWorldHint": false},
		})
	}
	return out
}

// mcpCall is tools/call: the skill tool returns the skills; the strong_fish_api tool mints a
// scoped ai-agent key and runs via the shared runTool (whose own allowlist and confirm
// handshake gate every write). Returns (text, isError, known); an unknown/unoffered tool →
// known=false.
func (h *AIHandler) mcpCall(r *http.Request, name string, raw json.RawMessage) (text string, isError, known bool) {
	if name == mcpSkillToolName {
		return mcpSkillBundle(), false, true
	}
	if name != toolSfAPIName {
		return "", false, false
	}
	if h.selfURL == "" {
		// The tool is not offered when no loopback base is wired (tools/list omits it too).
		return "", false, false
	}
	if _, ok := middleware.UserIDFromContext(r.Context()); !ok {
		return mcpToolError("authentication required"), true, true
	}
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	// A freshly minted, short-lived ai-agent-* key for this call alone, deleted right after;
	// the member's own credential is never forwarded (see withToolKey / selfCall).
	r, release := h.withToolKey(r)
	defer release()
	text = h.runTool(r, ai.ToolCall{Name: name, Args: raw})
	// isError when the tool result carries an error, a forbidden/revoked flag, or a >=400 status.
	var res struct {
		Error     string `json:"error"`
		Status    int    `json:"status"`
		Forbidden bool   `json:"forbidden"`
		Revoked   bool   `json:"revoked"`
	}
	_ = json.Unmarshal([]byte(text), &res)
	return text, res.Error != "" || res.Forbidden || res.Revoked || res.Status >= 400, true
}

type mcpSkillRes struct{ uri, name, title, description, text string }

// mcpSkillResources is the per-skill resource list: the coaching instructions, the API-tool
// guide, the fitness-reading skill and the session-review skill.
func mcpSkillResources() []mcpSkillRes {
	return []mcpSkillRes{
		{"strong-fish://skills/coach", "coach", "coaching", "How the assistant coaches and answers", templates.CoachSkill},
		{"strong-fish://skills/api", "api", "strong-fish API tool", "How the assistant uses the API tool: reads, and the confirmed-write handshake", templates.AssistantToolSkill},
		{"strong-fish://skills/roster", "roster", "coach roster", "How the assistant gives a coach their athletes' last sessions and reads a named block/session", templates.RosterSkill},
		{"strong-fish://skills/health", "health", "fitness reading", "How the assistant reads a member's fitness and health data", templates.HealthSkill},
		{"strong-fish://skills/feedback", "feedback", "session review", "How the assistant reviews a finished training session", templates.FeedbackSkill},
	}
}

// mcpSkillBundle is every skill joined for the strong_fish_skill tool — the whole of how the
// assistant works, in one read.
func mcpSkillBundle() string {
	return strings.Join([]string{
		templates.CoachSkill,
		templates.AssistantToolSkill,
		templates.RosterSkill,
		templates.HealthSkill,
		templates.FeedbackSkill,
	}, "\n\n---\n\n")
}

func mcpToolError(message string) string {
	b, _ := json.Marshal(map[string]any{"error": message})
	return string(b)
}

// mcpJSONRPCDoc documents the MCP JSON-RPC request body for OpenAPI (the wire envelope uses
// json.RawMessage for id/params, which reflects poorly).
type mcpJSONRPCDoc struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}
