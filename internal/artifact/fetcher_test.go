package artifact

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func buildTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write tar body: %v", err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}

	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, "sha256:" + hex.EncodeToString(sum[:])
}

func TestFetchAndExtractSuccess(t *testing.T) {
	archive, digest := buildTarGz(t, map[string]string{
		"Dockerfile":  "FROM scratch\n",
		"app/main.go": "package main\n",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer srv.Close()

	dest := t.TempDir()
	fetcher := NewFetcher("")
	if err := fetcher.FetchAndExtract(context.Background(), srv.URL+"/artifact.tar.gz", digest, dest); err != nil {
		t.Fatalf("FetchAndExtract failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dest, "Dockerfile"))
	if err != nil {
		t.Fatalf("read extracted Dockerfile: %v", err)
	}
	if string(got) != "FROM scratch\n" {
		t.Fatalf("unexpected Dockerfile content: %q", string(got))
	}
	info, err := os.Stat(filepath.Join(dest, "Dockerfile"))
	if err != nil {
		t.Fatalf("stat Dockerfile: %v", err)
	}
	if info.Mode().Perm()&0o044 != 0o044 {
		t.Fatalf("expected world-readable permissions, got %o", info.Mode().Perm())
	}
}

func TestFetchAndExtractDigestMismatch(t *testing.T) {
	archive, _ := buildTarGz(t, map[string]string{"Dockerfile": "FROM scratch\n"})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer srv.Close()

	fetcher := NewFetcher("")
	err := fetcher.FetchAndExtract(context.Background(), srv.URL+"/artifact.tar.gz", "sha256:0000", t.TempDir())
	if err == nil {
		t.Fatal("expected digest mismatch error, got nil")
	}
}

func TestFetchAndExtractRejectsPathTraversal(t *testing.T) {
	archive, digest := buildTarGz(t, map[string]string{
		"../../escape.txt": "nope",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer srv.Close()

	fetcher := NewFetcher("")
	err := fetcher.FetchAndExtract(context.Background(), srv.URL+"/artifact.tar.gz", digest, t.TempDir())
	if err == nil {
		t.Fatal("expected path traversal error, got nil")
	}
}
