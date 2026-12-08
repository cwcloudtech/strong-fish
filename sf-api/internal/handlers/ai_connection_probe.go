package handlers

// "Test the connection" and the troubleshooting of a failed save
// (global/ai-instruct-3).
//
// POST /v1/users/me/ai-connections/test takes the same payload as a create or
// an update, plus the optional id of the subscription being edited, validates
// it exactly like a save (same 400s and i18n codes), fills the secrets left
// blank from the stored subscription, saves nothing, and sends one minimal
// question to the model through ai.Client.Ask - the very path a prompt takes.
//
// The answer is always 200 once the payload is valid: {ok, http_code,
// duration_ms, model, endpoint, step, body, answer, cid, request,
// token_request}. `request` (and `token_request`) is what was sent, ready to
// replay: the static secrets the member typed are placeholders (<API key>,
// <value of NAME>), the short-lived OIDC Bearer is in clear. It goes back to
// the caller only and is never logged nor notified.
//
// A failed test and a failed save are logged and posted to Discord with who,
// the subscription's name and provider, the endpoint, the HTTP code, the body
// (truncated, every secret masked - the Bearer included) and the cid.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"strong-fish-api/internal/ai"
	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/models"
	"strong-fish-api/internal/store"
)

const (
	// aiTestTimeout bounds a connection test: a short answer or nothing.
	aiTestTimeout = 30 * time.Second
	// aiTestMaxTokens keeps the test's answer (and its bill) tiny.
	aiTestMaxTokens = 16
	// aiTestPrompt is the one-word question a test asks.
	aiTestPrompt = "ping"
	// aiFailureBodyLimit is how much of a response body a notice carries.
	aiFailureBodyLimit = 2000
	// aiTestAnswerLimit is how much of the answer a successful test returns.
	aiTestAnswerLimit = 200
)

// aiConnectionLookup is what the test and the owner check read from the
// connection store - an interface so the handler tests run on a fake.
type aiConnectionLookup interface {
	FindProvider(ctx context.Context, name string) (models.AIProviderInfo, error)
	FindByID(ctx context.Context, id string) (models.AIConnection, error)
}

// lookup is the connection store, or the fake a test installed.
func (h *AIHandler) lookup() aiConnectionLookup {
	if h.finder != nil {
		return h.finder
	}
	return h.connections
}

// WithNotify posts the failed connection tests and saves to Discord.
func (h *AIHandler) WithNotify(n Notifier) *AIHandler {
	h.notify = n
	return h
}

// aiConnectionTestPayload is a create/update payload plus the id of the
// subscription being edited, whose stored secrets fill in the blank ones.
type aiConnectionTestPayload struct {
	aiConnectionPayload
	ID string `json:"id"`
}

// aiConnectionTestResult is what a test answers.
type aiConnectionTestResult struct {
	OK bool `json:"ok"`
	// HTTPCode is null when no response came back (network error, timeout).
	HTTPCode   *int   `json:"http_code"`
	DurationMS int64  `json:"duration_ms"`
	Model      string `json:"model,omitempty"`
	Endpoint   string `json:"endpoint"`
	// Step is the call that failed: "token" (the OIDC token endpoint, or the
	// signing of the JWT) or "model".
	Step         string            `json:"step,omitempty"`
	Body         string            `json:"body,omitempty"`
	Answer       string            `json:"answer,omitempty"`
	CID          string            `json:"cid,omitempty"`
	Request      *ai.TracedRequest `json:"request,omitempty"`
	TokenRequest *ai.TracedRequest `json:"token_request,omitempty"`
}

// TestConnection is POST /users/me/ai-connections/test.
func (h *AIHandler) TestConnection(w http.ResponseWriter, r *http.Request) {
	userID, _ := middleware.UserIDFromContext(r.Context())

	var p aiConnectionTestPayload
	capture := &failureCapture{ResponseWriter: w}
	defer h.reportRefusal(capture, r, "test", &p.aiConnectionPayload)
	w = capture

	if !decodeJSON(w, r, &p) {
		return
	}

	// Editing: the stored subscription, the caller's own (same rule as a
	// save), fills in the secrets the form left blank.
	var stored *models.AIConnection
	if id := strings.TrimSpace(p.ID); id != "" {
		owned, err := h.lookup().FindByID(r.Context(), id)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		if owned.OwnerID != userID {
			writeError(w, http.StatusNotFound, "Connection not found", CodeNotFound)
			return
		}
		stored = &owned
	}

	connection, ok := h.normalize(w, r, p.aiConnectionPayload)
	if !ok {
		return
	}
	var storedHeaders []models.AIHeader
	if stored != nil {
		storedHeaders = stored.Headers
	}
	keepStoredStandard(&connection, p.aiConnectionPayload, stored)
	if connection.OIDC != nil {
		var storedOIDC *models.AIOIDCSettings
		if stored != nil {
			storedOIDC = stored.OIDC
		}
		if !checkOIDC(w, connection, storedOIDC) {
			return
		}
		if storedOIDC != nil {
			if connection.OIDC.Credentials == "" {
				connection.OIDC.Credentials = storedOIDC.Credentials
			}
			if connection.OIDC.P12Password == "" {
				connection.OIDC.P12Password = storedOIDC.P12Password
			}
		}
	} else {
		if strings.TrimSpace(connection.Token) == "" && stored != nil {
			connection.Token = stored.Token
		}
		if strings.TrimSpace(connection.Token) == "" && !connection.IsLiteLLM() {
			writeError(w, http.StatusBadRequest, "A key is required", CodeAIKeyRequired)
			return
		}
	}
	if connection.Headers, ok = resolveHeaders(w, p.Headers, storedHeaders); !ok {
		return
	}

	result := h.probe(r, connection)
	if !result.OK {
		h.notifyAIFailure(r, "test", connection.Name, connection.Provider, result.Endpoint,
			result.HTTPCode, result.Step, result.Body)
	}
	writeJSON(w, http.StatusOK, result)
}

// probe sends the one minimal question and reads the trace into a result.
func (h *AIHandler) probe(r *http.Request, connection models.AIConnection) aiConnectionTestResult {
	trace := &ai.Trace{}
	trace.AddSecrets(connectionSecrets(connection)...)

	ctx, cancel := context.WithTimeout(r.Context(), aiTestTimeout)
	defer cancel()
	started := time.Now()
	response, err := h.client.Ask(ai.WithTrace(ctx, trace), connection, ai.Request{
		Messages:  []ai.Turn{ai.TurnOf(models.ChatRoleUser, aiTestPrompt)},
		MaxTokens: aiTestMaxTokens,
	})

	result := aiConnectionTestResult{
		DurationMS: time.Since(started).Milliseconds(),
		Model:      connection.Model,
		Endpoint:   connection.BaseURL,
		CID:        middleware.CIDFromContext(r.Context()),
	}
	if trace.Model != nil {
		request := trace.Model.Request
		result.Request = &request
		result.Endpoint = request.URL
	}
	if trace.Token != nil {
		request := trace.Token.Request
		result.TokenRequest = &request
	}

	// A 2xx with no prose is still a working connection: a reasoning model
	// can spend 16 tokens thinking.
	if err == nil || (errors.Is(err, ai.ErrNoAnswer) && trace.Model != nil && !trace.Model.Failed()) {
		result.OK = true
		if trace.Model != nil {
			code := trace.Model.Status
			result.HTTPCode = &code
		}
		result.Model = firstNonBlank(response.Model, connection.Model)
		result.Answer = truncateText(response.Message, aiTestAnswerLimit)
		return result
	}

	call, step := trace.Model, "model"
	switch {
	case trace.Token != nil && (trace.Token.Failed() || trace.Model == nil):
		call, step = trace.Token, "token"
		result.Endpoint = trace.Token.Request.URL
	case trace.Model == nil && connection.OIDC != nil:
		// The JWT could not be signed, before anything was sent.
		step = "token"
	}
	result.Step = step
	var body string
	if call != nil && call.Status != 0 {
		code := call.Status
		result.HTTPCode = &code
	}
	if call != nil && call.Failed() {
		body = firstNonBlank(call.Response, call.Error, err.Error())
	} else {
		// Sent and answered 2xx, but refused in the body (CWCloud's status
		// "ko") or unreadable: the reason, then what came back.
		body = err.Error()
		if call != nil && strings.TrimSpace(call.Response) != "" {
			body += "\n\n" + call.Response
		}
	}
	result.Body = trace.Mask(body)
	return result
}

// connectionSecrets is every secret a connection carries.
func connectionSecrets(connection models.AIConnection) []string {
	secrets := []string{connection.Token}
	for _, header := range connection.Headers {
		secrets = append(secrets, header.Value)
	}
	if connection.OIDC != nil {
		secrets = append(secrets, connection.OIDC.Credentials, connection.OIDC.P12Password)
	}
	return secrets
}

// payloadSecrets is every secret a create/update/test payload carries.
func payloadSecrets(p *aiConnectionPayload) []string {
	secrets := []string{p.Token}
	if p.Headers != nil {
		for _, header := range *p.Headers {
			secrets = append(secrets, header.Value)
		}
	}
	if p.OIDC != nil {
		secrets = append(secrets, p.OIDC.Credentials, p.OIDC.P12Password)
	}
	return secrets
}

// failureCapture remembers the status and the body of an error response, so
// a refused save or test can be reported after the handler has answered.
type failureCapture struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	detail string
}

func (c *failureCapture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
	c.ResponseWriter.WriteHeader(status)
}

func (c *failureCapture) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if c.status >= http.StatusBadRequest && c.body.Len() < 2*aiFailureBodyLimit {
		c.body.Write(b)
	}
	return c.ResponseWriter.Write(b)
}

// ReportServerError keeps the [ERROR] alert working through the wrapper, and
// the cause for the refusal notice.
func (c *failureCapture) ReportServerError(detail string) {
	c.detail = detail
	if reporter, ok := c.ResponseWriter.(middleware.ServerErrorReporter); ok {
		reporter.ReportServerError(detail)
	}
}

// reportRefusal notifies a save (or a test) the API refused or failed.
func (h *AIHandler) reportRefusal(capture *failureCapture, r *http.Request, action string,
	p *aiConnectionPayload) {
	if capture.status < http.StatusBadRequest {
		return
	}
	body := strings.TrimSpace(capture.body.String())
	if capture.detail != "" {
		body += "\n" + capture.detail
	}
	body = ai.MaskSecrets(body, payloadSecrets(p))
	code := capture.status
	h.notifyAIFailure(r, action, p.Name, p.Provider, strings.TrimSpace(p.BaseURL), &code, "", body)
}

// notifyAIFailure logs and posts one failed test or save. body must already
// be masked; it is truncated here.
func (h *AIHandler) notifyAIFailure(r *http.Request, action, name, provider, endpoint string,
	httpCode *int, step, body string) {
	code := "none"
	if httpCode != nil {
		code = strconv.Itoa(*httpCode)
	}
	cid := middleware.CIDFromContext(r.Context())
	who := h.who(r)
	body = truncateText(body, aiFailureBodyLimit)
	slog.Warn("ai connection "+action+" failed", "who", who, "name", name, "provider", provider,
		"endpoint", endpoint, "http_code", code, "step", step, "cid", cid, "body", body)
	stepPart := ""
	if step != "" {
		stepPart = ", step = " + step
	}
	notifyText(h.notify, fmt.Sprintf(
		"[AI] :warning: AI subscription %s failed by %s, name = %s, provider = %s, endpoint = %s%s, http = %s, cid = %s : %s",
		action, who, name, provider, endpoint, stepPart, code, cid, body))
}

// who names the caller in a notice.
func (h *AIHandler) who(r *http.Request) string {
	userID, _ := middleware.UserIDFromContext(r.Context())
	if h.users == nil {
		return userID
	}
	user, err := h.users.FindByID(r.Context(), userID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			slog.Debug("ai notice: user lookup failed", "error", err)
		}
		return userID
	}
	return memberLabel(user) + " (" + userID + ")"
}

// truncateText cuts text to limit bytes, at a rune boundary.
func truncateText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }
