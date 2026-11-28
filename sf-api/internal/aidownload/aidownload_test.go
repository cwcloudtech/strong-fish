package aidownload

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T, ttl time.Duration) *Store {
	t.Helper()
	return New(t.TempDir(), ttl, time.Minute, 1<<20, "https://api.strong-fish.com", nil)
}

// TestSaveAndOpen is the round trip: a parked file comes back by its id, with
// its name, content type and bytes, under a public /v1/ai-downloads/ url.
func TestSaveAndOpen(t *testing.T) {
	store := newStore(t, time.Hour)
	url, id, err := store.Save("11111111-1111-1111-1111-111111111111", "fitness.pdf", []byte("%PDF-1.4 data"))
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !strings.HasPrefix(url, "https://api.strong-fish.com/v1/ai-downloads/") || !strings.HasSuffix(url, id) {
		t.Errorf("url = %q (id %q)", url, id)
	}
	path, name, ct, err := store.Open(id)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if name != "fitness.pdf" || ct != "application/pdf" {
		t.Errorf("name=%q ct=%q", name, ct)
	}
	if b, _ := os.ReadFile(path); string(b) != "%PDF-1.4 data" {
		t.Errorf("content mismatch: %q", b)
	}
}

// TestOpenRejectsBadIDs: an id can carry no slash, dot-dot or other path, so a
// capability from the URL can never escape the base folder.
func TestOpenRejectsBadIDs(t *testing.T) {
	store := newStore(t, time.Hour)
	for _, id := range []string{"", "nope", "../../etc/passwd", "u1-ttl-../x", "u1-ttl-a/b", "u1/ttl/x", "u1-ttl-"} {
		if _, _, _, err := store.Open(id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Open(%q) = %v, want ErrInvalidID", id, err)
		}
	}
}

// TestOpenNotFound: a well-formed id that was never saved (or already swept).
func TestOpenNotFound(t *testing.T) {
	store := newStore(t, time.Hour)
	if _, _, _, err := store.Open("u1-ttl-deadbeef"); !errors.Is(err, ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}
}

// TestOpenExpired: a folder older than the TTL is treated as expired and removed,
// so a stale link never serves even before the sweeper runs. (Aged with Chtimes
// rather than a sleep.)
func TestOpenExpired(t *testing.T) {
	store := newStore(t, time.Minute)
	_, id, err := store.Save("u1", "x.png", []byte("img"))
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	dir := filepath.Join(store.baseDir, id)
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if _, _, _, err := store.Open(id); !errors.Is(err, ErrExpired) {
		t.Errorf("want ErrExpired, got %v", err)
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Errorf("expired folder was not removed")
	}
}

// TestSweep removes folders past the TTL and leaves live ones alone.
func TestSweep(t *testing.T) {
	store := newStore(t, time.Minute)
	_, oldID, _ := store.Save("u1", "old.pdf", []byte("d"))
	_, liveID, _ := store.Save("u2", "live.pdf", []byte("d"))
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(filepath.Join(store.baseDir, oldID), old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	n, err := store.Sweep()
	if err != nil || n != 1 {
		t.Fatalf("sweep removed %d (err %v), want 1", n, err)
	}
	if _, _, _, err := store.Open(liveID); err != nil {
		t.Errorf("sweep removed the live file: %v", err)
	}
}
