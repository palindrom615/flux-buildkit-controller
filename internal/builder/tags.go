package builder

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

// TagData exposes Flux artifact metadata to spec.tags Go templates.
type TagData struct {
	// Revision is the raw Flux artifact revision (e.g. "main@sha1:0123456789abcdef...").
	Revision string
	// ShortRevision is a short OCI-safe revision identifier (e.g. 12-char commit SHA).
	ShortRevision string
	// Branch is the ref prefix before "@" if present, sanitized for OCI tags.
	Branch string
	// Name is the ImageBuild metadata.name.
	Name string
	// Namespace is the ImageBuild metadata.namespace.
	Namespace string
}

var (
	invalidTagChars = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
	validOCITag     = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$`)
)

// NewTagData parses a Flux artifact revision string into TagData.
func NewTagData(revision, name, namespace string) TagData {
	branch := ""
	hash := revision

	if idx := strings.Index(revision, "@"); idx >= 0 {
		branch = sanitizeTag(revision[:idx])
		hash = revision[idx+1:]
	}
	if idx := strings.Index(hash, ":"); idx >= 0 {
		hash = hash[idx+1:]
	}

	shortRev := sanitizeTag(hash)
	if len(shortRev) > 12 {
		shortRev = shortRev[:12]
	}

	return TagData{
		Revision:      revision,
		ShortRevision: shortRev,
		Branch:        branch,
		Name:          name,
		Namespace:     namespace,
	}
}

// RenderTags renders spec.tags templates into deduplicated, validated OCI tags.
// When templates is empty, it defaults to ["{{ .ShortRevision }}"].
func RenderTags(templates []string, data TagData) ([]string, error) {
	if len(templates) == 0 {
		templates = []string{"{{ .ShortRevision }}"}
	}

	seen := make(map[string]struct{}, len(templates))
	result := make([]string, 0, len(templates))

	for _, raw := range templates {
		tmpl, err := template.New("tag").Option("missingkey=error").Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("parse tag template %q: %w", raw, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return nil, fmt.Errorf("render tag template %q: %w", raw, err)
		}
		tag := strings.TrimSpace(buf.String())
		if !validOCITag.MatchString(tag) {
			return nil, fmt.Errorf("rendered tag %q (from %q) is not a valid OCI tag", tag, raw)
		}
		if _, exists := seen[tag]; exists {
			continue
		}
		seen[tag] = struct{}{}
		result = append(result, tag)
	}

	return result, nil
}

func sanitizeTag(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "/", "-")
	s = invalidTagChars.ReplaceAllString(s, "-")
	s = strings.TrimLeft(s, ".-")
	if len(s) > 128 {
		s = s[:128]
	}
	return s
}
