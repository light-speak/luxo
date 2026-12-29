package changes

import (
	"slices"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
)

func (r *Report) comparePermissionUnknowns(before, after *behavior.Graph) {
	var evidence []string
	for _, snapshot := range []struct {
		side  string
		graph *behavior.Graph
	}{
		{"baseline", before},
		{"target", after},
	} {
		for _, at := range snapshot.graph.PermissionUnknowns() {
			ref := r.record(snapshot.side, "source_location", at.File, "权限条件待核对", at.Line)
			if !slices.Contains(evidence, ref) {
				evidence = append(evidence, ref)
			}
		}
	}
	if len(evidence) != 0 {
		r.Unknowns = append(r.Unknowns, Unknown{
			"behavior-permission-unverified",
			"部分显式权限条件或令牌字段来源无法静态确认。凭证内容与权限结果仍需独立验收。",
			evidence,
		})
	}
}
