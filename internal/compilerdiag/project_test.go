package compilerdiag

import (
	"bytes"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lockfile"
)

func TestCheckContractsAndLineage(t *testing.T) {
	old := map[string]string{contractShop: "api listOrders(limit: Int = 20): Int { return limit }"}
	current := map[string]string{contractShop: "api listOrders(limit: Int): Int { return limit }"}
	protected, local := contractBaseline(t, old), contractBaseline(t, current)
	original, err := local.Encode()
	if err != nil {
		t.Fatal(err)
	}
	result := contractAnalysis(t, current)
	issues, err := CheckContracts(result, current, local, protected)
	if err != nil || len(issues) != 1 || issues[0].Change.Baseline != "protected" || issues[0].Code != "contract.default_changed" {
		t.Fatal(issues, err)
	}
	issues, err = CheckContracts(result, current, protected, nil)
	if err != nil || len(issues) != 1 || issues[0].Change.Baseline != "local" {
		t.Fatal(issues, err)
	}
	if issues, err = CheckContracts(result, current, local, local); err != nil || len(issues) != 0 {
		t.Fatal(issues, err)
	}
	conflict := contractBaseline(t, map[string]string{contractShop: "api another(): Int { return 1 }"})
	issues, err = CheckContracts(result, current, local, conflict)
	if err != nil || len(issues) < 2 || issues[len(issues)-1].Code != "contract.numbering" || !strings.Contains(issues[len(issues)-1].Message, "apis.") {
		t.Fatal(issues, err)
	}
	if encoded, err := local.Encode(); err != nil || !bytes.Equal(original, encoded) {
		t.Fatal("check mutated the input")
	}
	protected.Version = 2
	if _, err := CheckContracts(result, current, local, protected); err == nil {
		t.Fatal("invalid protected lock accepted")
	}
	if _, err := CheckContracts(result, current, protected, nil); err == nil {
		t.Fatal("invalid local lock accepted")
	}
}

func TestCheckContractsWithoutLocalLock(t *testing.T) {
	protected := contractBaseline(t, map[string]string{contractShop: "api listOrders(limit: Int = 20): Int { return limit }"})
	current := map[string]string{contractShop: "api listOrders(limit: Int): Int { return limit }"}
	result := contractAnalysis(t, current)
	issues, err := CheckContracts(result, current, nil, protected)
	if err != nil || len(issues) != 2 || issues[0].Code != "contract.default_changed" ||
		issues[0].Change.Baseline != "protected" || issues[1].Code != "contract.numbering" {
		t.Fatal(issues, err)
	}
	if issues, err = CheckContracts(result, current, nil, lockfile.New()); err != nil || len(issues) != 0 {
		t.Fatal(issues, err)
	}
	if issues, err = CheckContracts(result, current, nil, nil); err != nil || len(issues) != 0 {
		t.Fatal(issues, err)
	}
}

func TestLexicalFixWithChangedDocument(t *testing.T) {
	text := "api lookup(id： Int): Int { return id }"
	source := strings.Replace(text, "：", ":", 1)
	tokens, errs := lexer.New(text, samplePath).Tokenize()
	issues := ForFile(source, samplePath, tokens, errs, nil, nil)
	if len(issues) != 1 || issues[0].Fix != nil {
		t.Fatal("stale fix offered")
	}
}

func BenchmarkCheckContracts(b *testing.B) {
	const source = "api listOrders(limit: Int = 20): Int { return limit }"
	sources := map[string]string{contractShop: source}
	result := contractAnalysis(b, sources)
	local, base := contractBaseline(b, sources), contractBaseline(b, sources)
	for _, tc := range []struct {
		name             string
		local, protected *lockfile.LockFile
		want             string
	}{
		{"local", local, nil, ""},
		{"protected", local, base, ""},
		{"initial", nil, lockfile.New(), ""},
		{"missing-local", nil, base, "contract.numbering"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				issues, err := CheckContracts(result, sources, tc.local, tc.protected)
				if err != nil {
					b.Fatal(err)
				}
				if tc.want == "" && len(issues) != 0 || tc.want != "" && (len(issues) != 1 || issues[0].Code != tc.want) {
					b.Fatalf("unexpected numbering diagnostics: %+v", issues)
				}
			}
		})
	}
}
