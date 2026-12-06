package connectposts

import (
	"slices"
	"testing"
)

func TestReadMaskResolvesPostAndUserFields(t *testing.T) {
	cases := []struct {
		name       string
		paths      []string
		fields     []string
		id, nameOK bool
	}{
		{"narrow", []string{"user.name", "title", "id", "user.name"}, []string{"id", "title", "user"}, false, true},
		{"wide", []string{"views", "content", "summary", "id", "published", "user.name", "title"},
			[]string{"id", "title", "content", "summary", "published", "views", "user"}, false, true},
		{"user", []string{"user.name", "user"}, []string{"user"}, true, true},
		{"user-id", []string{"user.id"}, []string{"user"}, true, false},
		{"omitted", nil, []string{"id", "title", "slug", "content", "summary", "published", "views", "user"}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseReadMask(tc.paths)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.postFields(), tc.fields) || got.userID != tc.id || got.userName != tc.nameOK {
				t.Fatalf("unexpected projection %#v, fields %v", got, got.postFields())
			}
		})
	}
}

func TestReadMaskRejectsUnsupportedPaths(t *testing.T) {
	for _, path := range []string{"", "user.", "user.password", "id.inner", "summary.value", "deleted_at", " title"} {
		t.Run(path, func(t *testing.T) {
			if _, err := parseReadMask([]string{"id", path}); err == nil {
				t.Fatalf("accepted unsupported path %q", path)
			}
		})
	}
}
