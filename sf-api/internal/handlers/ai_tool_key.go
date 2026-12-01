package handlers

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"sync/atomic"
	"time"

	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/models"
	"strong-fish-api/internal/store"
)

// The assistant's tool calls never carry the member's own credential (their
// session JWT or their API key). For each prompt that offers tools, a dedicated
// short-lived API key is minted for the member, the loopback calls authenticate
// with it in X-Api-Key, and it is deleted the moment the answer is done -
// success, error or panic alike. If the delete fails the key simply expires
// (SF_AI_TOOL_KEY_TTL_HOURS), and the next prompt purges it.
//
// The key is listed on the member's API keys screen like any other, so they
// can revoke it mid-prompt: the next tool call's 401 then tells the model the
// access was revoked (stop, tell the member, don't retry), and the deferred
// delete treats "already gone" as success.
//
// Fail closed: when no key can be minted the tools run with no credential at
// all, the API answers 401, and the model is told so as data. There is never a
// fallback to the member's own credential.

// DefaultToolKeyTTL is how long an assistant key lives when it is not deleted
// first (SF_AI_TOOL_KEY_TTL_HOURS unset).
const DefaultToolKeyTTL = 2 * time.Hour

// toolKeyCleanupTimeout bounds the post-answer delete, which runs on a context
// detached from the request's so a client that hung up still gets its key
// revoked.
const toolKeyCleanupTimeout = 5 * time.Second

const toolKeySuffixLen = 6

const toolKeyAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// toolKeyStore is the part of store.ApiKeyStore the assistant's keys need -
// narrow so the tests can stand a fake in.
type toolKeyStore interface {
	Create(ctx context.Context, userID, description string, expiresAt *time.Time) (models.ApiKey, string, error)
	Delete(ctx context.Context, userID, id string) error
	PurgeExpiredToolKeys(ctx context.Context, userID string) error
}

// toolKeyCtxKey carries the prompt's *toolKey from converse down to selfCall,
// inside the request's context.
type toolKeyCtxKey struct{}

// toolKey is the prompt's minted key: its plaintext, and whether a tool call
// has found it revoked (the member may delete it from their key list while the
// agent is still working) - after which no further call is made with it.
type toolKey struct {
	token   string
	revoked atomic.Bool
}

// WithToolKeys wires the API-key store the assistant mints its per-prompt tool
// keys in, and their lifetime (<= 0 means DefaultToolKeyTTL). Without it the
// tools get no credential at all.
func (h *AIHandler) WithToolKeys(keys toolKeyStore, ttl time.Duration) *AIHandler {
	if ttl <= 0 {
		ttl = DefaultToolKeyTTL
	}
	h.toolKeys, h.toolKeyTTL = keys, ttl
	return h
}

// newToolKeyName is "ai-agent-" + 6 crypto-random [a-z0-9].
func newToolKeyName() (string, error) {
	suffix := make([]byte, toolKeySuffixLen)
	max := big.NewInt(int64(len(toolKeyAlphabet)))
	for i := range suffix {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		suffix[i] = toolKeyAlphabet[n.Int64()]
	}
	return models.ToolKeyPrefix + string(suffix), nil
}

// withToolKey mints the prompt's tool key and returns the request carrying it
// in its context, plus the release that deletes it. release is always non-nil
// and safe to defer. On any failure the request comes back without a key (the
// tools then send no credential).
func (h *AIHandler) withToolKey(r *http.Request) (*http.Request, func()) {
	noop := func() {}
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok || h.toolKeys == nil {
		return r, noop
	}
	ctx := r.Context()

	// Leftovers of earlier prompts whose delete failed: ours only, expired only.
	if err := h.toolKeys.PurgeExpiredToolKeys(ctx, userID); err != nil {
		slog.Warn("ai: could not purge expired tool keys", "userId", userID, "error", err)
	}

	name, err := newToolKeyName()
	if err != nil {
		slog.Error("ai: could not name a tool key", "error", err)
		return r, noop
	}
	ttl := h.toolKeyTTL
	if ttl <= 0 {
		ttl = DefaultToolKeyTTL
	}
	expiresAt := time.Now().Add(ttl)
	key, token, err := h.toolKeys.Create(ctx, userID, name, &expiresAt)
	if err != nil || token == "" {
		slog.Error("ai: could not mint a tool key; tools run unauthenticated", "userId", userID, "error", err)
		return r, noop
	}

	release := func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), toolKeyCleanupTimeout)
		defer cancel()
		err := h.toolKeys.Delete(cleanup, userID, key.ID)
		switch {
		case err == nil:
		case errors.Is(err, store.ErrNotFound):
			// Already gone: the member revoked it from their key list mid-prompt.
			slog.Debug("ai: the tool key was already deleted", "keyId", key.ID)
		default:
			slog.Warn("ai: could not delete the tool key; it will expire", "keyId", key.ID, "error", err)
		}
	}
	return r.WithContext(context.WithValue(ctx, toolKeyCtxKey{}, &toolKey{token: token})), release
}

// toolKeyFrom is the prompt's tool key, or nil when none was minted.
func toolKeyFrom(ctx context.Context) *toolKey {
	key, _ := ctx.Value(toolKeyCtxKey{}).(*toolKey)
	return key
}

// toolKeyRevokedResult is what the model is handed once the prompt's key has
// been revoked: stop calling the API, tell the member, do not retry.
func toolKeyRevokedResult() string {
	return aiToolJSON(map[string]any{
		"status": http.StatusUnauthorized, "revoked": true,
		"note": "the temporary access key this conversation used to call the strong-fish API was " +
			"revoked (most likely by the member, from their API keys) or has expired. Do NOT call " +
			"the API again in this answer and do not retry: tell the member their assistant's " +
			"access was revoked, answer from what you already have, and say they can ask again to " +
			"start a new one.",
	})
}
