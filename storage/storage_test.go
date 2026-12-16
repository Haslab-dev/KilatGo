package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLocalStorageCRUD(t *testing.T) {
	dir := t.TempDir()
	ls, err := NewLocalStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if err := ls.Put(ctx, "avatars/u1.txt", []byte("hello-kilat"), "text/plain"); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	got, err := ls.Get(ctx, "avatars/u1.txt")
	if err != nil || string(got) != "hello-kilat" {
		t.Fatalf("Get failed: %q %v", got, err)
	}

	info, err := ls.Head(ctx, "avatars/u1.txt")
	if err != nil || info.Size != 11 || info.ETag == "" {
		t.Fatalf("Head failed: %+v %v", info, err)
	}

	presigned, err := ls.PresignURL(ctx, "GET", "avatars/u1.txt", time.Minute)
	if err != nil || !strings.HasPrefix(presigned, "file://") {
		t.Fatalf("PresignURL failed: %q %v", presigned, err)
	}

	// Path traversal must be rejected
	if err := ls.Put(ctx, "../escape.txt", []byte("bad"), ""); err == nil {
		t.Fatal("expected path traversal error")
	}

	if err := ls.Delete(ctx, "avatars/u1.txt"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := ls.Get(ctx, "avatars/u1.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestS3StorageSigV4AndPresign(t *testing.T) {
	var mu sync.Mutex
	objects := make(map[string][]byte)
	var lastAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHdr := r.Header.Get("Authorization")
		if !strings.HasPrefix(authHdr, "AWS4-HMAC-SHA256 ") ||
			!strings.Contains(authHdr, "Credential=AKIAEXAMPLE/") ||
			!strings.Contains(authHdr, "SignedHeaders=") ||
			!strings.Contains(authHdr, "Signature=") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mu.Lock()
		lastAuth = authHdr
		mu.Unlock()

		key := r.URL.Path
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = b
			mu.Unlock()
			w.Header().Set("ETag", `"abc123"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			mu.Lock()
			b, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
		case http.MethodHead:
			mu.Lock()
			b, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("ETag", `"abc123"`)
			w.Header().Set("Content-Length", "5")
			_ = b
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			mu.Lock()
			_, ok := objects[key]
			delete(objects, key)
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	s3 := NewS3Storage(S3Config{
		Endpoint:        srv.URL,
		Region:          "us-east-1",
		Bucket:          "mybucket",
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "secretkey123",
		UsePathStyle:    true,
	})
	ctx := context.Background()

	if err := s3.Put(ctx, "docs/hello.bin", []byte("kilat"), "application/octet-stream"); err != nil {
		t.Fatalf("S3 Put failed: %v", err)
	}
	if lastAuth == "" {
		t.Fatal("expected SigV4 Authorization header")
	}

	data, err := s3.Get(ctx, "docs/hello.bin")
	if err != nil || string(data) != "kilat" {
		t.Fatalf("S3 Get failed: %q %v", data, err)
	}

	info, err := s3.Head(ctx, "docs/hello.bin")
	if err != nil || info.ETag != "abc123" {
		t.Fatalf("S3 Head failed: %+v %v", info, err)
	}

	presigned, err := s3.PresignURL(ctx, "GET", "docs/hello.bin", 5*time.Minute)
	if err != nil {
		t.Fatalf("S3 PresignURL failed: %v", err)
	}
	pu, err := url.Parse(presigned)
	if err != nil {
		t.Fatal(err)
	}
	q := pu.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" ||
		q.Get("X-Amz-Expires") != "300" ||
		q.Get("X-Amz-Signature") == "" {
		t.Fatalf("unexpected presigned query: %s", presigned)
	}

	if err := s3.Delete(ctx, "docs/hello.bin"); err != nil {
		t.Fatalf("S3 Delete failed: %v", err)
	}
	if _, err := s3.Get(ctx, "docs/hello.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
