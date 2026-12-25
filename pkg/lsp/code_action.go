package lsp

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/compilerdiag"
)

const quickFixKind = "quickfix"

type diagnosticStamp struct {
	URI      string `json:"uri"`
	Revision uint64 `json:"revision"`
}

func (c ClientCapabilities) supportsQuickFixes() bool {
	kinds := c.TextDocument.CodeAction.CodeActionLiteralSupport.CodeActionKind.ValueSet
	return c.Workspace.WorkspaceEdit.DocumentChanges && c.TextDocument.PublishDiagnostics.DataSupport && (slices.Contains(kinds, quickFixKind) || slices.Contains(kinds, ""))
}

func (d *Document) editorDiagnostic(issue compilerdiag.Issue, withFixData bool) Diagnostic {
	diagnostic := Diagnostic{
		Range: Range{
			Start: Position(issue.Range.Start),
			End:   Position(issue.Range.End),
		},
		Code: issue.Code, Source: issue.Source, Message: issue.Message, Severity: 1,
	}
	if issue.Severity == "warning" {
		diagnostic.Severity = 2
	}
	if issue.Suggestion != "" {
		diagnostic.Message += " (" + issue.Suggestion + ")"
	}
	if withFixData && issue.Fix != nil && d.analysisRevision != 0 {
		diagnostic.Data, _ = json.Marshal(diagnosticStamp{URI: d.URI, Revision: d.analysisRevision})
	}
	if change := issue.Change; change != nil {
		diagnostic.Data, _ = json.Marshal(change)
		if len(change.Affected) != 0 {
			diagnostic.Message += "\nAffected wire methods: " + strings.Join(change.Affected, ", ")
		}
		if change.Incomplete {
			diagnostic.Message += "\nImpact could not be fully determined."
		}
	}
	return diagnostic
}

func (s *Server) handleCodeAction(req *Request) error {
	var params CodeActionParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.transport.SendError(req.ID, -32602, "invalid code action parameters")
	}
	actions := []CodeAction{}
	if only := params.Context.Only; s.codeActions.Load() && (len(only) == 0 || slices.Contains(only, quickFixKind) || slices.Contains(only, "")) {
		if doc := s.docs.currentAnalysis(params.TextDocument.URI); doc != nil {
			actions = doc.quickFixes(params)
		}
	}
	return s.transport.SendResponse(req.ID, actions)
}

func (d *Document) quickFixes(params CodeActionParams) []CodeAction {
	actions := []CodeAction{}
	for _, issue := range d.compilerIssues() {
		if issue.Fix == nil {
			continue
		}
		diagnostic := d.editorDiagnostic(issue, true)
		if !selectionMatchesDiagnostic(params.Range, diagnostic.Range) || !d.hasMatchingDiagnostic(diagnostic, params.Context.Diagnostics) {
			continue
		}
		actions = append(actions, CodeAction{
			Title: issue.Fix.Title, Kind: quickFixKind, Diagnostics: []Diagnostic{diagnostic},
			Data: CodeActionData{LuxoQuickFix: true, URI: d.URI, Version: d.Version},
			Edit: WorkspaceEdit{DocumentChanges: []TextDocumentEdit{{
				TextDocument: VersionedTextDocID{URI: d.URI, Version: d.Version},
				Edits:        []TextEdit{{Range: diagnostic.Range, NewText: issue.Fix.NewText}},
			}}},
		})
	}
	return actions
}

// Client data identifies an already published diagnostic, never its edit.
func (d *Document) hasMatchingDiagnostic(current Diagnostic, candidates []CodeActionDiagnostic) bool {
	for _, candidate := range candidates {
		if candidate.Range != current.Range || candidate.Source != current.Source || candidate.Message != current.Message {
			continue
		}
		var code string
		if json.Unmarshal(candidate.Code, &code) != nil || code != current.Code {
			continue
		}
		var stamp diagnosticStamp
		if json.Unmarshal(candidate.Data, &stamp) == nil && stamp.URI == d.URI && stamp.Revision == d.analysisRevision {
			return true
		}
	}
	return false
}

func selectionMatchesDiagnostic(selection, diagnostic Range) bool {
	if !positionBeforeOrEqual(selection.Start, selection.End) {
		return false
	}
	if selection.Start == selection.End {
		return positionBeforeOrEqual(diagnostic.Start, selection.Start) && positionBeforeOrEqual(selection.Start, diagnostic.End)
	}
	return selection.Start != diagnostic.End && selection.End != diagnostic.Start &&
		positionBeforeOrEqual(selection.Start, diagnostic.End) && positionBeforeOrEqual(diagnostic.Start, selection.End)
}

func positionBeforeOrEqual(a, b Position) bool {
	return a.Line < b.Line || a.Line == b.Line && a.Character <= b.Character
}
