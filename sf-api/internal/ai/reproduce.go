package ai

// The "request to reproduce" of a failed chat prompt (global/ai-instruct-5).
//
// A question goes through Ask with a chat trace on the context (NewChatTrace):
// the wire functions record what they sent, exactly like a connection test,
// but the token cache is still used - a chat must not call the token endpoint
// on every question just in case it fails.
//
// When the provider (or the OIDC token endpoint) fails, the handler hands the
// member the request that failed, built by Reproduce. Unlike a connection
// test's, every secret is `*******` here:
//
//   - every header value but Content-Type, Accept and anthropic-version - so
//     Authorization (Bearer, key, OIDC token or signed JWT), x-api-key,
//     x-goog-api-key, api-key, X-Auth-Token, x-litellm-api-key and every
//     extra header of the subscription (write-only values);
//   - a secret-looking query parameter (Gemini's `?key=`);
//   - in the body: any JSON field whose name says it is a secret (api_key,
//     token, access_token, secret, password, authorization...), at the top
//     level or inside a JSON string (a tool result, a tool call's arguments),
//     the per-prompt ai-agent-xxxxxx tool key, and every occurrence of the
//     connection's own secrets (key, extra header values, Bearer, assertion,
//     OIDC credentials, P12 password);
//   - in a token request (form body): client_assertion, client_secret,
//     password, assertion and the like.
//
// The result goes back to the member who asked, only: never logged, never
// notified.

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

// Masked replaces every secret in a request to reproduce.
const Masked = "*******"

// NewChatTrace is a trace for a real question: it records the calls like a
// connection test's but keeps using the OIDC token cache.
func NewChatTrace() *Trace { return &Trace{useTokenCache: true} }

// AddTraceSecrets adds values the trace on ctx (if any) must hide - the
// per-prompt tool key, for one.
func AddTraceSecrets(ctx context.Context, values ...string) {
	traceFrom(ctx).AddSecrets(values...)
}

// keptHeaders are the only header values a request to reproduce shows.
var keptHeaders = map[string]bool{
	"content-type": true, "accept": true, "anthropic-version": true,
}

// secretName reports whether a JSON field, a query parameter or a form field
// named name carries a secret.
func secretName(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.NewReplacer("-", "_", " ", "_").Replace(n)
	switch n {
	case "key", "api_key", "apikey", "token", "access_token", "refresh_token", "id_token",
		"secret", "client_secret", "password", "passwd", "pwd", "authorization", "auth",
		"x_auth_token", "auth_token", "x_api_key", "x_goog_api_key", "x_litellm_api_key",
		"bearer", "credentials", "credential", "private_key", "assertion", "client_assertion",
		"p12_password", "session", "cookie", "signature", "sig":
		return true
	}
	for _, suffix := range []string{"_api_key", "_apikey", "_token", "_secret", "_password", "_private_key"} {
		if strings.HasSuffix(n, suffix) {
			return true
		}
	}
	return false
}

// toolKeyName is an assistant key's name (ai-agent-xxxxxx).
var toolKeyName = regexp.MustCompile(`ai-agent-[a-z0-9]{6}`)

// jsonStringField is "name": "value" in JSON text.
var jsonStringField = regexp.MustCompile(`"((?:[^"\\]|\\.){1,64})"(\s*:\s*)"((?:[^"\\]|\\.)*)"`)

// escapedStringFields are the same inside JSON strings, one to four levels
// deep (a tool result is a JSON string, the API body it carries another):
// \"name\": \"value\", \\\"name\\\": ... The value is matched without
// escapes, which a key or a token never carries.
var escapedStringFields = func() []*regexp.Regexp {
	var out []*regexp.Regexp
	for depth := 1; depth <= 4; depth++ {
		quote := regexp.QuoteMeta(strings.Repeat(`\`, 1<<depth-1) + `"`)
		out = append(out, regexp.MustCompile(`(^|[^\\])`+quote+`([A-Za-z0-9_.\-]{1,64})`+quote+
			`(\s*:\s*)`+quote+`([^"\\]*)`+quote))
	}
	return out
}()

// Reproduce is call's request with every secret masked, or nil.
func (t *Trace) Reproduce(call *TracedCall) *TracedRequest {
	if t == nil || call == nil {
		return nil
	}
	t.mu.Lock()
	secrets := append([]string(nil), t.secrets...)
	t.mu.Unlock()
	// Longest first, so a secret containing another is masked whole.
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })

	request := call.Request
	out := &TracedRequest{
		Method:  request.Method,
		URL:     maskURL(request.URL, secrets),
		Headers: map[string]string{},
	}
	for name, value := range request.Headers {
		out.Headers[name] = maskHeader(name, value)
	}
	if strings.Contains(strings.ToLower(request.Headers["Content-Type"]), "x-www-form-urlencoded") {
		out.Body = maskForm(request.Body, secrets)
	} else {
		out.Body = MaskBody(request.Body, secrets)
	}
	return out
}

// maskHeader keeps the harmless headers and masks every other value, keeping
// an Authorization scheme (Bearer, Basic) so the shape is still clear.
func maskHeader(name, value string) string {
	if keptHeaders[strings.ToLower(name)] {
		return value
	}
	if strings.EqualFold(name, "Authorization") {
		if scheme, _, found := strings.Cut(strings.TrimSpace(value), " "); found &&
			(strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "Basic")) {
			return scheme + " " + Masked
		}
	}
	return Masked
}

// maskURL masks a secret-looking query parameter and any known secret.
func maskURL(raw string, secrets []string) string {
	base, query, found := strings.Cut(raw, "?")
	if found {
		query = maskPairs(query)
		raw = base + "?" + query
	}
	return replaceSecrets(raw, secrets)
}

// maskPairs masks the values of secret-looking name=value pairs, in place
// (order and encoding of the others untouched).
func maskPairs(pairs string) string {
	parts := strings.Split(pairs, "&")
	for i, part := range parts {
		name, _, found := strings.Cut(part, "=")
		if found && secretName(name) {
			parts[i] = name + "=" + Masked
		}
	}
	return strings.Join(parts, "&")
}

// maskForm is a token request's form body with its secrets masked.
func maskForm(body string, secrets []string) string {
	return replaceSecrets(maskPairs(body), secrets)
}

// MaskBody masks the secrets in a JSON body as sent: secret-looking fields
// (also inside JSON strings), assistant key names and every known secret.
func MaskBody(body string, secrets []string) string {
	body = jsonStringField.ReplaceAllStringFunc(body, func(match string) string {
		parts := jsonStringField.FindStringSubmatch(match)
		if !secretName(parts[1]) || parts[3] == "" {
			return match
		}
		return `"` + parts[1] + `"` + parts[2] + `"` + Masked + `"`
	})
	for _, field := range escapedStringFields {
		body = field.ReplaceAllStringFunc(body, func(match string) string {
			parts := field.FindStringSubmatchIndex(match)
			name := match[parts[4]:parts[5]]
			if !secretName(name) || parts[8] == parts[9] {
				return match
			}
			return match[:parts[8]] + Masked + match[parts[9]:]
		})
	}
	body = toolKeyName.ReplaceAllString(body, Masked)
	return replaceSecrets(body, secrets)
}

// replaceSecrets replaces every secret (and its JSON-escaped spelling, as it
// appears in a body) with Masked.
func replaceSecrets(text string, secrets []string) string {
	for _, secret := range secrets {
		secret = strings.TrimSpace(secret)
		if len(secret) < minRedacted {
			continue
		}
		text = strings.ReplaceAll(text, secret, Masked)
		if encoded, err := json.Marshal(secret); err == nil {
			if escaped := string(encoded[1 : len(encoded)-1]); escaped != secret {
				text = strings.ReplaceAll(text, escaped, Masked)
				// And once more, for a secret inside a JSON string inside JSON.
				if twice, err := json.Marshal(escaped); err == nil {
					if inner := string(twice[1 : len(twice)-1]); inner != escaped {
						text = strings.ReplaceAll(text, inner, Masked)
					}
				}
			}
		}
	}
	return text
}
