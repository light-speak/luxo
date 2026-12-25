// Package compilerdiag translates compiler results into source diagnostics.
// Frontends share the same locations, advice and safe replacements.
package compilerdiag

// Position uses zero-based UTF-16 coordinates, as in the Language Server Protocol.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range starts at Start and excludes End. A missing file denotes a project issue.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Edit replaces only the diagnostic's source range. A suggestion is never an edit.
type Edit struct {
	Title   string `json:"title"`
	NewText string `json:"newText"`
}

// ContractChange names wire entry points, not observed callers of those entries.
type ContractChange struct {
	Baseline   string   `json:"baseline,omitempty"`
	Path       string   `json:"path"`
	Before     string   `json:"before"`
	After      string   `json:"after"`
	Affected   []string `json:"affected,omitempty"`
	Incomplete bool     `json:"incomplete,omitempty"`
}

type Issue struct {
	Code       string          `json:"code"`
	Severity   string          `json:"severity"`
	Source     string          `json:"source"`
	File       string          `json:"file,omitempty"`
	Range      Range           `json:"range"`
	Message    string          `json:"message"`
	Suggestion string          `json:"suggestion,omitempty"`
	Fix        *Edit           `json:"fix,omitempty"`
	Change     *ContractChange `json:"change,omitempty"`
}
