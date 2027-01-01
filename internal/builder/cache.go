package builder

import (
	"encoding/csv"
	"fmt"
	"strings"

	bkclient "github.com/moby/buildkit/client"
)

// ParseCacheSpec parses a BuildKit CSV cache specification
// (e.g. "type=registry,ref=ghcr.io/org/app:buildcache,mode=max")
// into a BuildKit CacheOptionsEntry.
func ParseCacheSpec(spec string) (bkclient.CacheOptionsEntry, error) {
	r := csv.NewReader(strings.NewReader(spec))
	fields, err := r.Read()
	if err != nil {
		return bkclient.CacheOptionsEntry{}, fmt.Errorf("parse cache spec %q: %w", spec, err)
	}

	entry := bkclient.CacheOptionsEntry{
		Attrs: make(map[string]string),
	}

	for _, field := range fields {
		k, v, ok := strings.Cut(field, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return bkclient.CacheOptionsEntry{}, fmt.Errorf("invalid cache spec attribute %q in %q", field, spec)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "type" {
			entry.Type = v
		} else {
			entry.Attrs[k] = v
		}
	}

	if entry.Type == "" {
		return bkclient.CacheOptionsEntry{}, fmt.Errorf("cache spec %q is missing required 'type' attribute", spec)
	}

	return entry, nil
}
