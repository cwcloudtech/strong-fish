package store

import (
	"context"
	"testing"
	"time"

	"strong-fish-api/internal/utils"
)

// TestToolKeyQueries: the assistant's ai-agent-* keys show in the member's
// listing, authenticate until they expire (datetime precision), can be revoked
// by the member with the normal delete, and the purge deletes only expired
// ai-agent-* keys - never a member's own.
func TestToolKeyQueries(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	keys := NewApiKeyStore(pool)
	user := seedUser(t, pool, "toolkeys.sql@example.test")

	past := time.Now().Add(-time.Minute)
	future := time.Now().Add(2 * time.Hour)

	_, _, err := keys.Create(ctx, user, "my script", nil)
	if err != nil {
		t.Fatalf("Create own: %v", err)
	}
	_, _, err = keys.Create(ctx, user, "old script", &past)
	if err != nil {
		t.Fatalf("Create own expired: %v", err)
	}
	live, liveToken, err := keys.Create(ctx, user, "ai-agent-abc123", &future)
	if err != nil {
		t.Fatalf("Create live tool key: %v", err)
	}
	_, deadToken, err := keys.Create(ctx, user, "ai-agent-zzz999", &past)
	if err != nil {
		t.Fatalf("Create expired tool key: %v", err)
	}

	listed, err := keys.ListByUser(ctx, user)
	if err != nil {
		t.Fatalf("ListByUser: %v", err)
	}
	if len(listed) != 4 {
		t.Fatalf("listed %d keys, want all 4 (tool keys shown): %+v", len(listed), listed)
	}
	shown := false
	for _, k := range listed {
		if k.ID == live.ID && k.Description == "ai-agent-abc123" && k.ExpiresAt != nil {
			shown = true
		}
	}
	if !shown {
		t.Errorf("the live tool key should be listed with its expiry: %+v", listed)
	}

	if _, err := keys.VerifyHash(ctx, utils.HashToken(liveToken)); err != nil {
		t.Errorf("a live tool key should authenticate: %v", err)
	}
	if _, err := keys.VerifyHash(ctx, utils.HashToken(deadToken)); err != ErrNotFound {
		t.Errorf("an expired tool key (minutes ago) should not authenticate: %v", err)
	}

	if err := keys.PurgeExpiredToolKeys(ctx, user); err != nil {
		t.Fatalf("PurgeExpiredToolKeys: %v", err)
	}
	var remaining []string
	rows, err := pool.Query(ctx, `SELECT description FROM api_keys WHERE user_id = $1 ORDER BY description`, user)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		remaining = append(remaining, d)
	}
	rows.Close()
	want := []string{"ai-agent-abc123", "my script", "old script"}
	defer func() {
		// The member revokes the live tool key mid-prompt with the normal delete;
		// it stops authenticating at once, and the agent's own delete then finds
		// it gone.
		if err := keys.Delete(ctx, user, live.ID); err != nil {
			t.Fatalf("member delete of a tool key: %v", err)
		}
		if _, err := keys.VerifyHash(ctx, utils.HashToken(liveToken)); err != ErrNotFound {
			t.Errorf("a revoked tool key should not authenticate: %v", err)
		}
		if err := keys.Delete(ctx, user, live.ID); err != ErrNotFound {
			t.Errorf("second delete should be ErrNotFound, got %v", err)
		}
	}()
	if len(remaining) != len(want) {
		t.Fatalf("after purge: %v, want %v", remaining, want)
	}
	for i := range want {
		if remaining[i] != want[i] {
			t.Errorf("after purge: %v, want %v", remaining, want)
			break
		}
	}
}
