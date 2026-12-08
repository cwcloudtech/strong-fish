package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"strong-fish-api/internal/ai"
	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/models"
	"strong-fish-api/internal/store"
)

// fakeAILookup stands in for the connection store.
type fakeAILookup struct {
	connections map[string]models.AIConnection
}

func (f fakeAILookup) FindProvider(_ context.Context, name string) (models.AIProviderInfo, error) {
	switch name {
	case models.AIFormatOpenAI:
		return models.AIProviderInfo{Name: name, Format: models.AIFormatOpenAI, DefaultModel: "gpt-test"}, nil
	case models.AIFormatOIDC:
		return models.AIProviderInfo{Name: name, Format: models.AIFormatOIDC}, nil
	case models.AIFormatLiteLLM:
		return models.AIProviderInfo{Name: name, Format: models.AIFormatLiteLLM}, nil
	}
	return models.AIProviderInfo{}, store.ErrNotFound
}

func (f fakeAILookup) FindByID(_ context.Context, id string) (models.AIConnection, error) {
	if connection, ok := f.connections[id]; ok {
		return connection, nil
	}
	return models.AIConnection{}, store.ErrNotFound
}

// recordingNotifier keeps every notice.
type recordingNotifier struct {
	mu    sync.Mutex
	texts []string
}

func (n *recordingNotifier) Notify(context.Context, string, string, string, string) {}

func (n *recordingNotifier) NotifyText(_ context.Context, text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.texts = append(n.texts, text)
}

// wait returns the notices once at least want arrived (they are async).
func (n *recordingNotifier) wait(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		n.mu.Lock()
		texts := append([]string(nil), n.texts...)
		n.mu.Unlock()
		if len(texts) >= want || time.Now().After(deadline) {
			if len(texts) < want {
				t.Fatalf("expected %d notice(s), got %v", want, texts)
			}
			return texts
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func probeHandler(connections map[string]models.AIConnection) (*AIHandler, *recordingNotifier) {
	notifier := &recordingNotifier{}
	h := &AIHandler{client: ai.New(), finder: fakeAILookup{connections: connections}}
	return h.WithNotify(notifier), notifier
}

// serve runs handler as user u-1 behind the correlation middleware.
func serve(t *testing.T, handler http.HandlerFunc, payload any) (*httptest.ResponseRecorder, string) {
	t.Helper()
	encoded, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/v1/users/me/ai-connections/test", bytes.NewReader(encoded))
	req = req.WithContext(middleware.ContextWithUserID(req.Context(), "u-1"))
	w := httptest.NewRecorder()
	middleware.Correlation(handler).ServeHTTP(w, req)
	return w, w.Header().Get("X-Cid")
}

func decodeResult(t *testing.T, w *httptest.ResponseRecorder) aiConnectionTestResult {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var result aiConnectionTestResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func assertNoneOf(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("%s leaks %q: %s", label, secret, text)
		}
	}
}

func TestTestConnectionSuccess(t *testing.T) {
	var gotAuth, gotTenant, gotBody string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotTenant = r.Header.Get("Authorization"), r.Header.Get("X-Tenant")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		_, _ = w.Write([]byte(`{"model":"gpt-test-1","choices":[{"message":{"content":"pong"}}]}`))
	}))
	defer provider.Close()

	h, notifier := probeHandler(nil)
	w, cid := serve(t, h.TestConnection, map[string]any{
		"provider": "openai", "baseUrl": provider.URL, "model": "gpt-test", "token": "sk-live-123456",
		"headers": []map[string]string{{"name": "X-Tenant", "value": "tenant-secret-42"}},
	})
	result := decodeResult(t, w)

	if !result.OK || result.HTTPCode == nil || *result.HTTPCode != 200 || result.Answer != "pong" ||
		result.Model != "gpt-test-1" || result.CID != cid || result.Endpoint != provider.URL+"/chat/completions" {
		t.Fatalf("result: %+v", result)
	}
	// The provider got the real secrets, and the minimal question.
	if gotAuth != "Bearer sk-live-123456" || gotTenant != "tenant-secret-42" ||
		!strings.Contains(gotBody, `"max_tokens":16`) || !strings.Contains(gotBody, aiTestPrompt) {
		t.Fatalf("sent: %q %q %s", gotAuth, gotTenant, gotBody)
	}
	// The request to reproduce: static secrets as placeholders.
	request := result.Request
	if request == nil || request.Method != http.MethodPost || request.URL != provider.URL+"/chat/completions" ||
		request.Headers["Authorization"] != "Bearer "+ai.APIKeyPlaceholder ||
		request.Headers["X-Tenant"] != "<value of X-Tenant>" ||
		!strings.Contains(request.Body, `"max_tokens":16`) || request.BearerExpiresAt != nil {
		t.Fatalf("request: %+v", request)
	}
	assertNoneOf(t, "response", w.Body.String(), "sk-live-123456", "tenant-secret-42")
	if result.TokenRequest != nil {
		t.Errorf("token request without OIDC: %+v", result.TokenRequest)
	}
	time.Sleep(50 * time.Millisecond)
	if len(notifier.texts) != 0 {
		t.Errorf("a successful test notified: %v", notifier.texts)
	}
}

func TestTestConnectionProviderError(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		// A provider echoing the key back is exactly what must not leak.
		_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key sk-live-123456 for tenant-secret-42"}}`))
	}))
	defer provider.Close()

	h, notifier := probeHandler(nil)
	w, cid := serve(t, h.TestConnection, map[string]any{
		"name": "My GPT", "provider": "openai", "baseUrl": provider.URL, "token": "sk-live-123456",
		"headers": []map[string]string{{"name": "X-Tenant", "value": "tenant-secret-42"}},
	})
	result := decodeResult(t, w)
	if result.OK || result.HTTPCode == nil || *result.HTTPCode != 401 || result.Step != "model" ||
		!strings.Contains(result.Body, "Incorrect API key") || result.Request == nil {
		t.Fatalf("result: %+v", result)
	}
	assertNoneOf(t, "body", result.Body, "sk-live-123456", "tenant-secret-42")

	texts := notifier.wait(t, 1)
	text := texts[0]
	for _, want := range []string{"test failed", "My GPT", "openai", provider.URL + "/chat/completions",
		"step = model", "http = 401", "cid = " + cid, "Incorrect API key"} {
		if !strings.Contains(text, want) {
			t.Errorf("notice misses %q: %s", want, text)
		}
	}
	// Never the secrets, nor the request object.
	assertNoneOf(t, "notice", text, "sk-live-123456", "tenant-secret-42", ai.APIKeyPlaceholder, "max_tokens")
}

func TestTestConnectionNetworkError(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	url := closed.URL
	closed.Close()

	h, notifier := probeHandler(nil)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"provider": "openai", "baseUrl": url, "token": "sk-live-123456",
	})
	result := decodeResult(t, w)
	if result.OK || result.HTTPCode != nil || result.Body == "" || result.Step != "model" {
		t.Fatalf("result: %+v", result)
	}
	if !strings.Contains(w.Body.String(), `"http_code":null`) {
		t.Errorf("http_code not null: %s", w.Body.String())
	}
	notifier.wait(t, 1)
}

func TestTestConnectionBlankSecretsFromStored(t *testing.T) {
	var gotAuth, gotTenant string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotTenant = r.Header.Get("Authorization"), r.Header.Get("X-Tenant")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"pong"}}]}`))
	}))
	defer provider.Close()

	stored := map[string]models.AIConnection{
		"c-1": {ID: "c-1", OwnerID: "u-1", Provider: "openai", Format: models.AIFormatOpenAI,
			BaseURL: provider.URL, Token: "sk-stored-7890",
			Headers: []models.AIHeader{{Name: "X-Tenant", Value: "stored-tenant", HasValue: true}}},
		"c-2": {ID: "c-2", OwnerID: "someone-else", Provider: "openai", Token: "sk-other-0000"},
	}
	h, _ := probeHandler(stored)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"id": "c-1", "provider": "openai", "baseUrl": provider.URL, "token": "",
		"headers": []map[string]string{{"name": "x-tenant", "value": ""}},
	})
	result := decodeResult(t, w)
	if !result.OK || gotAuth != "Bearer sk-stored-7890" || gotTenant != "stored-tenant" {
		t.Fatalf("stored secrets not used: %+v %q %q", result, gotAuth, gotTenant)
	}
	assertNoneOf(t, "response", w.Body.String(), "sk-stored-7890", "stored-tenant")

	// Somebody else's subscription is not found, whatever it holds.
	w, _ = serve(t, h.TestConnection, map[string]any{"id": "c-2", "provider": "openai", "baseUrl": provider.URL})
	if w.Code != http.StatusNotFound {
		t.Fatalf("other's connection: %d %s", w.Code, w.Body.String())
	}
	// No key anywhere: the 400 of a save.
	w, _ = serve(t, h.TestConnection, map[string]any{"provider": "openai", "baseUrl": provider.URL})
	var body errorBody
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusBadRequest || body.I18nCode != CodeAIKeyRequired {
		t.Fatalf("no key: %d %s", w.Code, w.Body.String())
	}
}

func TestTestConnectionValidatesLikeASave(t *testing.T) {
	h, notifier := probeHandler(nil)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"provider": "openai", "baseUrl": "http://127.0.0.1:1", "token": "sk-live-123456",
		"headers": []map[string]string{{"name": "Authorization", "value": "hdr-secret-9999"}},
	})
	var body errorBody
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusBadRequest || body.I18nCode != CodeInvalidAIHeaders {
		t.Fatalf("reserved header: %d %s", w.Code, w.Body.String())
	}
	text := notifier.wait(t, 1)[0]
	if !strings.Contains(text, "http = 400") {
		t.Errorf("notice: %s", text)
	}
	assertNoneOf(t, "notice", text, "sk-live-123456", "hdr-secret-9999")
}

func TestFailedSaveIsNotifiedWithoutSecrets(t *testing.T) {
	h, notifier := probeHandler(nil)
	w, cid := serve(t, h.Create, map[string]any{
		"name": "Gateway", "provider": "openai", "baseUrl": "https://gw.example", "token": "",
		"headers": []map[string]string{{"name": "X-A", "value": "hdr-secret-9999"}},
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	text := notifier.wait(t, 1)[0]
	for _, want := range []string{"create failed", "Gateway", "https://gw.example", "http = 400",
		"cid = " + cid, CodeAIKeyRequired} {
		if !strings.Contains(text, want) {
			t.Errorf("notice misses %q: %s", want, text)
		}
	}
	assertNoneOf(t, "notice", text, "hdr-secret-9999")
}

// pemKey is a PEM private key, the simplest OIDC credentials.
func pemKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func TestTestConnectionOIDCTokenError(t *testing.T) {
	var assertion string
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		assertion = r.PostForm.Get("client_assertion")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"unknown kid"}`))
	}))
	defer tokenServer.Close()

	h, notifier := probeHandler(nil)
	credentials := pemKey(t)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"name": "Gateway", "provider": models.AIFormatOIDC, "baseUrl": "https://gw.example", "model": "m",
		"oidc": map[string]string{"tokenUrl": tokenServer.URL, "credentials": credentials,
			"clientId": "client-1", "keyId": "kid-1", "scopes": "llm"},
	})
	result := decodeResult(t, w)
	if result.OK || result.Step != "token" || result.HTTPCode == nil || *result.HTTPCode != 400 ||
		result.Endpoint != tokenServer.URL || !strings.Contains(result.Body, "unknown kid") || result.Request != nil {
		t.Fatalf("result: %+v", result)
	}
	// The token request to reproduce carries the signed assertion in clear.
	token := result.TokenRequest
	if token == nil || token.URL != tokenServer.URL || assertion == "" ||
		!strings.Contains(token.Body, "client_assertion="+assertion) ||
		!strings.Contains(token.Body, "grant_type=client_credentials") {
		t.Fatalf("token request: %+v", token)
	}
	text := notifier.wait(t, 1)[0]
	if !strings.Contains(text, "step = token") || !strings.Contains(text, "http = 400") {
		t.Errorf("notice: %s", text)
	}
	assertNoneOf(t, "notice", text, assertion, "PRIVATE KEY")
}

func TestTestConnectionOIDCBearerInClear(t *testing.T) {
	const access = "at-secret-xyz-123"
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"` + access + `","expires_in":300}`))
	}))
	defer tokenServer.Close()
	var gotAuth string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"model not allowed for ` + access + `"}`))
	}))
	defer gateway.Close()

	h, notifier := probeHandler(nil)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"provider": models.AIFormatOIDC, "baseUrl": gateway.URL, "model": "m",
		"oidc": map[string]string{"tokenUrl": tokenServer.URL, "credentials": pemKey(t),
			"clientId": "client-1", "keyId": "kid-1"},
	})
	result := decodeResult(t, w)
	if gotAuth != "Bearer "+access {
		t.Fatalf("gateway got %q", gotAuth)
	}
	if result.OK || result.Step != "model" || result.HTTPCode == nil || *result.HTTPCode != 403 {
		t.Fatalf("result: %+v", result)
	}
	// The Bearer in clear in the request, with its expiry; masked in the body.
	if result.Request == nil || result.Request.Headers["Authorization"] != "Bearer "+access ||
		result.Request.BearerExpiresAt == nil || time.Until(*result.Request.BearerExpiresAt) < 4*time.Minute ||
		result.Request.URL != gateway.URL+"/v1/chat/completions" || result.TokenRequest == nil {
		t.Fatalf("request: %+v", result.Request)
	}
	assertNoneOf(t, "body", result.Body, access)
	assertNoneOf(t, "notice", notifier.wait(t, 1)[0], access)
}

func TestTestConnectionOIDCDirectJWT(t *testing.T) {
	var gotAuth string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"pong"}}]}`))
	}))
	defer gateway.Close()

	h, _ := probeHandler(nil)
	w, _ := serve(t, h.TestConnection, map[string]any{
		"provider": models.AIFormatOIDC, "baseUrl": gateway.URL, "model": "m",
		"oidc": map[string]string{"credentials": pemKey(t), "clientId": "client-1", "keyId": "kid-1"},
	})
	result := decodeResult(t, w)
	if !result.OK || result.TokenRequest != nil || result.Request == nil ||
		result.Request.Headers["Authorization"] != gotAuth || !strings.HasPrefix(gotAuth, "Bearer ey") ||
		result.Request.BearerExpiresAt == nil {
		t.Fatalf("result: %+v (sent %q)", result, gotAuth)
	}
}
