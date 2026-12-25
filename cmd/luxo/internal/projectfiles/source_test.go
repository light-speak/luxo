package projectfiles

import "testing"

func TestSourcePaths(t *testing.T) {
	for _, test := range []struct {
		path   string
		source bool
	}{
		{"origin/shop.luxo", true},
		{"origin/shop/count.luxo", true},
		{"origin/shop/.count.luxo", true},
		{"origin/.private/count.luxo", false},
		{"origin/shop/deeper/count.luxo", false},
		{"origin/shop/count.luxo.bak", false},
		{"other/count.luxo", false},
	} {
		if got := IsSource(test.path); got != test.source {
			t.Errorf("IsSource(%q) = %v, want %v", test.path, got, test.source)
		}
	}
}
