package compilerdiag

import (
	"cmp"
	"slices"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

type contractAnchor struct {
	pos    token.Position
	name   string
	prefix token.Type
}

type contractLocations struct {
	anchors map[contractSubject]contractAnchor
	origins map[string]string
	sources map[string]string
	tokens  map[string][]token.Token
}

func newContractLocations(files []*ast.File, origins, sources map[string]string, catalog wire.Catalog) contractLocations {
	locations := contractLocations{
		anchors: make(map[contractSubject]contractAnchor), origins: origins, sources: sources,
		tokens: make(map[string][]token.Token),
	}
	for _, file := range files {
		locations.addMethods(file)
		locations.addTypes(file)
		locations.addExtensions(file, catalog)
	}
	return locations
}

func (l *contractLocations) addMethods(file *ast.File) {
	for _, declaration := range file.APIs {
		subject := contractSubject{kind: "api", name: declaration.Name}
		l.add(subject, contractAnchor{declaration.Pos, declaration.Name, token.Api})
		l.addParams(subject, declaration.Params)
	}
	for _, function := range file.Functions {
		if slices.ContainsFunc(function.Directives, func(directive *ast.Directive) bool {
			return directive.Name == "service"
		}) {
			subject := contractSubject{kind: "api", name: "svc:" + function.Name}
			l.add(subject, contractAnchor{function.Pos, function.Name, token.Fn})
			l.addParams(subject, function.Params)
		}
	}
}

func (l *contractLocations) addTypes(file *ast.File) {
	for _, model := range file.Models {
		subject := contractSubject{kind: "model", name: model.Name}
		l.add(subject, contractAnchor{model.Pos, model.Name, token.Model})
		for _, field := range model.Fields {
			l.addField(subject, field)
		}
	}
	for _, declaration := range file.Types {
		subject := contractSubject{kind: "type", name: declaration.Name}
		l.add(subject, contractAnchor{declaration.Pos, declaration.Name, token.KwType})
		for _, field := range declaration.Fields {
			l.addField(subject, field)
		}
	}
	for _, enum := range file.Enums {
		l.add(contractSubject{kind: "enum", name: enum.Name}, contractAnchor{enum.Pos, enum.Name, token.Enum})
	}
	for _, declaration := range file.Sealeds {
		l.add(contractSubject{kind: "type", name: declaration.Name}, contractAnchor{declaration.Pos, declaration.Name, token.Sealed})
		for _, variant := range declaration.Variants {
			l.addParams(contractSubject{kind: "type", name: declaration.Name + "." + variant.Name}, variant.Fields)
		}
	}
	for _, event := range file.Events {
		subject := contractSubject{kind: "event", name: event.Name}
		l.add(subject, contractAnchor{event.Pos, event.Name, token.Event})
		l.addParams(subject, event.Params)
	}
}

func (l *contractLocations) addExtensions(file *ast.File, catalog wire.Catalog) {
	if len(file.Extends) == 0 {
		return
	}
	module := semantic.FileToModule(file.Name).Name
	for _, extension := range file.Extends {
		if model := catalog.Models[extension.Name]; model != nil {
			for _, field := range extension.Fields {
				if model.Fields[field.Name].Source() == module {
					l.addField(contractSubject{kind: "model", name: extension.Name}, field)
				}
			}
		}
	}
}

func (l *contractLocations) addParams(subject contractSubject, params []*ast.ParamDecl) {
	for _, parameter := range params {
		prefix := token.Illegal
		if parameter.Spread {
			prefix = token.DotDotDot
		}
		subject.member = parameter.Name
		l.add(subject, contractAnchor{parameter.Pos, parameter.Name, prefix})
	}
}

func (l *contractLocations) addField(subject contractSubject, field *ast.FieldDecl) {
	prefix := token.Illegal
	if field.Computed != nil {
		prefix = token.Val
	}
	subject.member = field.Name
	l.add(subject, contractAnchor{field.Pos, field.Name, prefix})
}

func (l *contractLocations) add(subject contractSubject, anchor contractAnchor) {
	if previous, exists := l.anchors[subject]; exists && previous != anchor {
		// Multiple distinct source declarations are insufficient evidence.
		anchor = contractAnchor{}
	}
	l.anchors[subject] = anchor
}

func (l *contractLocations) find(subject contractSubject) (string, Range) {
	if subject.kind == "type" {
		if origin := l.origins[subject.name]; origin != "" {
			subject.name = origin
		}
	}
	anchor := l.anchors[subject]
	file := anchor.pos.File
	source, ok := l.sources[file]
	if file == "" || !ok {
		return "", Range{}
	}
	tokens, scanned := l.tokens[file]
	if !scanned {
		tokens, _ = lexer.New(source, file).Tokenize()
		l.tokens[file] = tokens
	}
	pos, found := contractNameToken(anchor, tokens)
	if !found {
		return "", Range{}
	}
	return file, Span(source, pos, len(anchor.name))
}

func contractNameToken(anchor contractAnchor, tokens []token.Token) (token.Position, bool) {
	index, found := slices.BinarySearchFunc(tokens, anchor.pos.Offset, func(t token.Token, offset int) int {
		return cmp.Compare(t.Pos.Offset, offset)
	})
	if !found || tokens[index].Pos != anchor.pos {
		return token.Position{}, false
	}
	if anchor.prefix != token.Illegal {
		if tokens[index].Type != anchor.prefix {
			return token.Position{}, false
		}
		index++
		for index < len(tokens) && tokens[index].Type == token.Comment {
			index++
		}
	}
	if index < len(tokens) {
		name := tokens[index]
		if name.Val == anchor.name && (name.Type == token.Ident || token.IsKeyword(name.Type)) {
			return name.Pos, true
		}
	}
	return token.Position{}, false
}
