package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"strong-fish-api/internal/models"
)

func TestLiteLLMConnectionNeedsNoKey(t *testing.T) {
	var gotAuth []string
	var gotPath string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Values("Authorization"), r.URL.Path
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"pong"}]}`))
	}))
	defer gateway.Close()

	h, _ := probeHandler(nil)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"provider": "litellm", "baseUrl": gateway.URL, "model": "gw-model", "standard": "anthropic",
	})
	result := decodeResult(t, w)
	if !result.OK || len(gotAuth) != 0 || gotPath != "/v1/messages" {
		t.Fatalf("result %+v, auth %v, path %s", result, gotAuth, gotPath)
	}
}

func TestLiteLLMBlankKeyKeepsTheStoredOne(t *testing.T) {
	var gotAuth string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"pong"}}]}`))
	}))
	defer gateway.Close()

	stored := map[string]models.AIConnection{
		"c-1": {ID: "c-1", OwnerID: "u-1", Provider: "litellm", Format: models.AIFormatLiteLLM,
			BaseURL: gateway.URL, Model: "gw-model", Token: "sk-stored-litellm", Standard: models.AIFormatOpenAI},
	}
	h, _ := probeHandler(stored)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"id": "c-1", "provider": "litellm", "baseUrl": gateway.URL, "model": "gw-model", "token": "",
	})
	result := decodeResult(t, w)
	if !result.OK || gotAuth != "Bearer sk-stored-litellm" {
		t.Fatalf("stored key not used: %+v %q", result, gotAuth)
	}
	assertNoneOf(t, "response", w.Body.String(), "sk-stored-litellm")
}

func TestLiteLLMKeepsTheStoredStandard(t *testing.T) {
	var gotPath string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"pong"}]}`))
	}))
	defer gateway.Close()

	stored := map[string]models.AIConnection{
		"c-1": {ID: "c-1", OwnerID: "u-1", Provider: "litellm", Format: models.AIFormatLiteLLM,
			BaseURL: gateway.URL, Model: "gw-model", Standard: models.AIFormatAnthropic},
	}
	h, _ := probeHandler(stored)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"id": "c-1", "provider": "litellm", "baseUrl": gateway.URL, "model": "gw-model",
	})
	if result := decodeResult(t, w); !result.OK || gotPath != "/v1/messages" {
		t.Fatalf("stored standard not kept: %+v %s", result, gotPath)
	}
}

func TestLiteLLMValidation(t *testing.T) {
	h, _ := probeHandler(nil)
	cases := []struct {
		name    string
		payload map[string]any
		code    string
	}{
		{"invalid standard", map[string]any{"provider": "litellm", "baseUrl": "https://gw.example.com",
			"model": "m", "standard": "gemini"}, CodeInvalidAIStandard},
		{"no model", map[string]any{"provider": "litellm", "baseUrl": "https://gw.example.com"}, CodeAIModelRequired},
		{"no base URL", map[string]any{"provider": "litellm", "model": "m"}, CodeInvalidAIBaseURL},
	}
	for _, c := range cases {
		w, _ := serve(t, h.TestConnection, c.payload)
		var body errorBody
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusBadRequest || body.I18nCode != c.code {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
		}
	}
}
