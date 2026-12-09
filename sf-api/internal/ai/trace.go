package ai

// Tracing one call, for "Test the connection" (global/ai-instruct-3).
//
// A test goes through Ask exactly like a question - same URL building, same
// authentication, same OIDC token or direct JWT, same extra headers - with a
// *Trace on the context. The wire functions record into it what they sent and
// what came back, so the settings screen can show where a failure happened (the
// token endpoint or the model) and hand the member a request they can replay.
//
// Two masking rules live here, and they are deliberately different:
//
//   - the request (Trace.Model.Request / Trace.Token.Request) is for the member
//     who is testing their own connection: the static secrets they typed are
//     write-only and stay placeholders (<API key>, <value of NAME>), but the
//     short-lived Bearer of an OIDC gateway is in clear, so it can be replayed
//     as is. It is only ever returned to that caller, never logged;
//   - everything else (the responses, the errors, and whatever the handler logs
//     or notifies) goes through Trace.Mask, which hides every secret the call
//     carried, the Bearer and the client assertion included.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// ErrNoAnswer is a provider answering 2xx with nothing in it - which a test
// with a tiny max_tokens can legitimately get from a reasoning model.
var ErrNoAnswer = errors.New("ai: the provider returned no answer")

// APIKeyPlaceholder stands for the connection's API key in a traced request.
const APIKeyPlaceholder = "<API key>"

// HeaderPlaceholder stands for an extra header's write-only value.
func HeaderPlaceholder(name string) string { return "<value of " + name + ">" }

// traceResponseLimit is how much of a response body a trace keeps.
const traceResponseLimit = 16000

// TracedRequest is a request as it was sent, with the masking rule above.
type TracedRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
	// BearerExpiresAt is when the OIDC Bearer in Headers stops working.
	BearerExpiresAt *time.Time `json:"bearer_expires_at,omitempty"`
}

// TracedCall is one HTTP exchange: what was sent, and the status and the
// (masked) body that came back, or the (masked) transport error.
type TracedCall struct {
	Request  TracedRequest
	Status   int
	Response string
	Error    string
}

// Failed reports whether the exchange did not come back with a 2xx.
func (c *TracedCall) Failed() bool {
	return c != nil && (c.Error != "" || c.Status < 200 || c.Status >= 300)
}

// Trace records the calls one Ask made. Safe for the single goroutine Ask
// runs on; the mutex only guards against a future concurrent use.
type Trace struct {
	mu sync.Mutex
	// Token is the OIDC token request, when one was made.
	Token *TracedCall
	// Model is the (last) call to the model.
	Model *TracedCall
	// BearerExpiresAt is the expiry of the OIDC Bearer, zero for a key.
	BearerExpiresAt time.Time
	secrets         []string
	// useTokenCache is a chat's trace (NewChatTrace): recorded, but the OIDC
	// token cache is still read.
	useTokenCache bool
}

type traceKey struct{}

// WithTrace returns a context whose Ask records into trace. A traced Ask also
// skips the OIDC token cache, so the token endpoint is really tested.
func WithTrace(ctx context.Context, trace *Trace) context.Context {
	return context.WithValue(ctx, traceKey{}, trace)
}

func traceFrom(ctx context.Context) *Trace {
	trace, _ := ctx.Value(traceKey{}).(*Trace)
	return trace
}

// AddSecrets adds values Mask must hide.
func (t *Trace) AddSecrets(values ...string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, value := range values {
		if value = strings.TrimSpace(value); len(value) >= minRedacted {
			t.secrets = append(t.secrets, value)
		}
	}
}

// Mask hides every secret the traced calls carried (keys, header values, the
// Bearer, the client assertion, and whatever AddSecrets was given).
func (t *Trace) Mask(text string) string {
	if t == nil {
		return text
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return redact(text, t.secrets)
}

// traceResponse is a response body as a trace keeps it.
func traceResponse(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	if len(text) > traceResponseLimit {
		return text[:traceResponseLimit] + "..."
	}
	return text
}

// recordModel records the model request call() is about to send.
func (t *Trace) recordModel(method, url string, extra map[string]string, auth map[string]string,
	token string, connectionHeaders []string, body []byte) *TracedCall {
	headers := map[string]string{}
	for _, name := range connectionHeaders {
		headers[name] = HeaderPlaceholder(name)
	}
	for name, value := range extra {
		headers[name] = value
	}
	for name, value := range auth {
		if token = strings.TrimSpace(token); token != "" {
			value = strings.ReplaceAll(value, token, APIKeyPlaceholder)
		}
		headers[name] = value
	}
	call := &TracedCall{Request: TracedRequest{Method: method, URL: url, Headers: headers, Body: string(body)}}
	if !t.BearerExpiresAt.IsZero() {
		expires := t.BearerExpiresAt
		call.Request.BearerExpiresAt = &expires
	}
	t.mu.Lock()
	t.Model = call
	t.mu.Unlock()
	return call
}

// MaskSecrets hides every secret (of at least four characters) found in text.
func MaskSecrets(text string, secrets []string) string { return redact(text, secrets) }
