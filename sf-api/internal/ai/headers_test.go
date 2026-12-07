package ai

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"strong-fish-api/internal/models"
)

// A connection's extra headers ride along with every call to the model API,
// never replace the headers this API sets, never reach the OIDC token
// endpoint, and never show up in an error.

func TestExtraHeadersAreSentWithEveryFormat(t *testing.T) {
	answers := map[string]string{
		models.AIFormatOpenAI:    `{"choices":[{"message":{"content":"ok"}}]}`,
		models.AIFormatAnthropic: `{"content":[{"type":"text","text":"ok"}]}`,
		models.AIFormatGemini:    `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`,
		models.AIFormatCWCloud:   `{"status":"ok","response":"ok"}`,
	}
	for format, answer := range answers {
		t.Run(format, func(t *testing.T) {
			var got http.Header
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Clone()
				_, _ = w.Write([]byte(answer))
			}))
			defer server.Close()

			connection := models.AIConnection{
				Provider: format, Format: format, BaseURL: server.URL, Model: "m", Token: "the-key",
				Headers: []models.AIHeader{{Name: "X-Gateway-Key", Value: "gw-secret"}, {Name: "X-Tenant", Value: "club"}},
			}
			if _, err := New().Ask(context.Background(), connection,
				Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}}); err != nil {
				t.Fatalf("ask: %v", err)
			}
			if got.Get("X-Gateway-Key") != "gw-secret" || got.Get("X-Tenant") != "club" {
				t.Errorf("extra headers = %v", got)
			}
			if got.Get("Content-Type") != "application/json" {
				t.Errorf("Content-Type = %q", got.Get("Content-Type"))
			}
		})
	}
}

// TestExtraHeadersCannotOverrideAuth: even a reserved name that slipped past
// the save check loses to the header this API sets.
func TestExtraHeadersCannotOverrideAuth(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()

	connection := models.AIConnection{
		Provider: "openai", Format: models.AIFormatOpenAI, BaseURL: server.URL, Model: "m", Token: "the-key",
		Headers: []models.AIHeader{
			{Name: "authorization", Value: "Bearer stolen"},
			{Name: "Content-Type", Value: "text/plain"},
			{Name: "Accept", Value: "text/html"},
		},
	}
	if _, err := New().Ask(context.Background(), connection,
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}}); err != nil {
		t.Fatalf("ask: %v", err)
	}
	if got.Get("Authorization") != "Bearer the-key" || got.Get("Content-Type") != "application/json" ||
		got.Get("Accept") != "application/json" {
		t.Errorf("headers = %v", got)
	}
}

func TestExtraHeadersAreNotSentToTheOIDCTokenEndpoint(t *testing.T) {
	_, p12 := testBundle(t, "pw")
	var tokenHeaders, gatewayHeaders http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenHeaders = r.Header.Clone()
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
		case "/v1/chat/completions":
			gatewayHeaders = r.Header.Clone()
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	connection := models.AIConnection{
		Provider: models.AIFormatOIDC, Format: models.AIFormatOIDC, BaseURL: server.URL, Model: "m",
		OIDC: &models.AIOIDCSettings{Standard: "openai", TokenURL: server.URL + "/token",
			Credentials: base64.StdEncoding.EncodeToString(p12), ClientID: "c", KeyID: "k", P12Password: "pw"},
		Headers: []models.AIHeader{{Name: "X-Gateway-Key", Value: "gw-secret"}},
	}
	if _, err := New().Ask(context.Background(), connection,
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}}); err != nil {
		t.Fatalf("ask: %v", err)
	}
	if tokenHeaders.Get("X-Gateway-Key") != "" {
		t.Errorf("the token request carried the extra header")
	}
	if gatewayHeaders.Get("X-Gateway-Key") != "gw-secret" || gatewayHeaders.Get("Authorization") != "Bearer tok" {
		t.Errorf("gateway headers = %v", gatewayHeaders)
	}
}

// TestSecretsAreMaskedInRefusals: a provider echoing the key or a header value
// back in its error body does not put it in the logs or on screen.
func TestSecretsAreMaskedInRefusals(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"bad key the-key and header ` + r.Header.Get("X-Gateway-Key") + `"}`))
	}))
	defer server.Close()

	connection := models.AIConnection{
		Provider: "openai", Format: models.AIFormatOpenAI, BaseURL: server.URL, Model: "m", Token: "the-key",
		Headers: []models.AIHeader{{Name: "X-Gateway-Key", Value: "gw-secret"}},
	}
	_, err := New().Ask(context.Background(), connection,
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}})
	if err == nil {
		t.Fatal("want a refusal")
	}
	if strings.Contains(err.Error(), "gw-secret") || strings.Contains(err.Error(), "the-key") {
		t.Errorf("secret in the error: %v", err)
	}
}
