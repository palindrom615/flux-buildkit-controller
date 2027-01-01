package artifact

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Fetcher downloads, verifies, and extracts Flux source-controller tar.gz artifacts.
type Fetcher struct {
	HTTPClient *http.Client
	// HostOverride optionally replaces the URL host (useful for local development
	// against a port-forwarded source-controller).
	HostOverride string
}

// NewFetcher creates a Fetcher with sensible HTTP timeouts.
func NewFetcher(hostOverride string) *Fetcher {
	return &Fetcher{
		HTTPClient: &http.Client{
			Timeout: 5 * time.Minute,
		},
		HostOverride: hostOverride,
	}
}

// FetchAndExtract downloads the Flux artifact tarball from artifactURL, verifies its
// sha256 digest if expectedDigest is provided, and extracts it safely into destDir.
func (f *Fetcher) FetchAndExtract(ctx context.Context, artifactURL, expectedDigest, destDir string) error {
	resolvedURL, err := f.resolveURL(artifactURL)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resolvedURL, nil)
	if err != nil {
		return fmt.Errorf("create artifact request: %w", err)
	}

	client := f.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download artifact: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download artifact: unexpected HTTP status %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp("", "flux-artifact-*.tar.gz")
	if err != nil {
		return fmt.Errorf("create temp archive: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, hasher), resp.Body); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("read artifact body: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp archive: %w", err)
	}

	if expectedDigest != "" {
		actual := "sha256:" + hex.EncodeToString(hasher.Sum(nil))
		if err := verifyDigest(expectedDigest, actual); err != nil {
			return err
		}
	}

	if err := extractTarGz(tmpPath, destDir); err != nil {
		return fmt.Errorf("extract artifact: %w", err)
	}
	return nil
}

func (f *Fetcher) resolveURL(raw string) (string, error) {
	if f.HostOverride == "" {
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse artifact URL: %w", err)
	}
	u.Host = f.HostOverride
	return u.String(), nil
}

func verifyDigest(expected, actual string) error {
	// Flux artifacts use "<algo>:<hex>" (typically "sha256:...").
	if !strings.Contains(expected, ":") {
		expected = "sha256:" + expected
	}
	if !strings.EqualFold(expected, actual) {
		return fmt.Errorf("artifact digest mismatch: expected %s, got %s", expected, actual)
	}
	return nil
}

func extractTarGz(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}
	defer gzr.Close()

	cleanDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cleanDest, 0o755); err != nil {
		return err
	}

	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}

		target, err := safeJoin(cleanDest, hdr.Name)
		if err != nil {
			return err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			dirMode := (os.FileMode(hdr.Mode) & 0o777) | 0o755
			if err := os.MkdirAll(target, dirMode); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			// Flux source-controller tarballs may carry restrictive permissions
			// (e.g. 0600). Normalize regular files to git-like 0644 / 0755 so
			// COPY into non-root container images stays readable.
			fileMode := os.FileMode(hdr.Mode) & 0o777
			if fileMode&0o111 != 0 {
				fileMode |= 0o755
			} else {
				fileMode |= 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fileMode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
			if err := os.Chmod(target, fileMode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			linkTarget := hdr.Linkname
			if filepath.IsAbs(linkTarget) {
				return fmt.Errorf("absolute symlink target %q is not allowed", linkTarget)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(target), linkTarget))
			if !isWithin(cleanDest, resolved) {
				return fmt.Errorf("symlink %q escapes destination directory", hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(linkTarget, target); err != nil {
				return err
			}
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			// Metadata headers handled automatically by archive/tar.
		default:
			// Ignore special device/fifo entries.
		}
	}
	return nil
}

func safeJoin(baseDir, entry string) (string, error) {
	cleaned := filepath.Clean(entry)
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("invalid archive path %q", entry)
	}
	target := filepath.Join(baseDir, cleaned)
	if !isWithin(baseDir, target) {
		return "", fmt.Errorf("archive path %q escapes destination directory", entry)
	}
	return target, nil
}

func isWithin(baseDir, target string) bool {
	rel, err := filepath.Rel(baseDir, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}
