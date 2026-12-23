package store

import (
	"context"
	"sync"
	"testing"
	"time"

	"strong-fish-api/internal/models"
	"strong-fish-api/internal/utils"
)

// TestRenewPromptKey: opening the external prompt again expires the previous
// key at once, concurrent openings leave a single live key, and the member's
// other keys and the other members' prompts are untouched.
func TestRenewPromptKey(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	keys := NewApiKeyStore(pool)
	user := seedUser(t, pool, "promptkey.sql@example.test")
	other := seedUser(t, pool, "promptkey.other.sql@example.test")

	works := func(token string) bool {
		_, err := keys.VerifyHash(ctx, utils.HashToken(token))
		return err == nil
	}
	_, own, err := keys.Create(ctx, user, "my script", nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	_, others, err := keys.RenewPromptKey(ctx, other, time.Hour)
	if err != nil {
		t.Fatalf("RenewPromptKey(other): %v", err)
	}
	key, first, err := keys.RenewPromptKey(ctx, user, time.Hour)
	if err != nil {
		t.Fatalf("RenewPromptKey: %v", err)
	}
	if key.Description != models.PromptKeyName || key.ExpiresAt == nil || !works(first) {
		t.Fatalf("unexpected first key: %+v", key)
	}

	const n = 12
	tokens := make([]string, n)
	var wg sync.WaitGroup
	for i := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, token, err := keys.RenewPromptKey(ctx, user, time.Hour)
			if err != nil {
				t.Errorf("concurrent RenewPromptKey: %v", err)
			}
			tokens[i] = token
		}()
	}
	wg.Wait()
	live := 0
	for _, token := range tokens {
		if works(token) {
			live++
		}
	}
	if live != 1 || works(first) {
		t.Errorf("%d live keys, first still works: %v; want a single live key", live, works(first))
	}
	if !works(own) || !works(others) {
		t.Error("the member's own key and the other member's prompt key must still work")
	}
	if _, _, err := keys.RenewPromptKey(ctx, "00000000-0000-4000-8000-0000000000ff", time.Hour); err != ErrNotFound {
		t.Errorf("unknown user: %v; want ErrNotFound", err)
	}
}
