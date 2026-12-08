package ai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"strong-fish-api/internal/models"
)

// litellmGateway records what one call carried and answers in the standard's
// shape.
func litellmGateway(t *testing.T, seen *http.Request, body *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = *r.Clone(context.Background())
		raw, _ := io.ReadAll(r.Body)
		*body = string(raw)
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"pong"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"pong"}}]}`))
	}))
}

func TestLiteLLMOpenAISendsTheKeyAsBearer(t *testing.T) {
	var seen http.Request
	var body string
	gateway := litellmGateway(t, &seen, &body)
	defer gateway.Close()

	for _, base := range []string{gateway.URL, gateway.URL + "/v1", gateway.URL + "/v1/"} {
		response, err := New().Ask(context.Background(), models.AIConnection{
			Provider: models.AIFormatLiteLLM, Format: models.AIFormatLiteLLM, BaseURL: base,
			Model: "gw-model", Token: "sk-litellm-1234", Standard: models.AIFormatOpenAI,
		}, Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "ping")}})
		if err != nil || response.Message != "pong" {
			t.Fatalf("%s: %v %+v", base, err, response)
		}
		if seen.URL.Path != "/v1/chat/completions" || seen.Header.Get("Authorization") != "Bearer sk-litellm-1234" ||
			seen.Header.Get("anthropic-version") != "" || !strings.Contains(body, `"model":"gw-model"`) {
			t.Fatalf("%s: sent %s %v %s", base, seen.URL.Path, seen.Header, body)
		}
	}
}

func TestLiteLLMAnthropicSendsTheKeyAsBearer(t *testing.T) {
	var seen http.Request
	var body string
	gateway := litellmGateway(t, &seen, &body)
	defer gateway.Close()

	response, err := New().Ask(context.Background(), models.AIConnection{
		Provider: models.AIFormatLiteLLM, Format: models.AIFormatLiteLLM, BaseURL: gateway.URL + "/v1",
		Model: "claude-gw", Token: "sk-litellm-1234", Standard: models.AIFormatAnthropic,
	}, Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "ping")}})
	if err != nil || response.Message != "pong" {
		t.Fatalf("%v %+v", err, response)
	}
	if seen.URL.Path != "/v1/messages" || seen.Header.Get("Authorization") != "Bearer sk-litellm-1234" ||
		seen.Header.Get("x-api-key") != "" || seen.Header.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("sent %s %v", seen.URL.Path, seen.Header)
	}
}

func TestLiteLLMWithoutAKeySendsNoAuthorization(t *testing.T) {
	var seen http.Request
	var body string
	gateway := litellmGateway(t, &seen, &body)
	defer gateway.Close()

	for _, standard := range []string{models.AIFormatOpenAI, models.AIFormatAnthropic} {
		connection := models.AIConnection{
			Provider: models.AIFormatLiteLLM, Format: models.AIFormatLiteLLM, BaseURL: gateway.URL,
			Model: "gw-model", Standard: standard,
			Headers: []models.AIHeader{{Name: "x-litellm-api-key", Value: "hdr-key-5678", HasValue: true}},
		}
		if !connection.Configured() {
			t.Fatalf("%s: a litellm connection without a key is configured", standard)
		}
		if _, err := New().Ask(context.Background(), connection,
			Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "ping")}}); err != nil {
			t.Fatalf("%s: %v", standard, err)
		}
		if _, ok := seen.Header["Authorization"]; ok {
			t.Fatalf("%s: Authorization sent without a key: %v", standard, seen.Header)
		}
		if seen.Header.Get("x-litellm-api-key") != "hdr-key-5678" {
			t.Fatalf("%s: extra header missing: %v", standard, seen.Header)
		}
	}
}

func TestLiteLLMKeyIsMaskedInRefusals(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad key ` + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") + `"}`))
	}))
	defer gateway.Close()

	trace := &Trace{}
	_, err := New().Ask(WithTrace(context.Background(), trace), models.AIConnection{
		Provider: models.AIFormatLiteLLM, Format: models.AIFormatLiteLLM, BaseURL: gateway.URL,
		Model: "gw-model", Token: "sk-litellm-secret", Standard: models.AIFormatOpenAI,
	}, Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "ping")}})
	if err == nil || strings.Contains(err.Error(), "sk-litellm-secret") {
		t.Fatalf("error leaks the key: %v", err)
	}
	if trace.Model == nil || trace.Model.Request.Headers["Authorization"] != "Bearer "+APIKeyPlaceholder ||
		strings.Contains(trace.Model.Response, "sk-litellm-secret") {
		t.Fatalf("trace: %+v", trace.Model)
	}
}
