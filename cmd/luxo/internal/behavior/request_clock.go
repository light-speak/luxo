package behavior

import (
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
)

func (w *walker) requestPolicyClock(d *ast.Directive, policy int) {
	var clock string
	switch d.Name {
	case "auth", "withAuth":
		clock = "bearer token expiry"
	case "rateLimit":
		clock = "rate limit window"
	case "cache":
		if w.result.CachePolicies[d].Mode == cachepolicy.TTL {
			clock = "cache TTL"
		}
	}
	if clock == "" {
		return
	}
	outer := w.within
	w.within = policy + 1
	w.step("clock", "", clock, d.Pos)
	w.within = outer
}

func (w *walker) tokenCallClock(call *ast.CallExpr) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		return
	}
	switch member.Field {
	case "createToken", "createRefreshToken", "refreshToken":
		model := w.models[member.Object.GetTypeTag()]
		if model != nil && !member.Object.IsListType() && directive(model.Directives, "withAuth") != nil {
			w.step("clock", "", member.Field, member.Pos)
		}
	}
}
