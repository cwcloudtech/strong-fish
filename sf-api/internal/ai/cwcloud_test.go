package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"strong-fish-api/internal/models"
)

// CWCloud's prompt API is the one format in this package that is not a vendor's
// own, and every way it differs is a way a mistake would pass silently: a
// payload the server accepts but ignores, a usage object read as zeros, an
// error envelope shown to a member in place of the sentence inside it. These
// tests put a stub CWAI behind a connection and read what was actually sent.

// cwcloudConnection is a connection pointed at a stub.
func cwcloudConnection(baseURL, model string) models.AIConnection {
	return models.AIConnection{
		Provider: "cwcloud", Format: models.AIFormatCWCloud, BaseURL: baseURL,
		Model: model, Token: "cwc-key", MaxTokens: 500,
	}
}

// TestTheCWCloudFormatSpeaksCWAI covers the differences that would each break
// quietly: the model travels in `adapter`, a turn's text is in `message` rather
// than `content`, the instructions are in the dedicated `system` field, and the
// tools travel in CWAI's own {name, description, parameters} shape.
func TestTheCWCloudFormatSpeaksCWAI(t *testing.T) {
	var sent map[string]any
	var authToken, path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		authToken = r.Header.Get("X-Auth-Token")
		_ = json.NewDecoder(r.Body).Decode(&sent)
		// 201, not 200 - and the answer is read all the same.
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"ok","response":"Three sets at 100kg.",
			"model":"mistral-medium-2505","prompt_id":7,"cid":"abc",
			"usage":{"prompt":8,"completion":10,"total":18,"cached":2}}`))
	}))
	defer server.Close()

	answer, err := New().Ask(context.Background(), cwcloudConnection(server.URL, "mistral-medium"),
		Request{
			System:   "You are the strong-fish coach",
			Messages: []Turn{TurnOf(models.ChatRoleUser, "what did I squat?")},
			Tools: []Tool{{Name: "strong_fish_api", Description: "read the API",
				Parameters: map[string]any{"type": "object"}}},
		})
	if err != nil {
		t.Fatalf("ask: %v", err)
	}

	if path != "/v1/ai/prompt" {
		t.Errorf("path = %q, want the prompt endpoint", path)
	}
	if authToken != "cwc-key" {
		t.Errorf("X-Auth-Token = %q, want the connection's key", authToken)
	}
	if sent["adapter"] != "mistral-medium" {
		t.Errorf("adapter = %v, want the model named in CWAI's own field", sent["adapter"])
	}
	if _, ok := sent["model"]; ok {
		t.Errorf("CWAI takes no model field: %+v", sent)
	}
	tools, _ := sent["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v, want the one offered", sent["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if tool["name"] != "strong_fish_api" || tool["description"] != "read the API" {
		t.Errorf("tool = %+v, want name and description", tool)
	}
	if params, _ := tool["parameters"].(map[string]any); params["type"] != "object" {
		t.Errorf("tool parameters = %+v, want the JSON schema object", tool["parameters"])
	}
	if sent["system"] != "You are the strong-fish coach" {
		t.Errorf("system = %v, want the instructions in CWAI's own field", sent["system"])
	}
	if history, ok := sent["enable_history"].(bool); !ok || history {
		t.Errorf("enable_history = %v, want false - this app keeps the conversation, "+
			"and a member's CWCloud history is not ours to fill", sent["enable_history"])
	}
	settings, _ := sent["settings"].(map[string]any)
	if settings == nil || settings["max_tokens"] != float64(500) {
		t.Errorf("settings = %+v, want the answer capped by the connection", settings)
	}

	turns, _ := sent["messages"].([]any)
	if len(turns) != 1 {
		t.Fatalf("messages = %+v, want the question alone - no system turn any more", turns)
	}
	first, _ := turns[0].(map[string]any)
	if first["role"] != models.ChatRoleUser || first["message"] != "what did I squat?" {
		t.Errorf("turn = %+v, want the question in `message`", first)
	}
	if _, ok := first["content"]; ok {
		t.Errorf("a turn's text is in `message`, never `content`: %+v", first)
	}

	if answer.Message != "Three sets at 100kg." {
		t.Errorf("message = %q", answer.Message)
	}
	// What CWCloud actually spent, not the adapter that was asked for.
	if answer.Model != "mistral-medium-2505" {
		t.Errorf("model = %q, want what CWCloud reported", answer.Model)
	}
	if answer.Tokens != (Usage{Input: 8, Output: 10, Cached: 2}) {
		t.Errorf("tokens = %+v, want CWAI's prompt/completion/cached read across - "+
			"a mapper written for OpenAI's names bills this member zero", answer.Tokens)
	}
}

// A conversation reaches CWAI whole: plain turns keep their roles, the
// assistant's tool calls travel with object args, and a tool result carries
// both the call id and the tool name (a Gemini-backed adapter matches on the
// name). An empty plain turn would be refused, so it is dropped.
func TestACWCloudTranscriptCarriesToolTurns(t *testing.T) {
	var sent map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"ok","response":"ok"}`))
	}))
	defer server.Close()

	_, err := New().Ask(context.Background(), cwcloudConnection(server.URL, "claude-sonnet"), Request{
		Messages: []Turn{
			TurnOf(models.ChatRoleUser, "hello"),
			TurnOf(models.ChatRoleAssistant, "hello yourself"),
			TurnOf(models.ChatRoleUser, ""),
			TurnOf(models.ChatRoleUser, "my block?"),
			{Role: models.ChatRoleAssistant, ToolCalls: []ToolCall{
				{ID: "c1", Name: "strong_fish_api", Args: json.RawMessage(`{"k":"v"}`)},
			}},
			{Role: RoleTool, ToolCallID: "c1", ToolName: "strong_fish_api", Text: `{"status":200}`},
		},
	})
	if err != nil {
		t.Fatalf("ask: %v", err)
	}

	// No tools offered still means an array, never absent: without `tools`
	// CWCloud would answer with its own assistant instead of this app's.
	if tools, ok := sent["tools"].([]any); !ok || len(tools) != 0 {
		t.Errorf("tools = %#v, want an empty array", sent["tools"])
	}

	turns, _ := sent["messages"].([]any)
	if len(turns) != 5 {
		t.Fatalf("messages = %+v, want the five turns that can travel", turns)
	}
	wantRoles := []string{models.ChatRoleUser, models.ChatRoleAssistant, models.ChatRoleUser,
		models.ChatRoleAssistant, RoleTool}
	for i, want := range wantRoles {
		turn, _ := turns[i].(map[string]any)
		if turn["role"] != want {
			t.Errorf("turn %d role = %v, want %q", i, turn["role"], want)
		}
	}
	call, _ := turns[3].(map[string]any)
	if message, ok := call["message"].(string); !ok || message != "" {
		t.Errorf("the tool-call turn carries an empty message: %+v", call)
	}
	calls, _ := call["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("tool_calls = %+v, want the one call", call["tool_calls"])
	}
	first, _ := calls[0].(map[string]any)
	args, isObject := first["args"].(map[string]any)
	if first["id"] != "c1" || first["name"] != "strong_fish_api" || !isObject || args["k"] != "v" {
		t.Errorf("call = %+v, want id, name and args as an object", first)
	}
	result, _ := turns[4].(map[string]any)
	if result["tool_call_id"] != "c1" || result["tool_name"] != "strong_fish_api" ||
		result["message"] != `{"status":200}` {
		t.Errorf("tool result = %+v, want id, name and the result text", result)
	}
}

// A model asking for a tool answers with tool_calls and an empty response,
// which is not "no answer": the calls come back for the agent loop to run, and
// a call that came without an id is given one.
func TestACWCloudToolCallAnswerIsParsed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"ok","response":"","finish_reason":"tool_calls",
			"tool_calls":[{"id":"c9","name":"strong_fish_api","args":{"method":"GET","path":"/v1/me"}},
				{"name":"strong_fish_api","args":{}}],
			"usage":{"prompt":4,"completion":2,"total":6,"cached":0}}`))
	}))
	defer server.Close()

	answer, err := New().Ask(context.Background(), cwcloudConnection(server.URL, "gemini-flash"),
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "who am I?")},
			Tools: []Tool{{Name: "strong_fish_api"}}})
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	if answer.Message != "" {
		t.Errorf("message = %q, want empty", answer.Message)
	}
	if len(answer.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v, want two", answer.ToolCalls)
	}
	first := answer.ToolCalls[0]
	var args map[string]string
	if first.ID != "c9" || first.Name != "strong_fish_api" ||
		json.Unmarshal(first.Args, &args) != nil || args["path"] != "/v1/me" {
		t.Errorf("first call = %+v (%s)", first, first.Args)
	}
	if answer.ToolCalls[1].ID == "" {
		t.Error("a call with no id should be given one, or its result cannot be matched")
	}
	if answer.Tokens != (Usage{Input: 4, Output: 2}) {
		t.Errorf("tokens = %+v", answer.Tokens)
	}
}

// Neither prose nor a call is still no answer.
func TestACWCloudEmptyAnswerIsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"ok","response":"","tool_calls":[]}`))
	}))
	defer server.Close()

	if _, err := New().Ask(context.Background(), cwcloudConnection(server.URL, "x"),
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}}); err == nil {
		t.Fatal("an answer with neither text nor tool calls should be an error")
	}
}

// The answer is a string or an array of them - both shapes come back from the
// same endpoint, depending on the adapter behind it.
func TestACWCloudAnswerMayBeAList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"ok","response":["Week one: squat.","Week two: deadlift."]}`))
	}))
	defer server.Close()

	// Also the /v1 root as a base: the endpoint is appended.
	answer, err := New().Ask(context.Background(),
		cwcloudConnection(server.URL+"/v1", "claude-sonnet"),
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "my block?")}})
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	if answer.Message != "Week one: squat.\nWeek two: deadlift." {
		t.Errorf("message = %q, want the lines joined", answer.Message)
	}
	// Nothing reported: a zero count, not a failed answer.
	if answer.Tokens != (Usage{}) {
		t.Errorf("tokens = %+v, want zeros", answer.Tokens)
	}
	// With no model reported, the adapter the member chose is what answered.
	if answer.Model != "claude-sonnet" {
		t.Errorf("model = %q, want the adapter's own name as the fallback", answer.Model)
	}
}

// When the model BEHIND CWCloud fails, CWAI answers 424 wrapping the
// provider's own status and body. What the member can act on is that body -
// the key is wrong - not the envelope, so it is what the refusal carries.
func TestACWCloudUpstreamFailureCarriesTheRealCause(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusFailedDependency)
		_, _ = w.Write([]byte(`{"status":"ko","i18n_code":"cwai_upstream_error","cid":"abc",
			"http_code":424,"upstream":{"http_code":401,"body":"Incorrect API key provided",
			"source":"subscription","adapter":"claude-sonnet"}}`))
	}))
	defer server.Close()

	_, err := New().Ask(context.Background(), cwcloudConnection(server.URL, "claude-sonnet"),
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}})

	var refused ErrRefused
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	for _, want := range []string{"401", "Incorrect API key", "claude-sonnet"} {
		if !strings.Contains(refused.Detail, want) {
			t.Errorf("detail = %q, want it to carry %q rather than the envelope",
				refused.Detail, want)
		}
	}
	if strings.Contains(refused.Detail, "cwai_upstream_error") {
		t.Errorf("detail = %q, want the cause and not the wrapper's i18n code", refused.Detail)
	}
}

// A 424 with nothing underneath still has to say something: the envelope's own
// words are then the best there is.
func TestACWCloudFailureWithNoUpstreamFallsBackToItsOwnWords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusFailedDependency)
		_, _ = w.Write([]byte(`{"status":"ko","error":"adapter not granted to this account"}`))
	}))
	defer server.Close()

	_, err := New().Ask(context.Background(), cwcloudConnection(server.URL, "gemini-flash"),
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}})

	var refused ErrRefused
	if !errors.As(err, &refused) || !strings.Contains(refused.Detail, "adapter not granted") {
		t.Fatalf("err = %v, want CWCloud's own words", err)
	}
}

// A refusal can arrive with a 2xx, because CWAI puts the verdict in the body.
// Reading only the HTTP status would turn it into "the provider returned no
// answer", which tells the member nothing about what to fix.
func TestACWCloudRefusalInTheBodyIsStillARefusal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"ko","error":"adapter not found: nope",
			"i18n_code":"cwai_adapter_notfound"}`))
	}))
	defer server.Close()

	_, err := New().Ask(context.Background(), cwcloudConnection(server.URL, "nope"),
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}})

	var refused ErrRefused
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if !strings.Contains(refused.Detail, "adapter not found") {
		t.Errorf("detail = %q, want CWCloud's own words", refused.Detail)
	}
}

// Wherever the base URL stops, the call lands on the prompt endpoint: the
// catalogue's default is the whole address, and somebody who pastes the host or
// the /v1 root should not meet a 404 they have to decode.
func TestTheCWCloudEndpointToleratesAnyBase(t *testing.T) {
	for base, want := range map[string]string{
		"https://api.cwcloud.tech/v1/ai/prompt":  "",
		"https://api.cwcloud.tech/v1/ai/prompt/": "",
		" https://api.cwcloud.tech/v1/ai/prompt": "",
		"https://api.cwcloud.tech/v1":            "/ai/prompt",
		"https://api.cwcloud.tech/v1/":           "/ai/prompt",
		"https://api.cwcloud.tech":               "/v1/ai/prompt",
		"https://cwai.example.com/":              "/v1/ai/prompt",
	} {
		if got := cwcloudEndpoint(base); got != want {
			t.Errorf("cwcloudEndpoint(%q) = %q, want %q", base, got, want)
		}
	}
}

// A connection with no key cannot be spent, and that is not worth a round trip
// to CWCloud.
func TestACWCloudConnectionWithoutAKeyIsNotCalled(t *testing.T) {
	_, err := New().Ask(context.Background(), models.AIConnection{
		Provider: "cwcloud", Format: models.AIFormatCWCloud,
		BaseURL: "https://api.cwcloud.tech/v1/ai/prompt", Model: "claude-sonnet",
	}, Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}})
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}
