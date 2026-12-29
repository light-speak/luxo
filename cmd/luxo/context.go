package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
	"github.com/spf13/cobra"
)

func newContextCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "context [module/][name[.field]]",
		Short: "Look up declarations, fields and affected methods (JSON) / 按名称查声明、字段和受影响的方法",
		Long: `Run at the project root. List modules, inspect a declaration or trace a field.
Source sites may be conditional. Wire exposure does not imply a runtime read.
A field lookup compares the current source to the local v3 lock when available.
Use --behavior to trace static behavior in the worktree or a selected local snapshot.
在项目根目录查询模块、声明、模型字段或 API 参数。
直接引用可能受条件限制，协议中可达的字段也可能未被实际读取。
字段查询默认对照现有 v3 锁，可指定另一份基线。使用 --behavior 查询当前目录或指定快照的行为链路。`,
		Example: `  luxo context
  luxo context shop
  luxo context listOrders
  luxo context shop/Order.status
  luxo context listOrders.limit --base-lock release.lock
  luxo context shop/Order.status --behavior
  luxo context shop/listOrders --behavior --from release-tag`,
		Args: cobra.MaximumNArgs(1),
		RunE: runContext,
	}
	cmd.Flags().String("base-lock", "", "Use a specific v3 lock for field history / 选择字段对照的 v3 基线")
	cmd.Flags().Bool("behavior", false, "Trace source behavior and storage / 查询行为链路和字段存储")
	cmd.Flags().String("from", "", "Read behavior from a local Git revision / 查询指定本地 Git 修订")
	cmd.Flags().String("base-dir", "", "Read behavior from a saved project directory / 查询已保存的项目目录")
	return cmd
}

type sourceReport struct {
	Field        *fieldReport        `json:"field,omitempty"`
	Format       int                 `json:"format"`
	CLIVersion   string              `json:"cliVersion"`
	Scope        string              `json:"scope"`
	Modules      []string            `json:"modules,omitempty"`
	Module       string              `json:"module,omitempty"`
	Declarations []sourceDeclaration `json:"declarations,omitempty"`
}

type sourceDeclaration struct {
	Kind       string         `json:"kind"`
	Name       string         `json:"name"`
	At         string         `json:"at"`
	Inferred   bool           `json:"inferred,omitempty"`
	Override   bool           `json:"override,omitempty"`
	HasBody    bool           `json:"hasBody,omitempty"`
	Parents    []string       `json:"parents,omitempty"`
	TypeParams []string       `json:"typeParams,omitempty"`
	Scopes     []sourceScope  `json:"scopes,omitempty"`
	Directives []string       `json:"directives,omitempty"`
	Model      string         `json:"model,omitempty"`
	Operation  string         `json:"operation,omitempty"`
	Params     []sourceMember `json:"params,omitempty"`
	Returns    *sourceType    `json:"returns,omitempty"`
	Fields     []sourceMember `json:"fields,omitempty"`
	Members    []string       `json:"members,omitempty"`
	Sites      []sourceSite   `json:"sites,omitempty"`
}

func runContext(cmd *cobra.Command, args []string) error {
	input, enabled, err := contextBehaviorInput(cmd)
	if err != nil {
		return err
	}
	if enabled {
		return runContextBehavior(cmd, input, args)
	}
	project, issues := readSourceProject()
	if project == nil {
		return fmt.Errorf("source analysis failed, run luxo check --json / 源码分析失败，请运行 luxo check --json: %s", issues[0].Message)
	}
	var report *sourceReport
	explicit := cmd.Flags().Changed("base-lock")
	if len(args) > 0 && strings.Contains(args[0], ".") {
		var path string
		if explicit {
			path = cmd.Flags().Lookup("base-lock").Value.String()
		}
		report, err = project.fieldReport(args[0], path, explicit)
	} else if explicit {
		return fmt.Errorf("--base-lock requires a field or API parameter / 指定基线时请查询字段或 API 参数")
	} else {
		report, err = describeSource(project.files, args)
	}
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetEscapeHTML(false)
	return encoder.Encode(report)
}

func describeSource(files []*ast.File, args []string) (*sourceReport, error) {
	modules := groupByModule(files)
	report := &sourceReport{Format: 1, CLIVersion: Version, Scope: "source"}
	if len(args) == 0 {
		for name := range modules {
			report.Modules = append(report.Modules, name)
		}
		slices.Sort(report.Modules)
		return report, nil
	}
	module, name, detail := strings.Cut(args[0], "/")
	if module == "" || detail && (name == "" || strings.Contains(name, "/")) {
		return nil, fmt.Errorf("expected module or module/name, got %q", args[0])
	}
	if _, found := modules[module]; !found && !detail {
		name = module
		var matches []string
		for candidate, files := range modules {
			var found sourceReport
			found.addModule(files, name)
			if len(found.Declarations) > 0 {
				matches = append(matches, candidate)
				report.Declarations = found.Declarations
			}
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("unknown declaration or module %q / 未知声明或模块", name)
		}
		if len(matches) != 1 {
			slices.Sort(matches)
			return nil, fmt.Errorf("ambiguous %q, specify module/name / 请用 module/name 区分模块 %s", name, strings.Join(matches, ", "))
		}
		report.Module = matches[0]
		return report, nil
	}
	selected, ok := modules[module]
	if !ok {
		return nil, fmt.Errorf("unknown module %q / 未知模块", module)
	}
	report.Module = module
	report.addModule(selected, name)
	if detail && len(report.Declarations) == 0 {
		return nil, fmt.Errorf("unknown declaration %q in %s / 未知声明", name, module)
	}
	return report, nil
}

func (report *sourceReport) addModule(selected []*ast.File, name string) {
	index := sourceIndex{
		report: report, name: name, models: inferred.ModelsForAPIs(selected),
		handlers: make(map[string]*ast.ApiDecl),
	}
	for _, file := range selected {
		for _, api := range file.APIs {
			index.handlers[api.Name] = api
		}
	}
	for _, file := range selected {
		index.visit(file)
	}
}

// Keep all matching declarations, including extensions and listeners in separate files.
type sourceIndex struct {
	report   *sourceReport
	name     string
	handlers map[string]*ast.ApiDecl
	models   map[string]*ast.ModelDecl
}

// Only a colliding declaration can replace a CRUD handler. A bodyless
// policy or plain list may still use the handler supplied by the model.
func (s *sourceIndex) replacesCRUD(api *ast.ApiDecl) bool {
	if !inferred.IsNameDerivedDeclaration(api) {
		return true
	}
	query := inferred.Parse(api.Name, s.models)
	return query != nil && query.CRUDListModel(api, s.models) == nil
}

func (s *sourceIndex) add(kind, name string, pos token.Position) *sourceDeclaration {
	if s.name != "" && s.name != name {
		return nil
	}
	s.report.Declarations = append(s.report.Declarations, sourceDeclaration{Kind: kind, Name: name, At: pos.String()})
	if s.name == "" {
		return nil
	}
	return &s.report.Declarations[len(s.report.Declarations)-1]
}

func (s *sourceIndex) visit(file *ast.File) {
	for _, model := range file.Models {
		if decl := s.add("model", model.Name, model.Pos); decl != nil {
			decl.Directives = sourceDirectives(model.Directives)
			decl.Parents = model.Parents
			for _, scope := range model.Scopes {
				decl.Scopes = append(decl.Scopes, sourceScope{
					Name: scope.Name, At: scope.Pos.String(), Params: sourceParams(scope.Params),
				})
			}
			decl.Fields = sourceFields(model.Fields)
		}
		for _, op := range model.CRUDOperations() {
			name := ast.CRUDAPIName(model.Name, op)
			if api := s.handlers[name]; api != nil && s.replacesCRUD(api) {
				continue
			}
			if decl := s.add("crud", name, model.Pos); decl != nil {
				decl.Model, decl.Operation = model.Name, op
			}
		}
	}
	for _, api := range file.APIs {
		if decl := s.add("api", api.Name, api.Pos); decl != nil {
			effective := inferred.Contract(api, s.models)
			decl.Override, decl.Inferred = api.Override, effective != api
			decl.callable(effective.EffectiveParams(), effective.ReturnType, effective.Directives, api.Body)
		}
	}
	for _, fn := range file.Functions {
		if decl := s.add("fn", fn.Name, fn.Pos); decl != nil {
			decl.callable(fn.Params, fn.ReturnType, fn.Directives, fn.Body)
		}
	}
	s.visitTypes(file)
	s.visitEvents(file)
}

func (s *sourceIndex) visitTypes(file *ast.File) {
	for _, t := range file.Types {
		if decl := s.add("type", t.Name, t.Pos); decl != nil {
			decl.TypeParams = t.TypeParams
			decl.Fields = sourceFields(t.Fields)
		}
	}
	for _, t := range file.Interfaces {
		if decl := s.add("interface", t.Name, t.Pos); decl != nil {
			decl.Fields = sourceFields(t.Fields)
		}
	}
	for _, t := range file.Extends {
		if decl := s.add("extend", t.Name, t.Pos); decl != nil {
			decl.Fields = sourceFields(t.Fields)
		}
	}
	for _, t := range file.Enums {
		if decl := s.add("enum", t.Name, t.Pos); decl != nil {
			decl.Members = t.Values
		}
	}
	for _, t := range file.Sealeds {
		if decl := s.add("sealed", t.Name, t.Pos); decl != nil {
			for _, v := range t.Variants {
				decl.Members = append(decl.Members, v.Name)
			}
		}
	}
	for _, t := range file.Errors {
		if decl := s.add("error", t.Name, t.Pos); decl != nil {
			decl.Params = sourceParams(t.Fields)
		}
	}
}

func (s *sourceIndex) visitEvents(file *ast.File) {
	for _, event := range file.Events {
		if decl := s.add("event", event.Name, event.Pos); decl != nil {
			decl.Params = sourceParams(event.Params)
		}
	}
	for _, listener := range file.Listeners {
		if decl := s.add("on", listener.EventName, listener.Pos); decl != nil {
			if listener.Native {
				decl.Directives = append(decl.Directives, "native")
			}
			if listener.Broadcast {
				decl.Directives = append(decl.Directives, "broadcast")
			}
			decl.HasBody = listener.Body != nil
			decl.Sites = sourceSites(listener.Body)
		}
	}
	for _, m := range file.Middlewares {
		if decl := s.add("middleware", m.Name, m.Pos); decl != nil {
			decl.Directives = sourceDirectives(m.Directives)
			decl.HasBody = m.Body != nil
			decl.Sites = sourceSites(m.Body)
		}
	}
	for _, v := range file.Globals {
		s.add("global", v.Name, v.Pos)
	}
}
