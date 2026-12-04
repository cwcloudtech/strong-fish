package aidownload

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestS3PathStyleRequests checks the client against a stub bucket: keys land
// under bucket/prefix, requests are SigV4-signed, and List strips the prefix
// and parses LastModified.
func TestS3PathStyleRequests(t *testing.T) {
	var putPath, putType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
			t.Errorf("unsigned request: %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPut:
			putPath, putType = r.URL.Path, r.Header.Get("Content-Type")
			_, _ = io.ReadAll(r.Body)
		case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
			if r.URL.Path != "/bkt" || r.URL.Query().Get("prefix") != "sf/ai/u1-ttl-ab/" {
				t.Errorf("list path=%q prefix=%q", r.URL.Path, r.URL.Query().Get("prefix"))
			}
			_, _ = io.WriteString(w, `<ListBucketResult><Contents><Key>sf/ai/u1-ttl-ab/f.pdf</Key>`+
				`<LastModified>2026-01-02T03:04:05.000Z</LastModified></Contents><IsTruncated>false</IsTruncated></ListBucketResult>`)
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, "BYTES")
		}
	}))
	defer srv.Close()

	c := &S3{Endpoint: srv.URL, Bucket: "bkt", AccessKey: "ak", SecretKey: "sk", Prefix: "sf/ai/", PathStyle: true}
	ctx := context.Background()
	if err := c.Put(ctx, "u1-ttl-ab/f.pdf", "application/pdf", []byte("x")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if putPath != "/bkt/sf/ai/u1-ttl-ab/f.pdf" || putType != "application/pdf" {
		t.Errorf("put path=%q type=%q", putPath, putType)
	}
	objs, err := c.List(ctx, "u1-ttl-ab/")
	if err != nil || len(objs) != 1 || objs[0].Key != "u1-ttl-ab/f.pdf" || objs[0].Modified.Year() != 2026 {
		t.Fatalf("list = %+v, %v", objs, err)
	}
	if b, err := c.Get(ctx, objs[0].Key); err != nil || string(b) != "BYTES" {
		t.Errorf("get = %q, %v", b, err)
	}
}
