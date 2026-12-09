package ai

// The litellm-oidc-pkjwt provider: an AI gateway (typically LiteLLM) behind an
// OIDC authorization server, reached with a Bearer access token obtained by the
// client credentials grant, the client authenticating with a JWT assertion
// signed by its own private key (private_key_jwt, RFC 7523). The token URL is
// optional: without one there is no token request, and the same signed JWT
// (aud = the connection's base URL) is sent directly as the Bearer.
//
// Only the authentication and the address are new. The gateway speaks either
// OpenAI's chat-completions or Anthropic's messages (the connection's
// "standard"), and the bodies, tool calls and answers go through askOpenAI and
// askAnthropic unchanged.
//
// The key comes from one pasted value, detected rather than declared: a
// credentials JSON ({client_id, kid, pkcs12, password, scope}), a PKCS#12
// bundle in base64, or - as a bonus - a PEM private key.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"software.sslmate.com/src/go-pkcs12"

	"strong-fish-api/internal/models"
)

// The kinds of credentials DetectOIDCCredentials recognizes.
const (
	OIDCCredentialsJSON = "json"
	OIDCCredentialsP12  = "p12"
	OIDCCredentialsPEM  = "pem"
)

const (
	oidcAssertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	oidcAssertionTTL  = 5 * time.Minute
	// oidcExpiryDelta renews a cached token this long before it expires.
	oidcExpiryDelta = 60 * time.Second
)

// ErrInvalidOIDC is a connection whose OIDC settings cannot produce a token
// request: unreadable credentials, a missing client ID or key ID, a wrong P12
// password. Wrapped with the reason, which is what the member has to fix.
var ErrInvalidOIDC = errors.New("ai: invalid OIDC settings")

func invalidOIDC(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidOIDC, fmt.Sprintf(format, args...))
}

// oidcCredentialsJSON is the credentials JSON. Any other field (a technical
// account name, say) is ignored and never taken for the client ID.
type oidcCredentialsJSON struct {
	ClientID string `json:"client_id"`
	KID      string `json:"kid"`
	PKCS12   string `json:"pkcs12"`
	Password string `json:"password"`
	Scope    string `json:"scope"`
}

// detectedCredentials is what a pasted value turned out to be.
type detectedCredentials struct {
	Kind string
	JSON oidcCredentialsJSON
	// P12 is the DER bundle (kinds json and p12).
	P12 []byte
	// Key is the private key itself (kind pem).
	Key *rsa.PrivateKey
}

// DetectOIDCCredentials says what kind of credentials raw is - json, p12 or
// pem - or why it is none of them. It only reads the shape: the P12 password is
// checked by ResolveOIDC.
func DetectOIDCCredentials(raw string) (string, error) {
	detected, err := detectCredentials(raw)
	if err != nil {
		return "", err
	}
	return detected.Kind, nil
}

func detectCredentials(raw string) (detectedCredentials, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return detectedCredentials{}, invalidOIDC("the credentials are empty")
	}

	// 1. A credentials JSON, as is or in base64.
	if creds, ok := credentialsJSON([]byte(value)); ok {
		return credentialsFromJSON(creds)
	}
	decoded, decodeErr := decodeBase64(value)
	if decodeErr == nil {
		if creds, ok := credentialsJSON(decoded); ok {
			return credentialsFromJSON(creds)
		}
	}

	// 3. A PEM private key, as is or in base64.
	if strings.Contains(value, "-----BEGIN ") {
		key, err := parsePEMKey([]byte(value))
		if err != nil {
			return detectedCredentials{}, err
		}
		return detectedCredentials{Kind: OIDCCredentialsPEM, Key: key}, nil
	}
	if decodeErr == nil && strings.Contains(string(decoded), "-----BEGIN ") {
		key, err := parsePEMKey(decoded)
		if err != nil {
			return detectedCredentials{}, err
		}
		return detectedCredentials{Kind: OIDCCredentialsPEM, Key: key}, nil
	}

	// 2. The PKCS#12 bundle in base64 (possibly twice).
	if decodeErr == nil {
		if der := asn1Sequence(decoded); der != nil {
			return detectedCredentials{Kind: OIDCCredentialsP12, P12: der}, nil
		}
	}
	return detectedCredentials{}, invalidOIDC("the credentials must be a PKCS#12 bundle (.p12) in base64, " +
		"a credentials JSON (client_id, kid, pkcs12, password, scope) or a PEM private key")
}

// credentialsJSON reads data as a credentials JSON object.
func credentialsJSON(data []byte) (oidcCredentialsJSON, bool) {
	trimmed := strings.TrimSpace(string(data))
	if !strings.HasPrefix(trimmed, "{") {
		return oidcCredentialsJSON{}, false
	}
	var creds oidcCredentialsJSON
	if json.Unmarshal([]byte(trimmed), &creds) != nil {
		return oidcCredentialsJSON{}, false
	}
	return creds, true
}

func credentialsFromJSON(creds oidcCredentialsJSON) (detectedCredentials, error) {
	if strings.TrimSpace(creds.PKCS12) == "" {
		return detectedCredentials{}, invalidOIDC("the credentials JSON has no \"pkcs12\" field")
	}
	decoded, err := decodeBase64(creds.PKCS12)
	if err != nil {
		return detectedCredentials{}, invalidOIDC("the credentials JSON \"pkcs12\" field is not base64")
	}
	der := asn1Sequence(decoded)
	if der == nil {
		return detectedCredentials{}, invalidOIDC("the credentials JSON \"pkcs12\" field is not a PKCS#12 bundle")
	}
	return detectedCredentials{Kind: OIDCCredentialsJSON, JSON: creds, P12: der}, nil
}

// asn1Sequence returns data when it starts like DER (an ASN.1 SEQUENCE), or
// the next base64 layer of it when that one does, or nil.
func asn1Sequence(data []byte) []byte {
	if len(data) > 0 && data[0] == 0x30 {
		return data
	}
	if inner, err := decodeBase64(string(data)); err == nil && len(inner) > 0 && inner[0] == 0x30 {
		return inner
	}
	return nil
}

// decodeBase64 decodes standard base64, padded or not, ignoring whitespace and
// line breaks.
func decodeBase64(s string) ([]byte, error) {
	s = strings.Join(strings.Fields(s), "")
	if s == "" {
		return nil, errors.New("empty")
	}
	if decoded, err := base64.StdEncoding.DecodeString(s); err == nil {
		return decoded, nil
	}
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
}

func parsePEMKey(data []byte) (*rsa.PrivateKey, error) {
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			return nil, invalidOIDC("no PEM private key found in the credentials")
		}
		if block.Type != "PRIVATE KEY" && block.Type != "RSA PRIVATE KEY" {
			continue
		}
		if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
			return key, nil
		}
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, invalidOIDC("unreadable PEM private key (PKCS#8 or PKCS#1 expected)")
		}
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, invalidOIDC("the private key must be RSA")
		}
		return rsaKey, nil
	}
}

// decodeP12 opens the bundle, trying the password as given, then trimmed, then
// trimmed with a trailing newline - a newline that is easily lost or added when
// a password is copied around.
func decodeP12(der []byte, password string) (*rsa.PrivateKey, error) {
	trimmed := strings.TrimSpace(password)
	passwords := []string{password}
	for _, candidate := range []string{trimmed, trimmed + "\n"} {
		if candidate != password {
			passwords = append(passwords, candidate)
		}
	}
	var (
		key any
		err error
	)
	for _, candidate := range passwords {
		key, _, _, err = pkcs12.DecodeChain(der, candidate)
		if !errors.Is(err, pkcs12.ErrIncorrectPassword) {
			break
		}
	}
	if errors.Is(err, pkcs12.ErrIncorrectPassword) {
		return nil, invalidOIDC("wrong P12 password")
	}
	if err != nil {
		return nil, invalidOIDC("unreadable PKCS#12 bundle: %v", err)
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, invalidOIDC("the PKCS#12 private key must be RSA")
	}
	return rsaKey, nil
}

// OIDCConfig is everything a token request needs.
//
// TokenURL is optional: when blank there is no token request, and the signed
// JWT itself (audience = the connection's base URL, set in Audience by
// askOIDC) is sent to the gateway as the Bearer.
type OIDCConfig struct {
	TokenURL string
	// Audience overrides the assertion's aud (the token URL by default); set
	// to the base URL in the direct (no token URL) mode.
	Audience string
	ClientID string
	KeyID    string
	Scopes   []string
	Key      *rsa.PrivateKey
}

// ParseScopes splits a scope list separated by spaces or commas.
func ParseScopes(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
}

// ResolveOIDC turns a connection's OIDC settings into a token request
// configuration: the settings win over the credentials JSON, which fills in
// what they leave blank. Every failure is an ErrInvalidOIDC naming the fix.
func ResolveOIDC(settings models.AIOIDCSettings) (OIDCConfig, error) {
	// Optional: blank sends the signed JWT directly as the Bearer.
	tokenURL := strings.TrimSpace(settings.TokenURL)
	if tokenURL != "" {
		if parsed, err := url.Parse(tokenURL); err != nil ||
			(parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
			return OIDCConfig{}, invalidOIDC("the token URL must be an http or https URL")
		}
	}

	detected, err := detectCredentials(settings.Credentials)
	if err != nil {
		return OIDCConfig{}, err
	}
	config := OIDCConfig{
		TokenURL: tokenURL,
		ClientID: firstText(strings.TrimSpace(settings.ClientID), strings.TrimSpace(detected.JSON.ClientID)),
		KeyID:    firstText(strings.TrimSpace(settings.KeyID), strings.TrimSpace(detected.JSON.KID)),
		Scopes:   ParseScopes(settings.Scopes),
	}
	if len(config.Scopes) == 0 {
		config.Scopes = ParseScopes(detected.JSON.Scope)
	}

	switch detected.Kind {
	case OIDCCredentialsPEM:
		config.Key = detected.Key
	default:
		password := settings.P12Password
		if password == "" {
			password = detected.JSON.Password
		}
		if config.Key, err = decodeP12(detected.P12, password); err != nil {
			return OIDCConfig{}, err
		}
	}

	var missing []string
	if config.ClientID == "" {
		missing = append(missing, "the client ID")
	}
	if config.KeyID == "" {
		missing = append(missing, "the key ID")
	}
	if len(missing) > 0 {
		return OIDCConfig{}, invalidOIDC("%s missing (set it, or add client_id / kid to the credentials JSON)",
			strings.Join(missing, " and "))
	}
	return config, nil
}

// Direct reports whether there is no token endpoint: the signed JWT is then
// the Bearer itself.
func (config OIDCConfig) Direct() bool { return config.TokenURL == "" }

// oidcClaims are the assertion's claims; Scope is only set in the direct mode
// (the token request carries the scopes in its form instead).
type oidcClaims struct {
	jwt.RegisteredClaims
	Scope string `json:"scope,omitempty"`
}

// Assertion is a fresh signed client assertion for config.
func (config OIDCConfig) Assertion(now time.Time) (string, error) {
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	claims := oidcClaims{RegisteredClaims: jwt.RegisteredClaims{
		Issuer:    config.ClientID,
		Subject:   config.ClientID,
		Audience:  jwt.ClaimStrings{firstText(config.Audience, config.TokenURL)},
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(oidcAssertionTTL)),
		ID:        hex.EncodeToString(jti),
	}}
	if config.Direct() {
		claims.Scope = strings.Join(config.Scopes, " ")
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = config.KeyID
	return token.SignedString(config.Key)
}

// OIDCEndpoint is where the gateway's standard API lives under baseURL, without
// doubling a /v1 the base URL already ends with.
func OIDCEndpoint(baseURL, standard string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	base = strings.TrimSuffix(base, "/v1")
	if standard == models.AIFormatAnthropic {
		return base + "/v1/messages"
	}
	return base + "/v1/chat/completions"
}

// --- the token cache ---

type oidcToken struct {
	mu      sync.Mutex
	access  string
	expires time.Time
}

// oidcTokens caches one access token per configuration, so every question does
// not cost a token request. Keyed by a hash of the settings, so a member who
// changes their credentials gets a new token rather than the old one.
type oidcTokens struct {
	mu      sync.Mutex
	entries map[string]*oidcToken
}

func oidcCacheKey(config OIDCConfig, settings models.AIOIDCSettings) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		config.TokenURL, config.Audience, config.ClientID, config.KeyID, strings.Join(config.Scopes, " "),
		settings.Credentials, settings.P12Password,
	}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (t *oidcTokens) entry(key string) *oidcToken {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = map[string]*oidcToken{}
	}
	entry, ok := t.entries[key]
	if !ok {
		entry = &oidcToken{}
		t.entries[key] = entry
	}
	return entry
}

// token returns a cached access token, or asks the token endpoint for one.
func (c *Client) oidcAccessToken(ctx context.Context, config OIDCConfig, key string) (string, error) {
	entry := c.oidc.entry(key)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	// A connection test never reads the cache: the token endpoint (or the
	// signing) is part of what it tests. The fresh token is still cached.
	// A chat's trace (NewChatTrace) still reads it: it is only recording.
	trace := traceFrom(ctx)
	if (trace == nil || trace.useTokenCache) && entry.access != "" &&
		time.Until(entry.expires) > oidcExpiryDelta {
		trace.AddSecrets(entry.access)
		return entry.access, nil
	}
	var access string
	var expires time.Time
	var err error
	if config.Direct() {
		// No token endpoint: the signed JWT is the Bearer, cached like an
		// access token until 60 s before it expires.
		now := time.Now()
		access, err = config.Assertion(now)
		if err != nil {
			err = fmt.Errorf("ai: sign the OIDC JWT: %w", err)
		}
		expires = now.Add(oidcAssertionTTL)
	} else {
		access, expires, err = c.requestOIDCToken(ctx, config)
	}
	if err != nil {
		return "", err
	}
	if trace != nil {
		trace.AddSecrets(access)
		trace.mu.Lock()
		trace.BearerExpiresAt = expires
		trace.mu.Unlock()
	}
	entry.access, entry.expires = access, expires
	return access, nil
}

func (c *Client) invalidateOIDC(key string) {
	entry := c.oidc.entry(key)
	entry.mu.Lock()
	entry.access = ""
	entry.mu.Unlock()
}

// requestOIDCToken is the client credentials grant with a private_key_jwt
// client assertion.
func (c *Client) requestOIDCToken(ctx context.Context, config OIDCConfig) (string, time.Time, error) {
	sent := time.Now()
	assertion, err := config.Assertion(sent)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("ai: sign the OIDC client assertion: %w", err)
	}
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_assertion_type": {oidcAssertionType},
		"client_assertion":      {assertion},
	}
	if len(config.Scopes) > 0 {
		form.Set("scope", strings.Join(config.Scopes, " "))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, config.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	// A connection test records the token request, the signed assertion in
	// clear (short-lived, and only ever returned to the member testing).
	var traced *TracedCall
	if trace := traceFrom(ctx); trace != nil {
		trace.AddSecrets(assertion)
		traced = &TracedCall{Request: TracedRequest{
			Method: http.MethodPost, URL: config.TokenURL, Body: form.Encode(),
			Headers: map[string]string{
				"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json",
			},
		}}
		trace.mu.Lock()
		trace.Token = traced
		trace.mu.Unlock()
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if traced != nil {
			traced.Error = redact(err.Error(), []string{assertion})
		}
		return "", time.Time{}, fmt.Errorf("ai: OIDC token request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if traced != nil {
		traced.Status = resp.StatusCode
		if err != nil {
			traced.Error = redact(err.Error(), []string{assertion})
		} else if resp.StatusCode != http.StatusOK {
			// Never the body of a success: it carries the access token.
			traced.Response = redact(traceResponse(raw), []string{assertion})
		}
	}
	if err != nil {
		return "", time.Time{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return "", time.Time{}, ErrRefused{Status: resp.StatusCode, Detail: "OIDC token endpoint: " + oidcError(raw)}
	}
	var parsed struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.AccessToken == "" {
		return "", time.Time{}, ErrRefused{Status: http.StatusBadGateway,
			Detail: "OIDC token endpoint: no access_token in the response"}
	}
	expires := sent.Add(time.Duration(parsed.ExpiresIn) * time.Second)
	if parsed.ExpiresIn <= 0 {
		// No lifetime given: good for this question only.
		expires = sent
	}
	return parsed.AccessToken, expires, nil
}

// oidcError is the OAuth error and its description, or the raw body.
func oidcError(body []byte) string {
	var parsed struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error != "" {
		if parsed.Description != "" {
			return parsed.Error + ": " + parsed.Description
		}
		return parsed.Error
	}
	return snippet(body)
}

// askOIDC asks the gateway with a Bearer access token, through the adapter of
// the connection's standard, retrying once with a new token when the gateway
// answers 401.
func (c *Client) askOIDC(ctx context.Context, connection models.AIConnection,
	model string, request Request) (Response, error) {
	if connection.OIDC == nil {
		return Response{}, ErrNotConfigured
	}
	settings := *connection.OIDC
	config, err := ResolveOIDC(settings)
	if err != nil {
		return Response{}, err
	}
	if config.Direct() {
		// The JWT is addressed to the gateway itself.
		config.Audience = strings.TrimSpace(connection.BaseURL)
	}
	key := oidcCacheKey(config, settings)

	// The adapters append their path to the base URL: hand them the /v1 root.
	gateway := connection
	gateway.BaseURL = strings.TrimSuffix(OIDCEndpoint(connection.BaseURL, models.AIFormatOpenAI),
		"/chat/completions")

	for attempt := 0; ; attempt++ {
		access, err := c.oidcAccessToken(ctx, config, key)
		if err != nil {
			return Response{}, err
		}
		var response Response
		if settings.Standard == models.AIFormatAnthropic {
			response, err = c.askAnthropic(ctx, gateway, model, request, map[string]string{
				"Authorization":     "Bearer " + access,
				"anthropic-version": "2023-06-01",
			})
		} else {
			response, err = c.askOpenAI(ctx, gateway, model, request, map[string]string{
				"Authorization": "Bearer " + access,
			})
		}
		var refused ErrRefused
		if attempt == 0 && errors.As(err, &refused) && refused.Status == http.StatusUnauthorized {
			c.invalidateOIDC(key)
			continue
		}
		return response, err
	}
}
