package aidownload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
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
	url, id, err := store.Save(context.Background(), "11111111-1111-1111-1111-111111111111", "fitness.pdf", []byte("%PDF-1.4 data"))
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !strings.HasPrefix(url, "https://api.strong-fish.com/v1/ai-downloads/") || !strings.HasSuffix(url, id) {
		t.Errorf("url = %q (id %q)", url, id)
	}
	f, err := store.Open(context.Background(), id)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if f.Name != "fitness.pdf" || f.ContentType != "application/pdf" {
		t.Errorf("name=%q ct=%q", f.Name, f.ContentType)
	}
	if b, _ := os.ReadFile(f.Path); string(b) != "%PDF-1.4 data" {
		t.Errorf("content mismatch: %q", b)
	}
}

// TestOpenRejectsBadIDs: an id can carry no slash, dot-dot or other path, so a
// capability from the URL can never escape the base folder.
func TestOpenRejectsBadIDs(t *testing.T) {
	store := newStore(t, time.Hour)
	for _, id := range []string{"", "nope", "../../etc/passwd", "u1-ttl-../x", "u1-ttl-a/b", "u1/ttl/x", "u1-ttl-"} {
		if _, err := store.Open(context.Background(), id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Open(%q) = %v, want ErrInvalidID", id, err)
		}
	}
}

// TestOpenNotFound: a well-formed id that was never saved (or already swept).
func TestOpenNotFound(t *testing.T) {
	store := newStore(t, time.Hour)
	if _, err := store.Open(context.Background(), "u1-ttl-deadbeef"); !errors.Is(err, ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}
}

// TestOpenExpired: a folder older than the TTL is treated as expired and removed,
// so a stale link never serves even before the sweeper runs. (Aged with Chtimes
// rather than a sleep.)
func TestOpenExpired(t *testing.T) {
	store := newStore(t, time.Minute)
	_, id, err := store.Save(context.Background(), "u1", "x.png", []byte("img"))
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	dir := filepath.Join(store.baseDir, id)
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if _, err := store.Open(context.Background(), id); !errors.Is(err, ErrExpired) {
		t.Errorf("want ErrExpired, got %v", err)
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Errorf("expired folder was not removed")
	}
}

// TestSweep removes folders past the TTL and leaves live ones alone.
func TestSweep(t *testing.T) {
	store := newStore(t, time.Minute)
	_, oldID, _ := store.Save(context.Background(), "u1", "old.pdf", []byte("d"))
	_, liveID, _ := store.Save(context.Background(), "u2", "live.pdf", []byte("d"))
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(filepath.Join(store.baseDir, oldID), old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	n, err := store.Sweep(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("sweep removed %d (err %v), want 1", n, err)
	}
	if _, err := store.Open(context.Background(), liveID); err != nil {
		t.Errorf("sweep removed the live file: %v", err)
	}
}

// fakeRemote is an in-memory bucket: keys relative to the prefix, with a
// settable LastModified per key so expiry is tested without sleeping.
type fakeRemote struct {
	mu      sync.Mutex
	objects map[string][]byte
	types   map[string]string
	mod     map[string]time.Time
}

func newFakeRemote() *fakeRemote {
	return &fakeRemote{objects: map[string][]byte{}, types: map[string]string{}, mod: map[string]time.Time{}}
}

func (f *fakeRemote) Put(_ context.Context, key, ct string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = append([]byte(nil), data...)
	f.types[key] = ct
	f.mod[key] = time.Now()
	return nil
}

func (f *fakeRemote) Get(_ context.Context, key string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[key]
	if !ok {
		return nil, errors.New("S3 answered 404 NoSuchKey")
	}
	return b, nil
}

func (f *fakeRemote) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
	delete(f.mod, key)
	return nil
}

func (f *fakeRemote) List(_ context.Context, prefix string) ([]RemoteObject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []RemoteObject
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, RemoteObject{Key: k, Modified: f.mod[k]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (f *fakeRemote) age(id string, d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.mod {
		if strings.HasPrefix(k, id+"/") {
			f.mod[k] = time.Now().Add(-d)
		}
	}
}

func newRemoteStore(t *testing.T, ttl time.Duration) (*Store, *fakeRemote) {
	t.Helper()
	remote := newFakeRemote()
	return newStore(t, ttl).WithRemote(remote), remote
}

// TestRemoteSaveAndOpen: with a remote the file goes to `{id}/{filename}` in the
// bucket (nothing on disk), the URL is unchanged, and Open serves the bytes.
func TestRemoteSaveAndOpen(t *testing.T) {
	store, remote := newRemoteStore(t, time.Hour)
	ctx := context.Background()
	url, id, err := store.Save(ctx, "11111111-1111-1111-1111-111111111111", "session.png", []byte("PNGDATA"))
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if url != "https://api.strong-fish.com/v1/ai-downloads/"+id {
		t.Errorf("url = %q", url)
	}
	if _, ok := remote.objects[id+"/session.png"]; !ok {
		t.Fatalf("object not stored under {id}/{filename}: %v", remote.objects)
	}
	if remote.types[id+"/session.png"] != "image/png" {
		t.Errorf("content type = %q", remote.types[id+"/session.png"])
	}
	if _, statErr := os.Stat(filepath.Join(store.baseDir, id)); !os.IsNotExist(statErr) {
		t.Errorf("remote save also wrote to disk")
	}
	f, err := store.Open(ctx, id)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if f.Path != "" || string(f.Data) != "PNGDATA" || f.Name != "session.png" || f.ContentType != "image/png" || f.Modified.IsZero() {
		t.Errorf("open = %+v", f)
	}
}

// TestRemoteOpenExpired: an object older than the TTL is deleted and answers
// ErrExpired, like an aged folder on disk.
func TestRemoteOpenExpired(t *testing.T) {
	store, remote := newRemoteStore(t, time.Minute)
	ctx := context.Background()
	_, id, err := store.Save(ctx, "u1", "x.pdf", []byte("d"))
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	remote.age(id, 2*time.Minute)
	if _, err := store.Open(ctx, id); !errors.Is(err, ErrExpired) {
		t.Errorf("want ErrExpired, got %v", err)
	}
	if len(remote.objects) != 0 {
		t.Errorf("expired object was not deleted: %v", remote.objects)
	}
}

// TestRemoteOpenFallsBackToDisk: a file written to disk before the switch to S3
// still serves; an id in neither place is ErrNotFound.
func TestRemoteOpenFallsBackToDisk(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	disk := New(dir, time.Hour, time.Minute, 1<<20, "https://api.strong-fish.com", nil)
	_, id, err := disk.Save(ctx, "u1", "old.pdf", []byte("disk"))
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	store := New(dir, time.Hour, time.Minute, 1<<20, "https://api.strong-fish.com", nil).WithRemote(newFakeRemote())
	f, err := store.Open(ctx, id)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if b, _ := os.ReadFile(f.Path); string(b) != "disk" || f.Name != "old.pdf" {
		t.Errorf("fallback open = %+v", f)
	}
	if _, err := store.Open(ctx, "u1-ttl-deadbeef"); !errors.Is(err, ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}
}

// TestRemoteSweep deletes bucket objects past the TTL, leaves live ones (and
// keys that aren't ours) alone, and still sweeps the disk.
func TestRemoteSweep(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	disk := New(dir, time.Minute, time.Minute, 1<<20, "https://api.strong-fish.com", nil)
	_, diskID, _ := disk.Save(ctx, "u0", "old.pdf", []byte("d"))
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(filepath.Join(dir, diskID), old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	remote := newFakeRemote()
	store := New(dir, time.Minute, time.Minute, 1<<20, "https://api.strong-fish.com", nil).WithRemote(remote)
	_, oldID, _ := store.Save(ctx, "u1", "old.pdf", []byte("d"))
	_, liveID, _ := store.Save(ctx, "u2", "live.pdf", []byte("d"))
	_ = remote.Put(ctx, "unrelated/file.txt", "text/plain", []byte("keep"))
	remote.age(oldID, 2*time.Minute)
	remote.mod["unrelated/file.txt"] = old

	n, err := store.Sweep(ctx)
	if err != nil || n != 2 {
		t.Fatalf("sweep removed %d (err %v), want 2 (1 remote + 1 disk)", n, err)
	}
	if _, err := store.Open(ctx, liveID); err != nil {
		t.Errorf("sweep removed the live file: %v", err)
	}
	if _, err := store.Open(ctx, oldID); !errors.Is(err, ErrNotFound) {
		t.Errorf("old remote file still there: %v", err)
	}
	if _, ok := remote.objects["unrelated/file.txt"]; !ok {
		t.Errorf("sweep deleted a key that isn't an ai download")
	}
	if _, statErr := os.Stat(filepath.Join(dir, diskID)); !os.IsNotExist(statErr) {
		t.Errorf("disk sweep did not run")
	}
}
