package builder

import (
	"reflect"
	"testing"
)

func TestNewTagData(t *testing.T) {
	tests := []struct {
		name      string
		revision  string
		wantShort string
		wantBr    string
	}{
		{
			name:      "flux git revision",
			revision:  "main@sha1:0123456789abcdef0123456789abcdef01234567",
			wantShort: "0123456789ab",
			wantBr:    "main",
		},
		{
			name:      "branch with slash",
			revision:  "feature/new-ui@sha1:abcdef1234567890",
			wantShort: "abcdef123456",
			wantBr:    "feature-new-ui",
		},
		{
			name:      "oci sha256 revision",
			revision:  "sha256:deadbeefcafebabe123456",
			wantShort: "deadbeefcafe",
			wantBr:    "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NewTagData(tc.revision, "demo", "default")
			if got.ShortRevision != tc.wantShort {
				t.Errorf("ShortRevision = %q, want %q", got.ShortRevision, tc.wantShort)
			}
			if got.Branch != tc.wantBr {
				t.Errorf("Branch = %q, want %q", got.Branch, tc.wantBr)
			}
		})
	}
}

func TestRenderTags(t *testing.T) {
	data := NewTagData("main@sha1:0123456789abcdef0123", "demo", "flux-system")

	got, err := RenderTags(nil, data)
	if err != nil {
		t.Fatalf("RenderTags default failed: %v", err)
	}
	if !reflect.DeepEqual(got, []string{"0123456789ab"}) {
		t.Fatalf("default tags = %v, want [0123456789ab]", got)
	}

	got, err = RenderTags([]string{"{{ .Branch }}-{{ .ShortRevision }}", "latest", "latest"}, data)
	if err != nil {
		t.Fatalf("RenderTags custom failed: %v", err)
	}
	want := []string{"main-0123456789ab", "latest"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("custom tags = %v, want %v", got, want)
	}

	if _, err := RenderTags([]string{"invalid tag with spaces"}, data); err == nil {
		t.Fatal("expected invalid OCI tag error, got nil")
	}
}

func TestParseCacheSpec(t *testing.T) {
	entry, err := ParseCacheSpec("type=registry,ref=ghcr.io/org/app:buildcache,mode=max")
	if err != nil {
		t.Fatalf("ParseCacheSpec failed: %v", err)
	}
	if entry.Type != "registry" {
		t.Fatalf("Type = %q, want registry", entry.Type)
	}
	if entry.Attrs["ref"] != "ghcr.io/org/app:buildcache" || entry.Attrs["mode"] != "max" {
		t.Fatalf("unexpected attrs: %+v", entry.Attrs)
	}

	if _, err := ParseCacheSpec("ref=ghcr.io/org/app:cache"); err == nil {
		t.Fatal("expected error for missing type")
	}
}
