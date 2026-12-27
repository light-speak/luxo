package lsp

import (
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/internal/projectfiles"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// Document represents an open .luxo file with its analysis results.
type Document struct {
	URI     string
	Version int
	Content string
	File    *ast.File
	Result  *semantic.Result
	Tokens  []token.Token

	path                string
	contractRoot        string
	lexErrors           []lexer.Error
	parseErrors         []parser.Error
	analysisRevision    uint64
	contractDiagnostics []compilerdiag.Issue
}

type siblingSource struct {
	path         string
	content      string
	contractRoot string
}

type documentAnalysis struct {
	tokens      []token.Token
	lexErrors   []lexer.Error
	file        *ast.File
	parseErrors []parser.Error
}

// DocumentStore manages all open documents.
type DocumentStore struct {
	mu              sync.RWMutex
	docs            map[string]*Document
	revision        uint64
	analyzeMu       sync.Mutex
	debounceTimer   *time.Timer
	debounceMu      sync.Mutex
	siblingCache    []siblingSource
	unreadableRoots map[string]bool
	siblingDirty    bool // true when sibling cache needs refresh
	contractRefresh map[string]bool
	contracts       map[string]contractDiagnostics
	OnAnalyzed      func() // called after analyzeAll completes (for pushing diagnostics)
}

const analyzeDebounce = 100 * time.Millisecond

// NewDocumentStore creates a new document store.
func NewDocumentStore() *DocumentStore {
	return &DocumentStore{
		docs:            make(map[string]*Document),
		contractRefresh: make(map[string]bool),
		contracts:       make(map[string]contractDiagnostics),
	}
}

// Open adds or updates a document and triggers analysis.
func (s *DocumentStore) Open(uri string, version int, content string) *Document {
	s.mu.Lock()
	doc := newDocument(uri)
	doc.Version = version
	doc.Content = content

	s.docs[uri] = &doc
	s.revision++
	s.siblingDirty = true // new file opened, refresh sibling discovery
	s.refreshContract(doc.contractRoot)
	s.mu.Unlock()

	s.analyzeAll()
	return s.Get(uri)
}

// Update updates a document's content and re-analyzes with debounce.
// Rapid keystrokes only trigger one analysis after the last keystroke.
func (s *DocumentStore) Update(uri string, version int, content string) *Document {
	s.mu.Lock()
	var doc Document
	if previous := s.docs[uri]; previous != nil {
		if version <= previous.Version {
			s.mu.Unlock()
			return previous
		}
		doc = *previous
	} else {
		doc = newDocument(uri)
		s.siblingDirty = true
	}
	doc.Version = version
	doc.Content = content
	doc.analysisRevision = 0
	doc.contractDiagnostics = nil
	delete(s.contracts, doc.contractRoot)
	delete(s.contractRefresh, doc.contractRoot)
	// Keep stale File/Result/Tokens for completions — analyzeAll will overwrite
	s.docs[uri] = &doc
	s.revision++
	s.mu.Unlock()

	s.scheduleAnalysis()
	return s.Get(uri)
}

func newDocument(uri string) Document {
	path := URIToPath(uri)
	return Document{URI: uri, path: path, contractRoot: sourceContractRoot(path)}
}

func (d *Document) sourcePath() string {
	if d.path != "" {
		return d.path
	}
	return URIToPath(d.URI)
}

// scheduleAnalysis debounces analysis — resets the timer on each call.
func (s *DocumentStore) scheduleAnalysis() {
	s.debounceMu.Lock()
	defer s.debounceMu.Unlock()
	if s.debounceTimer != nil {
		s.debounceTimer.Stop()
	}
	s.debounceTimer = time.AfterFunc(analyzeDebounce, func() {
		s.analyzeAll()
	})
}

// Get returns a document by URI.
func (s *DocumentStore) Get(uri string) *Document {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.docs[uri]
}

// currentAnalysis returns only the immutable snapshot of the current store state.
func (s *DocumentStore) currentAnalysis(uri string) *Document {
	s.mu.RLock()
	defer s.mu.RUnlock()
	doc := s.docs[uri]
	if doc == nil || doc.analysisRevision == 0 || doc.analysisRevision != s.revision {
		return nil
	}
	return doc
}

// Close removes a document and re-analyzes remaining documents.
func (s *DocumentStore) Close(uri string) {
	s.mu.Lock()
	doc := s.docs[uri]
	delete(s.docs, uri)
	s.revision++
	s.siblingDirty = true
	if doc != nil {
		root := doc.contractRoot
		delete(s.contracts, root)
		delete(s.contractRefresh, root)
		if s.hasContractProject(root) {
			s.refreshContract(root)
		}
	}
	remaining := len(s.docs)
	if remaining == 0 {
		s.siblingCache = nil
		s.unreadableRoots = nil
	}
	s.mu.Unlock()
	if remaining > 0 {
		s.scheduleAnalysis()
	}
}

func (s *DocumentStore) saved(uri string) {
	s.mu.Lock()
	doc := s.docs[uri]
	if doc == nil || doc.contractRoot == "" {
		s.mu.Unlock()
		return
	}
	s.revision++
	s.siblingDirty = true
	s.refreshContract(doc.contractRoot)
	s.mu.Unlock()
	s.scheduleAnalysis()
}

func (s *DocumentStore) watchedFilesChanged(sourceChanged, policyChanged bool, roots, markers map[string]bool) {
	s.mu.Lock()
	rediscover := len(markers) > 0 && s.updateProjectRoots(markers, roots)
	changed := sourceChanged || policyChanged || rediscover
	for root := range roots {
		if s.hasContractProject(root) {
			s.refreshContract(root)
			changed = true
		}
	}
	if changed {
		s.revision++
		s.siblingDirty = s.siblingDirty || sourceChanged || rediscover
	}
	s.mu.Unlock()
	if changed {
		s.scheduleAnalysis()
	}
}

// Reassign existing snapshots and rediscover sources split off by older markers.
func (s *DocumentStore) updateProjectRoots(markers, roots map[string]bool) bool {
	rediscover := false
	for uri, doc := range s.docs {
		root := doc.contractRoot
		path := doc.sourcePath()
		if hasProjectMarkerAncestor(path, markers) {
			root = sourceContractRoot(path)
		}
		// A sibling on disk can move projects even if the open file stays
		// put. Discard its old symbols before the debounced analysis runs.
		if root == doc.contractRoot && !markerWithinProjectOrigin(root, markers) {
			continue
		}
		updated := *doc
		updated.contractRoot = root
		updated.Result = nil
		updated.analysisRevision = 0
		updated.contractDiagnostics = nil
		s.docs[uri] = &updated

		delete(s.contracts, doc.contractRoot)
		delete(s.contractRefresh, doc.contractRoot)
		roots[doc.contractRoot], roots[root] = true, true
		rediscover = true
	}
	return rediscover
}

func markerWithinProjectOrigin(root string, markers map[string]bool) bool {
	if root == "" {
		return false
	}
	// Only adjacent origin directories are disambiguated by markers.
	for marker := range markers {
		for filepath.Base(marker) == "origin" {
			marker = filepath.Dir(marker)
			if marker == root {
				return true
			}
		}
	}
	return false
}

func hasProjectMarkerAncestor(path string, markers map[string]bool) bool {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if markers[dir] {
			return true
		}
		if filepath.Dir(dir) == dir {
			return false
		}
	}
}

// analyzeAll runs analysis on all open documents together for cross-file resolution.
// Also discovers sibling .luxo files in the same origin/ directory.
func (s *DocumentStore) analyzeAll() {
	s.analyzeMu.Lock()
	defer s.analyzeMu.Unlock()

	s.mu.Lock()
	revision := s.revision
	docs := make([]*Document, 0, len(s.docs))
	for _, doc := range s.docs {
		docs = append(docs, doc)
	}
	// Refresh disk discovery only when the source files may have changed.
	if s.siblingDirty {
		s.siblingCache, s.unreadableRoots = s.discoverSiblingFiles(docs)
		s.siblingDirty = false
	}
	siblings, unreadableRoots := s.siblingCache, s.unreadableRoots
	var refresh map[string]bool
	if len(s.contractRefresh) != 0 {
		refresh = maps.Clone(s.contractRefresh)
	}
	s.mu.Unlock()

	// Only open files need editor tokens and diagnostics.
	results := make([]documentAnalysis, len(docs))
	files := make([]projectSource, 0, len(docs)+len(siblings))
	for i, doc := range docs {
		results[i] = parseDocument(doc.Content, doc.sourcePath())
		files = append(files, projectSource{file: results[i].file, contractRoot: doc.contractRoot})
	}
	for _, sibling := range siblings {
		analysis := parseDocument(sibling.content, sibling.path)
		files = append(files, projectSource{file: analysis.file, contractRoot: sibling.contractRoot})
	}

	// Phase 2: analyze each project independently with its own policy catalog.
	s.publishAnalysis(revision, docs, results, analyzeProjects(files), checkProjectContracts(refresh, unreadableRoots, docs, siblings))
}

// publishAnalysis keeps snapshots immutable and discards results for superseded input.
func (s *DocumentStore) publishAnalysis(revision uint64, docs []*Document, results []documentAnalysis, semantics map[*ast.File]*semantic.Result, contracts map[string]contractDiagnostics) {
	s.mu.Lock()
	if s.revision != revision {
		s.mu.Unlock()
		return
	}
	for root, diagnostics := range contracts {
		s.contracts[root] = diagnostics
		delete(s.contractRefresh, root)
	}
	for i, doc := range docs {
		analyzed := *doc
		analyzed.Tokens = results[i].tokens
		analyzed.lexErrors = results[i].lexErrors
		analyzed.File = results[i].file
		analyzed.parseErrors = results[i].parseErrors
		analyzed.Result = semantics[results[i].file]
		analyzed.analysisRevision = revision
		if contract := s.contracts[doc.contractRoot]; contract != nil {
			analyzed.contractDiagnostics = append([]compilerdiag.Issue(nil), contract[results[i].file.Name]...)
			analyzed.contractDiagnostics = append(analyzed.contractDiagnostics, contract[""]...)
		} else {
			analyzed.contractDiagnostics = nil
		}
		s.docs[doc.URI] = &analyzed
	}
	s.mu.Unlock()

	// notify server to push diagnostics
	if s.OnAnalyzed != nil {
		s.OnAnalyzed()
	}
}

func parseDocument(content, path string) documentAnalysis {
	l := lexer.New(content, path)
	tokens, lexErrors := l.Tokenize()
	p := parser.New(tokens)
	file, parseErrors := p.Parse(path)
	return documentAnalysis{tokens: tokens, lexErrors: lexErrors, file: file, parseErrors: parseErrors}
}

// discoverSiblingFiles finds .luxo files in the same origin/ directory
// that aren't already open. Reads them from disk.
func (s *DocumentStore) discoverSiblingFiles(openDocs []*Document) ([]siblingSource, map[string]bool) {
	// Find origin/ directories from open files
	originDirs := make(map[string]bool)
	openPaths := make(map[string]bool)
	for _, doc := range openDocs {
		p := doc.sourcePath()
		openPaths[p] = true
		if doc.contractRoot != "" {
			originDirs[projectOriginPath(doc.contractRoot, p)] = true
		}
	}

	var discovered []siblingSource
	unreadable := make(map[string]bool)
	for originDir := range originDirs {
		root := filepath.Dir(originDir)
		// Walk origin/ recursively for .luxo files
		filepath.WalkDir(originDir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				if contractDirectory(originDir, path) {
					unreadable[root] = true
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(path, ".luxo") {
				return nil
			}
			if openPaths[path] || sourceContractRoot(path) != root {
				return nil // already open or belongs to a nested project
			}
			content, err := os.ReadFile(path)
			if err != nil {
				if contractDirectory(originDir, filepath.Dir(path)) {
					unreadable[root] = true
				}
				return nil
			}
			discovered = append(discovered, siblingSource{path: path, content: string(content), contractRoot: root})
			return nil
		})
	}
	return discovered, unreadable
}

// A recursive editor scan can encounter unreadable directories and sources
// outside the compiler's flat and single-module inputs.
func contractDirectory(origin, dir string) bool {
	return dir == origin || filepath.Dir(dir) == origin &&
		(filepath.Base(dir) != "origin" || !projectfiles.HasMarker(origin, os.Lstat))
}

// Reuse the root selected at open or marker refresh. Reconstructing it on
// every save allocates a path per open document, even for shared roots.
func projectOriginPath(root, source string) string {
	const separator = string(filepath.Separator)
	const tail = separator + "origin"
	if rest, ok := strings.CutPrefix(source, root); ok && strings.HasPrefix(rest, tail+separator) {
		return source[:len(root)+len(tail)]
	}
	// Relative paths and filesystem roots may not include a separator here.
	return filepath.Join(root, "origin")
}

// Diagnostics returns compiler diagnostics in the editor's coordinate system.
func (d *Document) Diagnostics() []Diagnostic {
	return d.diagnostics(false)
}

func (d *Document) diagnostics(withFixData bool) []Diagnostic {
	var diagnostics []Diagnostic
	if count := len(d.lexErrors) + len(d.parseErrors) + len(d.contractDiagnostics); count != 0 {
		diagnostics = make([]Diagnostic, 0, count)
	}
	compilerdiag.VisitFile(d.Content, d.sourcePath(), d.Tokens, d.lexErrors, d.parseErrors, d.Result, func(issue compilerdiag.Issue) {
		diagnostics = append(diagnostics, d.editorDiagnostic(issue, withFixData))
	})
	for _, issue := range d.contractDiagnostics {
		diagnostics = append(diagnostics, d.editorDiagnostic(issue, false))
	}
	return diagnostics
}

func (d *Document) compilerIssues() []compilerdiag.Issue {
	return compilerdiag.ForFile(d.Content, d.sourcePath(), d.Tokens, d.lexErrors, d.parseErrors, d.Result)
}

// TokenAt returns the token at the given LSP position.
func (d *Document) TokenAt(pos Position) *token.Token {
	c, ok := cursorAt(d.Content, pos)
	if !ok {
		return nil
	}
	return d.tokenAtOffset(c.offset)
}

// WordAt returns the word at the given LSP position.
func (d *Document) WordAt(pos Position) string {
	c, _ := cursorAt(d.Content, pos)
	return c.word()
}

// CharAt returns the byte at the given position.
func (d *Document) CharAt(pos Position) byte {
	c, ok := cursorAt(d.Content, pos)
	if !ok || c.offset == len(d.Content) || d.Content[c.offset] == '\n' {
		return 0
	}
	return d.Content[c.offset]
}

// PrevChar returns the byte before the given position.
func (d *Document) PrevChar(pos Position) byte {
	c, _ := cursorAt(d.Content, pos)
	return c.previous()
}

// IsNamedArgLabel checks if the word at pos is a named argument label (followed by ':').
func (d *Document) IsNamedArgLabel(pos Position) bool {
	c, ok := cursorAt(d.Content, pos)
	return ok && strings.HasPrefix(strings.TrimLeft(c.source[c.end:], " \t"), ":")
}

// FindEnclosingCall returns the function name and model name of a CRUD call enclosing pos.
// Supports multi-line calls by scanning backward across lines.
func (d *Document) FindEnclosingCall(pos Position) (funcName string, modelName string) {
	cursor, ok := cursorAt(d.Content, pos)
	if !ok {
		return "", ""
	}
	lines := strings.Split(d.Content, "\n")
	parenDepth := 0
	lineIdx := pos.Line
	col := cursor.offset - (strings.LastIndexByte(d.Content[:cursor.offset], '\n') + 1) - 1

	for lineIdx >= 0 {
		line := lines[lineIdx]
		start := 0
		end := len(line) - 1
		if lineIdx == pos.Line {
			end = col
		}
		for i := end; i >= start; i-- {
			ch := line[i]
			if ch == ')' {
				parenDepth++
			} else if ch == '(' {
				if parenDepth == 0 {
					return d.extractCallInfo(lines, lineIdx, i)
				}
				parenDepth--
			}
		}
		lineIdx--
	}
	return "", ""
}

// extractCallInfo extracts function name before '(' and model name.
// Supports both function-style find(User, ...) and chain-style User.find(...).
func (d *Document) extractCallInfo(lines []string, lineIdx, parenCol int) (string, string) {
	line := lines[lineIdx]
	// function name before '('
	end := parenCol
	start := end - 1
	for start >= 0 && isIdentChar(line[start]) {
		start--
	}
	start++
	var funcName string
	if start < end {
		funcName = line[start:end]
	}

	// chain-style: check for Model.method( pattern — dot before funcName
	if start > 0 && line[start-1] == '.' {
		objEnd := start - 1
		objStart := objEnd - 1
		for objStart >= 0 && isIdentChar(line[objStart]) {
			objStart--
		}
		objStart++
		if objStart < objEnd {
			modelName := line[objStart:objEnd]
			return funcName, modelName
		}
	}

	// function-style: first arg after '(' — may be on same line or next
	argStr := line[parenCol+1:]
	argStr = strings.TrimLeft(argStr, " \t")
	if argStr == "" && lineIdx+1 < len(lines) {
		argStr = strings.TrimLeft(lines[lineIdx+1], " \t")
	}
	var modelName string
	for i := 0; i < len(argStr) && isIdentChar(argStr[i]); i++ {
		modelName = argStr[:i+1]
	}
	return funcName, modelName
}

// IsAfterAt checks if the word at pos is preceded by '@' (directive context).
func (d *Document) IsAfterAt(pos Position) bool {
	c, _ := cursorAt(d.Content, pos)
	return c.after('@')
}

// IsAfterDot checks if a dot precedes the current member.
func (d *Document) IsAfterDot(pos Position) bool {
	c, _ := cursorAt(d.Content, pos)
	return c.after('.')
}

// IsAfterItDot checks if the word at pos is preceded by "it." (model field access).
func (d *Document) IsAfterItDot(pos Position) bool {
	return d.ObjectBeforeDot(pos) == "it"
}

// ObjectBeforeDot returns the identifier before a regular or safe member access.
func (d *Document) ObjectBeforeDot(pos Position) string {
	c, _ := cursorAt(d.Content, pos)
	return c.receiver()
}

// FindEnclosingObjectType returns the type name of an enclosing object construction.
// For example, in `AuthResult { user: expr }`, if the cursor is on `user`,
// this returns "AuthResult". It scans backward to find the matching `{`,
// then extracts the uppercase identifier before it.
func (d *Document) FindEnclosingObjectType(pos Position) string {
	lines := strings.Split(d.Content, "\n")
	if pos.Line >= len(lines) {
		return ""
	}

	braceDepth := 0
	lineIdx := pos.Line
	col := pos.Character
	if col >= len(lines[lineIdx]) {
		col = len(lines[lineIdx]) - 1
	}

	for lineIdx >= 0 {
		line := lines[lineIdx]
		start := 0
		end := len(line) - 1
		if lineIdx == pos.Line {
			end = col
		}
		for i := end; i >= start; i-- {
			ch := line[i]
			if ch == '}' {
				braceDepth++
			} else if ch == '{' {
				if braceDepth == 0 {
					return d.extractTypeBeforeBrace(lines, lineIdx, i)
				}
				braceDepth--
			}
		}
		lineIdx--
	}
	return ""
}

// extractTypeBeforeBrace extracts the uppercase identifier immediately before '{' at the given position.
// Returns empty string if this is a declaration context (model/type/interface/etc.).
func (d *Document) extractTypeBeforeBrace(lines []string, lineIdx, braceCol int) string {
	line := lines[lineIdx]
	name := extractIdentBeforePos(line, braceCol)
	if len(name) == 0 || name[0] < 'A' || name[0] > 'Z' {
		return ""
	}
	if precedingWordIsDeclaration(line, braceCol, name) {
		return ""
	}
	return name
}

// extractIdentBeforePos finds the identifier ending just before pos (skipping spaces).
func extractIdentBeforePos(line string, pos int) string {
	end := pos - 1
	for end >= 0 && line[end] == ' ' {
		end--
	}
	if end < 0 {
		return ""
	}
	idEnd := end + 1
	idStart := end
	for idStart >= 0 && isIdentChar(line[idStart]) {
		idStart--
	}
	idStart++
	if idStart >= idEnd {
		return ""
	}
	return line[idStart:idEnd]
}

// precedingWordIsDeclaration checks if the word before the type name is a declaration keyword.
func precedingWordIsDeclaration(line string, braceCol int, typeName string) bool {
	// find where the type name starts
	nameStart := braceCol - 1
	for nameStart >= 0 && line[nameStart] == ' ' {
		nameStart--
	}
	nameStart = nameStart - len(typeName) + 1
	kwEnd := nameStart - 1
	for kwEnd >= 0 && line[kwEnd] == ' ' {
		kwEnd--
	}
	if kwEnd < 0 {
		return false
	}
	kwStart := kwEnd
	for kwStart >= 0 && isIdentChar(line[kwStart]) {
		kwStart--
	}
	kwStart++
	return isDeclarationKeyword(line[kwStart : kwEnd+1])
}

// isDeclarationKeyword returns true if the word is a Luxo declaration keyword
// that introduces a type definition (not an object construction).
func isDeclarationKeyword(word string) bool {
	switch word {
	case "model", "type", "interface", "enum", "sealed", "error", "event", "extend", "middleware":
		return true
	}
	return false
}

// IsInsideMyLoadCall checks if the cursor position is inside a my.load(...) call.
// Returns true if the enclosing call is "load" and the identifier before "load(" is "my.".
func (d *Document) IsInsideMyLoadCall(pos Position) bool {
	lines := strings.Split(d.Content, "\n")
	if pos.Line >= len(lines) {
		return false
	}

	// find the enclosing '(' by scanning backward
	parenDepth := 0
	lineIdx := pos.Line
	col := pos.Character
	if col >= len(lines[lineIdx]) {
		col = len(lines[lineIdx]) - 1
	}

	for lineIdx >= 0 {
		line := lines[lineIdx]
		start := 0
		end := len(line) - 1
		if lineIdx == pos.Line {
			end = col
		}
		for i := end; i >= start; i-- {
			ch := line[i]
			if ch == ')' {
				parenDepth++
			} else if ch == '(' {
				if parenDepth == 0 {
					// found the opening paren — check if preceded by "my.load"
					return isMyLoadBefore(line, i)
				}
				parenDepth--
			}
		}
		lineIdx--
	}
	return false
}

// isMyLoadBefore checks if the text before parenCol is "my.load".
func isMyLoadBefore(line string, parenCol int) bool {
	// extract identifier before '('
	end := parenCol
	start := end - 1
	for start >= 0 && isIdentChar(line[start]) {
		start--
	}
	start++
	if start >= end {
		return false
	}
	funcName := line[start:end]
	if funcName != "load" {
		return false
	}
	// check for "my." before "load"
	dotPos := start - 1
	if dotPos < 0 || line[dotPos] != '.' {
		return false
	}
	objEnd := dotPos
	objStart := objEnd - 1
	for objStart >= 0 && isIdentChar(line[objStart]) {
		objStart--
	}
	objStart++
	if objStart >= objEnd {
		return false
	}
	return line[objStart:objEnd] == "my"
}

// IsInsideScopeDirective checks if the cursor is inside @scope(...) arguments.
// Returns true when pos is between the '(' and ')' of @scope(...).
func (d *Document) IsInsideScopeDirective(pos Position) bool {
	lines := strings.Split(d.Content, "\n")
	if pos.Line >= len(lines) {
		return false
	}

	// scan backward from cursor to find enclosing '('
	// LSP cursor position is *before* the character at that index,
	// so we scan from col-1 to avoid including the character at cursor.
	parenDepth := 0
	lineIdx := pos.Line
	col := pos.Character - 1
	if col >= len(lines[lineIdx]) {
		col = len(lines[lineIdx]) - 1
	}

	for lineIdx >= 0 {
		line := lines[lineIdx]
		start := 0
		end := len(line) - 1
		if lineIdx == pos.Line {
			end = col
		}
		for i := end; i >= start; i-- {
			ch := line[i]
			if ch == ')' {
				parenDepth++
			} else if ch == '(' {
				if parenDepth == 0 {
					return isScopeDirectiveBefore(line, i)
				}
				parenDepth--
			}
		}
		lineIdx--
	}
	return false
}

// isScopeDirectiveBefore checks if "@scope" appears immediately before the '(' at parenCol.
func isScopeDirectiveBefore(line string, parenCol int) bool {
	// extract identifier before '('
	end := parenCol
	start := end - 1
	for start >= 0 && isIdentChar(line[start]) {
		start--
	}
	start++
	if start >= end {
		return false
	}
	name := line[start:end]
	if name != "scope" {
		return false
	}
	// check for '@' before "scope"
	atPos := start - 1
	return atPos >= 0 && line[atPos] == '@'
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func tokenPosToRange(p token.Position, length int) Range {
	line := p.Line - 1
	col := p.Col - 1
	if line < 0 {
		line = 0
	}
	if col < 0 {
		col = 0
	}
	if length < 1 {
		length = 1
	}
	return Range{
		Start: Position{Line: line, Character: col},
		End:   Position{Line: line, Character: col + length},
	}
}

// URIToPath converts a file:// URI to a filesystem path.
func URIToPath(uri string) string {
	stripped, ok := strings.CutPrefix(uri, "file://")
	if !ok {
		return uri
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return stripped
	}
	return localFilePath(parsed.Host, parsed.Path)
}

// PathToURI converts a filesystem path to a file:// URI.
func PathToURI(path string) string {
	host, path := fileURIPath(path)
	if strings.HasPrefix(path, "/") {
		file := url.URL{Scheme: "file", Host: host, Path: path}
		return file.String()
	}
	return path
}
