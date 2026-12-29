package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/str"
)

func viaPath(model *ast.ModelDecl, name string) schema.ViaPath {
	field := modelField(model, name)
	collection, member := findDirective(field.Directives, "via").ViaFields()
	return schema.ViaPath{Collection: collection, Member: member}
}

// Keep the path on the model, outside the hot per-field wire descriptors.
func (g *GeneratorContext) viaPaths(model *ast.ModelDecl, relations []Relation) map[string]schema.ViaPath {
	var paths map[string]schema.ViaPath
	for _, relation := range relations {
		if relation.Type != Via || g.modelFieldID(model.Name, relation.FieldName) == 0 {
			continue
		}
		field := modelField(model, relation.FieldName)
		if hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal") {
			continue
		}
		if paths == nil {
			paths = make(map[string]schema.ViaPath)
		}
		paths[field.Name] = viaPath(model, field.Name)
	}
	return paths
}

func (g *GeneratorContext) writeViaPaths(b *strings.Builder, model *ast.ModelDecl, relations []Relation) {
	paths := g.viaPaths(model, relations)
	if len(paths) == 0 {
		return
	}
	b.WriteString("\t\tViaPaths: map[string]schema.ViaPath{\n")
	for _, field := range model.Fields {
		if p, ok := paths[field.Name]; ok {
			fmt.Fprintf(b, "\t\t\t%q:{Collection:%q,Member:%q},\n", field.Name, p.Collection, p.Member)
		}
	}
	b.WriteString("\t\t},\n")
}

// A list and all of its @via aliases form a single read. Every field is
// projected from that read without changing the caller's response selection.
type viaProjection struct {
	name, member, target string
}

func markViaRoots(model *ast.ModelDecl, rels []Relation) {
	for i := range rels {
		if rels[i].Type != Via {
			continue
		}
		path := viaPath(model, rels[i].FieldName)
		for j := range rels {
			if rels[j].FieldName == path.Collection {
				rels[j].Projects = true
				break
			}
		}
	}
}

func viaProjections(model *ast.ModelDecl, rels []Relation, root Relation) []viaProjection {
	var projections []viaProjection
	for _, candidate := range rels {
		if candidate.Type != Via {
			continue
		}
		path := viaPath(model, candidate.FieldName)
		if path.Collection == root.FieldName {
			projections = append(projections, viaProjection{candidate.FieldName, path.Member, candidate.TargetName})
		}
	}
	return projections
}

type viaMode uint8

const (
	viaSingle viaMode = iota
	viaPointers
	viaValues
)

// Dispatch once per group. A normal selection uses the same resolver body as
// a model without projections, including the zero-copy value-slice path.
func writeViaDispatch(b *strings.Builder, model *ast.ModelDecl, rels []Relation, root Relation, mode viaMode, modelRels, computed map[string]bool) {
	projections := viaProjections(model, rels, root)
	name := loaderFieldName(model.Name, root)
	b.WriteString("{\nf")
	for i := range projections {
		fmt.Fprintf(b, ",alias%d", i)
	}
	fmt.Fprintf(b, ":=selectVia%s(fields)\nif ", name)
	for i := range projections {
		if i > 0 {
			b.WriteString("||")
		}
		fmt.Fprintf(b, "alias%d!=nil", i)
	}
	b.WriteString("{\n")
	items := "items"
	switch mode {
	case viaSingle:
		items = "[]*" + model.Name + "{value}"
	case viaValues:
		fmt.Fprintf(b, "var buffer [8]*%s\nrows:=buffer[:0]\nif len(items)>len(buffer){rows=make([]*%s,0,len(items))}\n", model.Name, model.Name)
		b.WriteString("for i:=range items{ rows=append(rows,&items[i]) }\n")
		items = "rows"
	}
	fmt.Fprintf(b, "if err:=resolveVia%s(ctx,app,%s,d,f", name, items)
	for i := range projections {
		fmt.Fprintf(b, ",alias%d", i)
	}
	b.WriteString(");err!=nil{return err}\n}else if f!=nil{\n")
	if mode == viaSingle {
		writeSingleRelationResult(b, model.Name, root, modelRels, computed)
	} else {
		writeListRelationBody(b, model.Name, root, mode == viaValues, modelRels, computed)
	}
	b.WriteString("}\n}\n")
}

func writeViaLoaders(b *strings.Builder, model *ast.ModelDecl, rels []Relation, computed map[string]bool) {
	for _, root := range rels {
		if !root.Projects {
			continue
		}
		projections := viaProjections(model, rels, root)
		loader := loaderFieldName(model.Name, root)
		writeViaSelector(b, loader, root, projections)
		fmt.Fprintf(b, "func resolveVia%s(ctx context.Context, app *App, items []*%s, d int,direct *selection.Field", loader, model.Name)
		for i := range projections {
			fmt.Fprintf(b, ",alias%d []*selection.Field", i)
		}
		b.WriteString(") error {\n")
		writeListRelationKeys(b, root, false)
		b.WriteString("if len(keys)==0{return nil}\nif d<2{return errors.RelationDepthExceeded}\n")
		b.WriteString("var selected []*selection.Field\nif direct!=nil{selected=direct.Children}\n")
		for i, p := range projections {
			fmt.Fprintf(b, "if alias%d!=nil{\nextra:=[]*selection.Field{{Name:%q,Children:alias%d}}\n", i, p.member, i)
			b.WriteString("if selected==nil{selected=extra}else{selected=selection.MergeReadOnly(selected,extra)}\n}\n")
		}
		fmt.Fprintf(b, "resultMap, err := app.loaders.%s.LoadAll(ctx, keys, selected)\nif err != nil{return err}\n", loader)
		writeViaNested(b, root, computed[root.TargetName])
		writeViaAssignments(b, root, projections)
		b.WriteString("return nil\n}\n\n")
	}
}

func writeViaSelector(b *strings.Builder, loader string, root Relation, projections []viaProjection) {
	fmt.Fprintf(b, "func selectVia%s(fields []*selection.Field)(direct *selection.Field", loader)
	for i := range projections {
		fmt.Fprintf(b, ",alias%d []*selection.Field", i)
	}
	b.WriteString("){\nfor _, f:=range fields { if f.Children==nil{continue}\nswitch f.Name {\n")
	fmt.Fprintf(b, "case %q: direct=f\n", root.FieldName)
	for i, p := range projections {
		fmt.Fprintf(b, "case %q: alias%d=f.Children\n", p.name, i)
	}
	b.WriteString("}}\nreturn\n}\n")
}

func writeViaNested(b *strings.Builder, root Relation, computed bool) {
	edge := root.TargetName
	// A custom loader can return a superset. Never visit records that belong
	// to a different key, even for the nested or computed field resolver.
	fmt.Fprintf(b, "var links []*%s\nif len(keys)==1{links=resultMap[keys[0]]}else{\n", edge)
	b.WriteString("size:=0\nfor _,key:=range keys{size+=len(resultMap[key])}\n")
	fmt.Fprintf(b, "links=make([]*%s,0,size)\n", edge)
	b.WriteString("for _,key:=range keys{links=append(links,resultMap[key]...)}\n}\ntotal:=len(links)\nif total>0{\n")
	if computed {
		fmt.Fprintf(b, "if err:=resolve%sComputedFields(ctx,app,links,selected);err!=nil{return err}\n", edge)
	}
	fmt.Fprintf(b, "traceCtx:=api.WithTraceFieldPath(ctx,%q)\n", root.FieldName)
	writeTraceScope(b, "\t")
	fmt.Fprintf(b, "if err:=resolve%sListRelations(traceCtx,app,links,selected,d-1);err!=nil{return err}\n}\n", edge)
}

func writeViaAssignments(b *strings.Builder, root Relation, projections []viaProjection) {
	for i, p := range projections {
		fmt.Fprintf(b, "var rows%d []*%s\nif alias%d!=nil{rows%d=make([]*%s,0,total)}\n", i, p.target, i, i, p.target)
	}
	b.WriteString("for _,item:=range items{\n")
	key := "item." + str.Capitalize(root.LocalKey)
	if root.FKNullable {
		fmt.Fprintf(b, "if %s==nil{continue}\n", key)
		key = "*" + key
	}
	fmt.Fprintf(b, "group:=resultMap[%s]\nif direct!=nil {item.%s=group}\n", key, str.Capitalize(root.FieldName))
	for i, p := range projections {
		fmt.Fprintf(b, "if alias%d!=nil{\nstart:=len(rows%d)\n", i, i)
		fmt.Fprintf(b, "for _,link:=range group{if target:=link.%s;target!=nil{rows%d=append(rows%d,target)}}\n", str.Capitalize(p.member), i, i)
		fmt.Fprintf(b, "item.%s=rows%d[start:len(rows%d):len(rows%d)]\n}\n", str.Capitalize(p.name), i, i, i)
	}
	b.WriteString("}\n")
}
