package ai

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"software.sslmate.com/src/go-pkcs12"

	"strong-fish-api/internal/models"
)

// testBundle is an RSA key and a PKCS#12 bundle of it, generated per run.
func testBundle(t *testing.T, password string) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	p12, err := pkcs12.Modern.Encode(key, cert, nil, password)
	if err != nil {
		t.Fatal(err)
	}
	return key, p12
}

func credentialsJSONOf(t *testing.T, p12 []byte, extra map[string]string) string {
	t.Helper()
	doc := map[string]string{"pkcs12": base64.StdEncoding.EncodeToString(p12)}
	for k, v := range extra {
		doc[k] = v
	}
	raw, _ := json.Marshal(doc)
	return string(raw)
}

func TestDetectOIDCCredentials(t *testing.T) {
	key, p12 := testBundle(t, "secret")
	p12B64 := base64.StdEncoding.EncodeToString(p12)
	creds := credentialsJSONOf(t, p12, map[string]string{"kid": "k1"})
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key)}))

	// Line-wrapped base64, as a copied file often is.
	var wrapped strings.Builder
	for i := 0; i < len(p12B64); i += 64 {
		wrapped.WriteString(p12B64[i:min(i+64, len(p12B64))] + "\n")
	}

	cases := []struct {
		name, value, want string
	}{
		{"json", creds, OIDCCredentialsJSON},
		{"json in base64", base64.StdEncoding.EncodeToString([]byte(creds)), OIDCCredentialsJSON},
		{"p12 base64", p12B64, OIDCCredentialsP12},
		{"p12 base64 line-wrapped", wrapped.String(), OIDCCredentialsP12},
		{"p12 base64 twice", base64.StdEncoding.EncodeToString([]byte(p12B64)), OIDCCredentialsP12},
		{"p12 raw base64", strings.TrimRight(p12B64, "="), OIDCCredentialsP12},
		{"pem", pemKey, OIDCCredentialsPEM},
		{"pem in base64", base64.StdEncoding.EncodeToString([]byte(pemKey)), OIDCCredentialsPEM},
	}
	for _, c := range cases {
		got, err := DetectOIDCCredentials(c.value)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, err, c.want)
		}
	}

	for _, invalid := range []string{"", "not credentials at all!", base64.StdEncoding.EncodeToString([]byte("hello")),
		`{"kid":"k1"}`} {
		if _, err := DetectOIDCCredentials(invalid); !errors.Is(err, ErrInvalidOIDC) {
			t.Errorf("%q: err = %v, want ErrInvalidOIDC", invalid, err)
		}
	}
}

func TestResolveOIDC(t *testing.T) {
	key, p12 := testBundle(t, "secret\n")
	tokenURL := "https://idp.example.com/oauth2/token"

	// The JSON fills in what the settings leave blank; uid is never the client ID.
	config, err := ResolveOIDC(models.AIOIDCSettings{
		TokenURL: tokenURL,
		Credentials: credentialsJSONOf(t, p12, map[string]string{
			"client_id": "client-1", "kid": "kid-1", "password": "secret", "scope": "a,b", "uid": "account",
		}),
	})
	if err != nil {
		t.Fatalf("resolve json: %v", err)
	}
	if config.ClientID != "client-1" || config.KeyID != "kid-1" || strings.Join(config.Scopes, " ") != "a b" {
		t.Errorf("config = %+v", config)
	}
	if !config.Key.Equal(key) {
		t.Error("the key is not the bundle's")
	}

	// The settings win, scopes included; a bare P12 needs both IDs.
	config, err = ResolveOIDC(models.AIOIDCSettings{
		TokenURL: tokenURL, Credentials: base64.StdEncoding.EncodeToString(p12),
		ClientID: "c2", KeyID: "k2", P12Password: "secret\n", Scopes: "x",
	})
	if err != nil || config.ClientID != "c2" || config.KeyID != "k2" || strings.Join(config.Scopes, " ") != "x" {
		t.Errorf("resolve p12: %+v, %v", config, err)
	}

	for name, settings := range map[string]models.AIOIDCSettings{
		"no client id": {TokenURL: tokenURL, Credentials: base64.StdEncoding.EncodeToString(p12),
			KeyID: "k", P12Password: "secret"},
		"uid is not the client id": {TokenURL: tokenURL,
			Credentials: credentialsJSONOf(t, p12, map[string]string{"kid": "k", "password": "secret", "uid": "u"})},
		"wrong password": {TokenURL: tokenURL, Credentials: base64.StdEncoding.EncodeToString(p12),
			ClientID: "c", KeyID: "k", P12Password: "nope"},
		"bad token url": {TokenURL: "ftp://x", Credentials: base64.StdEncoding.EncodeToString(p12),
			ClientID: "c", KeyID: "k", P12Password: "secret"},
	} {
		if _, err := ResolveOIDC(settings); !errors.Is(err, ErrInvalidOIDC) {
			t.Errorf("%s: err = %v, want ErrInvalidOIDC", name, err)
		}
	}
}

func TestOIDCAssertionClaims(t *testing.T) {
	key, _ := testBundle(t, "x")
	config := OIDCConfig{TokenURL: "https://idp.example.com/token", ClientID: "client", KeyID: "kid", Key: key}
	now := time.Now().Truncate(time.Second)
	signed, err := config.Assertion(now)
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.RegisteredClaims{}
	token, err := jwt.ParseWithClaims(signed, &claims, func(*jwt.Token) (any, error) { return &key.PublicKey, nil },
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithAudience(config.TokenURL))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if token.Header["kid"] != "kid" || claims.Issuer != "client" || claims.Subject != "client" {
		t.Errorf("header/claims = %v %+v", token.Header, claims)
	}
	if !claims.IssuedAt.Equal(now) || !claims.NotBefore.Equal(now) || !claims.ExpiresAt.Equal(now.Add(5*time.Minute)) {
		t.Errorf("times = %v %v %v", claims.IssuedAt, claims.NotBefore, claims.ExpiresAt)
	}
	if len(claims.ID) != 32 {
		t.Errorf("jti = %q, want 16 bytes hex", claims.ID)
	}
}

func TestOIDCEndpoint(t *testing.T) {
	cases := map[[2]string]string{
		{"https://gw.example.com", "openai"}:        "https://gw.example.com/v1/chat/completions",
		{"https://gw.example.com/", "openai"}:       "https://gw.example.com/v1/chat/completions",
		{"https://gw.example.com/v1", "openai"}:     "https://gw.example.com/v1/chat/completions",
		{"https://gw.example.com/v1/", "anthropic"}: "https://gw.example.com/v1/messages",
		{"https://gw.example.com", "anthropic"}:     "https://gw.example.com/v1/messages",
	}
	for in, want := range cases {
		if got := OIDCEndpoint(in[0], in[1]); got != want {
			t.Errorf("OIDCEndpoint(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

// TestOIDCConnectionAsksTheGateway: a token is requested once with the client
// assertion, the gateway gets it as a Bearer with the Anthropic headers, and a
// 401 renews the token and retries once.
func TestOIDCConnectionAsksTheGateway(t *testing.T) {
	_, p12 := testBundle(t, "pw")
	var tokens, calls atomic.Int32
	var form url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			form = r.PostForm
			n := tokens.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"tok-` + string(rune('0'+n)) + `","expires_in":3600}`))
		case "/v1/messages":
			calls.Add(1)
			if r.Header.Get("Authorization") != "Bearer tok-2" || r.Header.Get("anthropic-version") != "2023-06-01" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	connection := models.AIConnection{
		Provider: models.AIFormatOIDC, Format: models.AIFormatOIDC, BaseURL: server.URL, Model: "m",
		OIDC: &models.AIOIDCSettings{Standard: "anthropic", TokenURL: server.URL + "/token",
			Credentials: base64.StdEncoding.EncodeToString(p12), ClientID: "c", KeyID: "k", P12Password: "pw"},
	}
	client := New()
	answer, err := client.Ask(context.Background(), connection,
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "hi")}})
	if err != nil || answer.Message != "ok" {
		t.Fatalf("ask: %+v, %v", answer, err)
	}
	if tokens.Load() != 2 || calls.Load() != 2 {
		t.Errorf("tokens = %d, calls = %d; want a 401 retry", tokens.Load(), calls.Load())
	}
	if form.Get("grant_type") != "client_credentials" || form.Get("client_assertion") == "" ||
		form.Get("client_assertion_type") != oidcAssertionType || form.Has("scope") {
		t.Errorf("token form = %v", form)
	}

	// Cached: a second question requests no token.
	if _, err := client.Ask(context.Background(), connection,
		Request{Messages: []Turn{TurnOf(models.ChatRoleUser, "again")}}); err != nil {
		t.Fatal(err)
	}
	if tokens.Load() != 2 {
		t.Errorf("tokens = %d, want the cached one reused", tokens.Load())
	}
}

// TestOIDCWithoutTokenURLSendsTheSignedJWT: no token URL means no token
// request - the signed JWT (RS256, aud = the base URL, scope claim) is the
// Bearer itself, cached, and re-signed once on a 401.
func TestOIDCWithoutTokenURLSendsTheSignedJWT(t *testing.T) {
	key, p12 := testBundle(t, "pw")
	var tokenCalls, calls atomic.Int32
	var bearers []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			n := calls.Add(1)
			bearers = append(bearers, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		default:
			tokenCalls.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	connection := models.AIConnection{
		Provider: models.AIFormatOIDC, Format: models.AIFormatOIDC, BaseURL: server.URL, Model: "m",
		OIDC: &models.AIOIDCSettings{Standard: "openai", Scopes: "a b",
			Credentials: base64.StdEncoding.EncodeToString(p12), ClientID: "c", KeyID: "k", P12Password: "pw"},
	}
	client := New()
	for _, question := range []string{"hi", "again"} {
		if answer, err := client.Ask(context.Background(), connection,
			Request{Messages: []Turn{TurnOf(models.ChatRoleUser, question)}}); err != nil || answer.Message != "ok" {
			t.Fatalf("ask %q: %+v, %v", question, answer, err)
		}
	}
	if tokenCalls.Load() != 0 {
		t.Errorf("%d token requests, want none", tokenCalls.Load())
	}
	// 401 + retry, then the cached JWT reused for the second question.
	if len(bearers) != 3 || bearers[0] == bearers[1] || bearers[1] != bearers[2] {
		t.Fatalf("bearers = %v; want a re-signed JWT after the 401, then reused", bearers)
	}

	claims := struct {
		jwt.RegisteredClaims
		Scope string `json:"scope"`
	}{}
	token, err := jwt.ParseWithClaims(bearers[2], &claims, func(*jwt.Token) (any, error) { return &key.PublicKey, nil },
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithAudience(server.URL))
	if err != nil {
		t.Fatalf("bearer is not a valid RS256 JWT for the base URL: %v", err)
	}
	if token.Header["kid"] != "k" || claims.Issuer != "c" || claims.Subject != "c" || claims.Scope != "a b" ||
		claims.ID == "" || !claims.ExpiresAt.Time.Equal(claims.IssuedAt.Time.Add(oidcAssertionTTL)) {
		t.Errorf("header/claims = %v %+v", token.Header, claims)
	}
}

func TestResolveOIDCTokenURLIsOptional(t *testing.T) {
	_, p12 := testBundle(t, "pw")
	config, err := ResolveOIDC(models.AIOIDCSettings{
		Credentials: base64.StdEncoding.EncodeToString(p12), ClientID: "c", KeyID: "k", P12Password: "pw"})
	if err != nil || !config.Direct() {
		t.Fatalf("blank token URL: %+v, %v", config, err)
	}
}
