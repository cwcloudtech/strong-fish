package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"strong-fish-api/internal/ai"
	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/models"
	"strong-fish-api/internal/store"
)

// withTestToolKey is a request carrying token as its prompt's tool key.
func withTestToolKey(r *http.Request, token string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), toolKeyCtxKey{}, &toolKey{token: token}))
}

// fakeToolKeys stands in for store.ApiKeyStore and records every call, in order.
type fakeToolKeys struct {
	calls     []string
	userID    string
	name      string
	expiresAt time.Time
	deleted   []string
	createErr error
	deleteErr error
}

func (f *fakeToolKeys) Create(_ context.Context, userID, description string, expiresAt *time.Time) (models.ApiKey, string, error) {
	f.calls = append(f.calls, "create")
	if f.createErr != nil {
		return models.ApiKey{}, "", f.createErr
	}
	f.userID, f.name = userID, description
	if expiresAt != nil {
		f.expiresAt = *expiresAt
	}
	return models.ApiKey{ID: "key-1", UserID: userID, Description: description, ExpiresAt: expiresAt}, "minted-token", nil
}

func (f *fakeToolKeys) Delete(_ context.Context, userID, id string) error {
	f.calls = append(f.calls, "delete")
	f.deleted = append(f.deleted, userID+"/"+id)
	return f.deleteErr
}

func (f *fakeToolKeys) PurgeExpiredToolKeys(_ context.Context, userID string) error {
	f.calls = append(f.calls, "purge:"+userID)
	return nil
}

var toolKeyNameRe = regexp.MustCompile(models.ToolKeyPattern)

func TestNewToolKeyName(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		name, err := newToolKeyName()
		if err != nil {
			t.Fatalf("newToolKeyName: %v", err)
		}
		if !toolKeyNameRe.MatchString(name) {
			t.Fatalf("name %q does not match %s", name, models.ToolKeyPattern)
		}
		seen[name] = true
	}
	if len(seen) < 190 {
		t.Errorf("only %d distinct names out of 200: not random enough", len(seen))
	}
}

// agentRig is a provider that asks for one strong_fish_api read and then answers
// (or fails on the second round), plus the loopback API recording what the
// tool sent.
func agentRig(t *testing.T, failSecondRound bool) (*AIHandler, *recordingAPI, models.AIConnection) {
	t.Helper()
	h, rec, done := newToolHandler(t)
	t.Cleanup(done)

	rounds := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rounds++
		if rounds == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1",
				"type":"function","function":{"name":"strong_fish_api",
				"arguments":"{\"path\":\"/v1/training\"}"}}]}}]}`))
			return
		}
		if failSecondRound {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Three sets."}}]}`))
	}))
	t.Cleanup(provider.Close)

	return h, rec, models.AIConnection{
		Provider: "openai", Format: models.AIFormatOpenAI, BaseURL: provider.URL,
		Model: "gpt-4o-mini", Token: "sk-test", MaxTokens: 512,
	}
}

// memberChatRequest is a signed-in chat request (JWT and API key both present)
// for member u-1.
func memberChatRequest() *http.Request {
	req := chatRequest()
	return req.WithContext(middleware.ContextWithUserID(req.Context(), "u-1"))
}

func askWithTools(h *AIHandler, conn models.AIConnection) (ai.Response, error) {
	return h.converse(memberChatRequest(), conn, ai.Request{
		System:   "you are the coach",
		Messages: []ai.Turn{ai.TurnOf(models.ChatRoleUser, "what is my block?")},
		Tools:    h.tools(),
	})
}

// A prompt with tools mints an ai-agent-* key for the member (after purging
// their expired leftovers), the tool authenticates with it alone, and it is
// deleted once the answer is in.
func TestConverseMintsAndDeletesToolKey(t *testing.T) {
	h, rec, conn := agentRig(t, false)
	keys := &fakeToolKeys{}
	h.WithToolKeys(keys, 0) // 0 → the 2h default

	before := time.Now()
	answer, err := askWithTools(h, conn)
	if err != nil {
		t.Fatalf("converse: %v", err)
	}
	if answer.Message != "Three sets." {
		t.Errorf("message = %q", answer.Message)
	}

	if strings.Join(keys.calls, ",") != "purge:u-1,create,delete" {
		t.Errorf("calls = %v, want purge, create, delete", keys.calls)
	}
	if keys.userID != "u-1" {
		t.Errorf("key minted for %q, want u-1", keys.userID)
	}
	if !toolKeyNameRe.MatchString(keys.name) {
		t.Errorf("key name %q is not ai-agent-xxxxxx", keys.name)
	}
	if ttl := keys.expiresAt.Sub(before); ttl < 2*time.Hour-time.Minute || ttl > 2*time.Hour+time.Minute {
		t.Errorf("key TTL = %v, want ~2h", ttl)
	}
	if len(keys.deleted) != 1 || keys.deleted[0] != "u-1/key-1" {
		t.Errorf("deleted = %v, want the minted key", keys.deleted)
	}

	if rec.hits != 1 {
		t.Fatalf("tool self-calls = %d, want 1", rec.hits)
	}
	if rec.apiKey != "minted-token" {
		t.Errorf("tool X-Api-Key = %q, want the minted key", rec.apiKey)
	}
	if rec.auth != "" {
		t.Errorf("the member's JWT was forwarded: %q", rec.auth)
	}
}

func TestConverseToolKeyCustomTTL(t *testing.T) {
	h, _, conn := agentRig(t, false)
	keys := &fakeToolKeys{}
	h.WithToolKeys(keys, 5*time.Hour)

	before := time.Now()
	if _, err := askWithTools(h, conn); err != nil {
		t.Fatalf("converse: %v", err)
	}
	if ttl := keys.expiresAt.Sub(before); ttl < 5*time.Hour-time.Minute || ttl > 5*time.Hour+time.Minute {
		t.Errorf("key TTL = %v, want ~5h", ttl)
	}
}

// The key is deleted even when the model call fails mid-loop.
func TestConverseDeletesToolKeyOnError(t *testing.T) {
	h, rec, conn := agentRig(t, true)
	keys := &fakeToolKeys{}
	h.WithToolKeys(keys, time.Hour)

	if _, err := askWithTools(h, conn); err == nil {
		t.Fatal("expected the failing provider to surface an error")
	}
	if rec.apiKey != "minted-token" {
		t.Errorf("tool X-Api-Key = %q, want the minted key", rec.apiKey)
	}
	if len(keys.deleted) != 1 || keys.deleted[0] != "u-1/key-1" {
		t.Errorf("deleted = %v, want the minted key deleted after the failure", keys.deleted)
	}
}

// A failed delete is only logged: the answer still comes back (the key expires).
func TestConverseSurvivesFailedDelete(t *testing.T) {
	h, _, conn := agentRig(t, false)
	keys := &fakeToolKeys{deleteErr: errors.New("db down")}
	h.WithToolKeys(keys, time.Hour)

	if _, err := askWithTools(h, conn); err != nil {
		t.Fatalf("converse: %v", err)
	}
	if len(keys.deleted) != 1 {
		t.Errorf("delete should have been attempted once, got %v", keys.deleted)
	}
}

// Fail closed: a key that cannot be minted leaves the tools with no credential
// at all - never the member's own.
func TestConverseFailsClosedWhenMintFails(t *testing.T) {
	h, rec, conn := agentRig(t, false)
	keys := &fakeToolKeys{createErr: errors.New("db down")}
	h.WithToolKeys(keys, time.Hour)

	if _, err := askWithTools(h, conn); err != nil {
		t.Fatalf("converse: %v", err)
	}
	if rec.hits != 1 {
		t.Fatalf("tool self-calls = %d, want 1", rec.hits)
	}
	if rec.apiKey != "" || rec.auth != "" {
		t.Errorf("credential sent without a minted key: key=%q auth=%q", rec.apiKey, rec.auth)
	}
	if len(keys.deleted) != 0 {
		t.Errorf("nothing was minted, nothing should be deleted: %v", keys.deleted)
	}
}

// No tools offered (a plain reading): no key is minted.
func TestConverseWithoutToolsMintsNoKey(t *testing.T) {
	h, _, conn := agentRig(t, false)
	keys := &fakeToolKeys{}
	h.WithToolKeys(keys, time.Hour)

	_, _ = h.converse(memberChatRequest(), conn, ai.Request{
		System:   "you are the coach",
		Messages: []ai.Turn{ai.TurnOf(models.ChatRoleUser, "hi")},
	})
	if len(keys.calls) != 0 {
		t.Errorf("calls = %v, want none without tools", keys.calls)
	}
}

// The key is deleted even when the loop panics.
func TestToolKeyReleasedOnPanic(t *testing.T) {
	h := NewAIHandler(nil, nil, nil, "")
	keys := &fakeToolKeys{}
	h.WithToolKeys(keys, time.Hour)

	func() {
		defer func() { _ = recover() }()
		_, release := h.withToolKey(memberChatRequest())
		defer release()
		panic("mid-prompt")
	}()
	if len(keys.deleted) != 1 {
		t.Errorf("deleted = %v, want the key deleted despite the panic", keys.deleted)
	}
}

// A member cannot create a key under the assistant's reserved prefix, which
// the listing would hide from them.
func TestApiKeyCreateRejectsReservedPrefix(t *testing.T) {
	h := NewApiKeyHandler(nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/users/me/api-keys",
		strings.NewReader(`{"description":"ai-agent-abc123"}`))
	req = req.WithContext(middleware.ContextWithUserID(req.Context(), "u-1"))
	w := httptest.NewRecorder()
	h.Create(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for a reserved description", w.Code)
	}
	if !strings.Contains(w.Body.String(), CodeApiKeyReserved) {
		t.Errorf("body = %s, want the %s code", w.Body.String(), CodeApiKeyReserved)
	}
}

// The member revoked the key from their list mid-prompt: the deferred delete
// finds it gone (store.ErrNotFound) and the answer still comes back cleanly.
func TestConverseToleratesAlreadyDeletedKey(t *testing.T) {
	h, _, conn := agentRig(t, false)
	keys := &fakeToolKeys{deleteErr: store.ErrNotFound}
	h.WithToolKeys(keys, time.Hour)

	if _, err := askWithTools(h, conn); err != nil {
		t.Fatalf("converse: %v", err)
	}
	if len(keys.deleted) != 1 {
		t.Errorf("delete should have been attempted once, got %v", keys.deleted)
	}
}

// A 401 on a minted key means it was revoked mid-prompt: the model is told so
// (stop, tell the member, don't retry), and no further call is made with it.
func TestToolKeyRevokedMidPrompt(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	h := NewAIHandler(nil, nil, nil, "").WithLoopback(server.URL)

	req := withTestToolKey(memberChatRequest(), "revoked-token")
	for i := 0; i < 2; i++ {
		out := parseToolResult(t, h.toolSfAPI(req, "GET", "/v1/training", nil, ""))
		if out["revoked"] != true {
			t.Fatalf("call %d: want a revoked result, got %v", i, out)
		}
		note, _ := out["note"].(string)
		if !strings.Contains(note, "revoked") || !strings.Contains(note, "do not retry") ||
			!strings.Contains(note, "Do NOT call") {
			t.Errorf("call %d: note should say revoked, stop and don't retry: %q", i, note)
		}
	}
	if hits != 1 {
		t.Errorf("API hits = %d, want 1: no call after the key is known revoked", hits)
	}
}
