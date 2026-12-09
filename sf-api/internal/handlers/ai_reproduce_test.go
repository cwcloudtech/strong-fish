package handlers

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"

	"strong-fish-api/internal/ai"
	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/models"
)

// The request to reproduce of a failed chat prompt (global/ai-instruct-5).

// syncBuffer is a log sink safe for the handler's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// chatFailure runs one question through answer behind the request
// instrumentation, with the logs and the [ERROR] alert captured.
func chatFailure(t *testing.T, h *AIHandler, conn models.AIConnection, question string,
	tools []ai.Tool) (errorBody, int, string, string) {
	t.Helper()
	logs := &syncBuffer{}
	previous := slog.Default()
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previous) })

	var alert strings.Builder
	handler := middleware.Instrument(otel.Tracer("test"), logger, nil,
		func(method, route string, status int, cid, detail string) {
			alert.WriteString(method + " " + route + " " + cid + " " + detail)
		})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.answer(w, r, "u-1", conn, "chat", ai.Request{
			System:   "you are the coach",
			Messages: []ai.Turn{ai.TurnOf(models.ChatRoleUser, question)},
			Tools:    tools,
		})
	}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, memberChatRequest())

	var body errorBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return body, w.Code, logs.String(), alert.String()
}

// A provider failing on the second round of an agent loop: the 502 carries the
// failed request with the key, the extra header values, the per-prompt tool
// key (and its ai-agent- name) and every secret-looking field of the tool
// result as *******; the logs and the alert carry none of it.
func TestChatFailureCarriesMaskedRequest(t *testing.T) {
	const (
		apiKey      = "sk-live-0123456789"
		headerValue = "tenant-secret-value"
		bodyOnly    = "tok-only-in-the-body"
	)
	h, _, done := newToolHandler(t)
	t.Cleanup(done)
	// The loopback API answers the tool with the key it was called with, an
	// assistant key's name and a token of its own.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys":         []map[string]string{{"description": "ai-agent-abc123", "api_key": r.Header.Get("X-Api-Key")}},
			"access_token": bodyOnly,
			"echo":         "called with " + r.Header.Get("X-Api-Key"),
		})
	}))
	t.Cleanup(api.Close)
	h.WithLoopback(api.URL)
	h.WithToolKeys(&fakeToolKeys{}, 0)

	rounds := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rounds++
		if rounds == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1",
				"type":"function","function":{"name":"strong_fish_api",
				"arguments":"{\"path\":\"/v1/users/me/api-keys\"}"}}]}}]}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	t.Cleanup(provider.Close)
	conn := models.AIConnection{
		Provider: "openai", Format: models.AIFormatOpenAI, BaseURL: provider.URL,
		Model: "gpt-4o-mini", Token: apiKey, MaxTokens: 512,
		Headers: []models.AIHeader{{Name: "X-Tenant", Value: headerValue, HasValue: true}},
	}

	body, status, logs, alert := chatFailure(t, h, conn,
		"my header is "+headerValue+" and my key "+apiKey, h.tools())
	if status != http.StatusBadGateway || body.I18nCode != CodeAIRefused || body.Request == nil ||
		body.TokenRequest != nil {
		t.Fatalf("status %d, body %+v", status, body)
	}
	request := body.Request
	if request.Method != http.MethodPost || !strings.HasSuffix(request.URL, "/chat/completions") {
		t.Errorf("request line: %s %s", request.Method, request.URL)
	}
	if got := request.Headers["Authorization"]; got != "Bearer "+ai.Masked {
		t.Errorf("Authorization: %q", got)
	}
	if got := request.Headers["X-Tenant"]; got != ai.Masked {
		t.Errorf("X-Tenant: %q", got)
	}
	if request.Headers["Content-Type"] != "application/json" {
		t.Errorf("Content-Type: %q", request.Headers["Content-Type"])
	}
	// The body as sent: the tool definitions, the tool call and its result are
	// all there, with the secrets masked.
	for _, want := range []string{"strong_fish_api", "you are the coach", "/v1/users/me/api-keys",
		`\\\"access_token\\\":\\\"` + ai.Masked + `\\\"`, `\\\"api_key\\\":\\\"` + ai.Masked + `\\\"`, "my header is " + ai.Masked} {
		if !strings.Contains(request.Body, want) {
			t.Errorf("body misses %q: %s", want, request.Body)
		}
	}
	encoded, _ := json.Marshal(request)
	assertNoneOf(t, "request", string(encoded), apiKey, headerValue, "minted-token", bodyOnly, "ai-agent-abc123")

	// Never in the logs nor in the alert.
	assertNoneOf(t, "logs", logs, apiKey, headerValue, "minted-token", ai.Masked, "access_token")
	assertNoneOf(t, "alert", alert, apiKey, headerValue, "minted-token", ai.Masked, "access_token")
}

// A network error is an upstream failure too: the request comes back.
func TestChatNetworkErrorCarriesRequest(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	url := closed.URL
	closed.Close()
	h := &AIHandler{client: ai.New()}
	conn := models.AIConnection{
		Provider: "gemini", Format: models.AIFormatGemini, BaseURL: url + "/v1beta",
		Model: "gemini-pro", Token: "AIza-secret-1",
	}
	body, status, _, _ := chatFailure(t, h, conn, "hello", nil)
	if status != http.StatusBadGateway || body.I18nCode != CodeUpstream || body.Request == nil {
		t.Fatalf("status %d, body %+v", status, body)
	}
	if body.Request.Headers["x-goog-api-key"] != ai.Masked ||
		body.Request.URL != url+"/v1beta/models/gemini-pro:generateContent" {
		t.Errorf("request: %+v", body.Request)
	}
}

// The OIDC token endpoint failing: the token request, with the signed
// assertion masked, and no model request.
func TestChatOIDCTokenFailureCarriesTokenRequest(t *testing.T) {
	var assertion string
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		assertion = r.PostForm.Get("client_assertion")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
	}))
	defer tokenServer.Close()
	h := &AIHandler{client: ai.New()}
	conn := models.AIConnection{
		Provider: models.AIFormatOIDC, Format: models.AIFormatOIDC, BaseURL: "https://gw.example", Model: "m",
		OIDC: &models.AIOIDCSettings{TokenURL: tokenServer.URL, Credentials: pemKey(t),
			ClientID: "client-1", KeyID: "kid-1", P12Password: "p12-password-1"},
	}
	body, status, logs, _ := chatFailure(t, h, conn, "hello", nil)
	if status != http.StatusBadGateway || body.Request != nil || body.TokenRequest == nil {
		t.Fatalf("status %d, body %+v", status, body)
	}
	token := body.TokenRequest
	if assertion == "" || strings.Contains(token.Body, assertion) ||
		!strings.Contains(token.Body, "client_assertion="+ai.Masked) ||
		!strings.Contains(token.Body, "grant_type=client_credentials") || token.URL != tokenServer.URL {
		t.Errorf("token request: %+v", token)
	}
	assertNoneOf(t, "logs", logs, assertion, ai.Masked)
}

// A failure that is not the provider's carries no request.
func TestChatNotConfiguredCarriesNoRequest(t *testing.T) {
	h := &AIHandler{client: ai.New()}
	body, status, _, _ := chatFailure(t, h, models.AIConnection{Provider: "openai"}, "hello", nil)
	if status != http.StatusPreconditionRequired || body.Request != nil || body.TokenRequest != nil {
		t.Fatalf("status %d, body %+v", status, body)
	}
}
