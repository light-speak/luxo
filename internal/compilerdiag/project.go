package compilerdiag

import (
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

// CheckContracts compiles once for both baselines. It verifies generated
// numbering against a protected lock even when the local lock is missing.
func CheckContracts(result *semantic.Result, sources map[string]string, local, protected *lockfile.LockFile) ([]Issue, error) {
	view, current, err := compileContract(result, local)
	if err != nil {
		return nil, err
	}
	if protected != nil {
		if err := protected.Validate(); err != nil {
			return nil, err
		}
	}
	var issues []Issue
	compare := func(baseline *lockfile.LockFile, name string) {
		for _, issue := range compareContract(result, view, sources, baseline, current) {
			issue.Change.Baseline = name
			issues = append(issues, issue)
		}
	}
	if local != nil {
		compare(local, "local")
	}
	if protected != nil && protected != local {
		compare(protected, "protected")
		// Generation starts with an empty numbering space when the local
		// lock is absent. Check it against the same protected history.
		numbering := local
		if numbering == nil {
			numbering = lockfile.New()
		}
		snapshot := *numbering
		if err := snapshot.UpdateAgainst(current, protected); err != nil {
			issues = append(issues, Issue{Code: "contract.numbering", Severity: "error", Source: contractSource, Message: err.Error()})
		}
	}
	return issues, nil
}
