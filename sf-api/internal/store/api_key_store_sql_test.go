package store

import (
	"context"
	"testing"
	"time"

	"strong-fish-api/internal/utils"
)

// TestToolKeyQueries: the assistant's ai-agent-* keys are hidden from the
// member's listing, still authenticate until they expire (datetime precision),
// and the purge deletes only expired ai-agent-* keys - never a member's own.
func TestToolKeyQueries(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	keys := NewApiKeyStore(pool)
	user := seedUser(t, pool, "toolkeys.sql@example.test")

	past := time.Now().Add(-time.Minute)
	future := time.Now().Add(2 * time.Hour)

	own, _, err := keys.Create(ctx, user, "my script", nil)
	if err != nil {
		t.Fatalf("Create own: %v", err)
	}
	ownExpired, _, err := keys.Create(ctx, user, "old script", &past)
	if err != nil {
		t.Fatalf("Create own expired: %v", err)
	}
	_, liveToken, err := keys.Create(ctx, user, "ai-agent-abc123", &future)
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
	if len(listed) != 2 {
		t.Fatalf("listed %d keys, want the member's 2 (tool keys hidden): %+v", len(listed), listed)
	}
	for _, k := range listed {
		if k.ID != own.ID && k.ID != ownExpired.ID {
			t.Errorf("listing shows a tool key: %+v", k)
		}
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
