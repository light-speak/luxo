package behavior

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"unicode"
)

// Contract points to the one existing requirement and its test names. No
// file is opened, no expression is evaluated and no test command is run.
type Contract struct {
	ID       string   `json:"id"`
	Source   string   `json:"source"`
	Subjects []string `json:"subjects"`
	Tests    []string `json:"tests,omitempty"`
}

type links struct {
	Version   int        `json:"version"`
	Contracts []Contract `json:"contracts"`
}

func validName(name string) bool {
	return name != "" && len(name) <= 256 && strings.IndexFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_.-", r)
	}) < 0
}

func validSource(source string) bool {
	file, anchor, found := strings.Cut(source, "#")
	return file != "." && fs.ValidPath(file) && !strings.ContainsAny(file, ":\\?#") &&
		strings.IndexFunc(file, unicode.IsControl) < 0 && strings.TrimSpace(file) == file &&
		(!found || validName(anchor))
}

func unique(items []string, check func(string) bool) bool {
	slices.Sort(items)
	for i, s := range items {
		if !check(s) || i > 0 && s == items[i-1] {
			return false
		}
	}
	return true
}

func (g *Graph) Bind(raw []byte) error {
	g.contracts = nil
	if raw == nil {
		return nil
	}
	var doc links
	if json.Unmarshal(raw, &doc, json.RejectUnknownMembers(true)) != nil || doc.Version != 1 || doc.Contracts == nil {
		return errors.New("invalid luxo.contracts.json, expected version 1 / 约定引用文件格式无效")
	}
	slices.SortFunc(doc.Contracts, func(a, b Contract) int { return cmp.Compare(a.ID, b.ID) })
	for i, c := range doc.Contracts {
		if !validName(c.ID) || i > 0 && doc.Contracts[i-1].ID == c.ID || !validSource(c.Source) || !unique(c.Tests, validName) {
			return errors.New("invalid or duplicate contract, source or test reference / 约定、出处或用例引用无效或重复")
		}
		if len(c.Subjects) == 0 || !unique(c.Subjects, func(id string) bool { return g.nodes[id] != nil }) {
			return errors.New("contract subjects must be distinct, fully qualified behavior IDs / 请绑定不重复且存在的完整行为标识")
		}
	}
	g.contracts = doc.Contracts
	return nil
}

func (g *Graph) Contracts() []Contract { return g.contracts }

func (g *Graph) matchContracts(reached map[string][]string) []Contract {
	var matches []Contract
	for _, c := range g.contracts {
		if slices.ContainsFunc(c.Subjects, func(id string) bool { return reached[id] != nil }) {
			matches = append(matches, c)
		}
	}
	return matches
}
