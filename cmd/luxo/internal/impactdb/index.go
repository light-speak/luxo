// Package impactdb locates migration statements for the compiler's physical columns.
package impactdb

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/migrationfile"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lux/dialect/pg"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
)

// Site identifies a statement or column declaration in a migration source file.
// Direction is empty for SQL without Luxo's section markers.
type Site struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Direction string `json:"direction,omitempty"`
}

// Column records the desired storage and static migration locations.
// ModuleReferences lists SQL from module directories outside the default runner.
// All slices are read-only.
type Column struct {
	Table            string   `json:"table,omitempty"`
	Column           string   `json:"column,omitempty"`
	Migrations       []Site   `json:"migrations,omitempty"`
	ModuleReferences []Site   `json:"moduleReferences,omitempty"`
	Unknown          []string `json:"unknown,omitempty"`
}

// Index binds a source revision to its migration text without accessing a database.
type Index struct {
	models      map[modelName]modelColumns
	tables      map[string]*tableColumns
	unknown     map[string][]string
	schemaError []string
}

type modelName struct{ module, model string }

type modelColumns struct {
	table  *tableColumns
	fields map[string]string
}

type tableColumns struct {
	name       string
	module     string
	columns    map[string][]Site
	active     map[string]*columnHistory
	references map[string][]Site
}

type columnHistory struct {
	sites        []Site
	rollbackOnly bool
}

// New builds an index from the same semantic and migration schema inputs as migrate diff.
func New(result *semantic.Result, migrations map[string]string) *Index {
	index := &Index{models: make(map[modelName]modelColumns)}
	if result == nil {
		return index
	}
	enums := codegen.CollectEnumsFromResult(result)
	state, err := codegen.ComputeState(result, enums, pg.Dialect{})
	if err != nil {
		index.schemaError = []string{fmt.Sprintf("database mapping unavailable: %s", err)}
	}
	index.addModels(result.Files, state, enums)
	if state != nil {
		index.addMigrations(migrations)
		for _, table := range index.tables {
			for name := range table.columns {
				if history := table.active[name]; history != nil {
					table.columns[name] = history.sites
				}
			}
			table.active = nil
		}
	}
	return index
}

func (index *Index) addModels(files []*ast.File, state *codegen.SchemaState, enums map[string]bool) {
	if state != nil {
		index.tables = make(map[string]*tableColumns, len(state.Models))
	}
	for _, file := range inferred.ExpandedFiles(files) {
		module := semantic.FileToModule(file.Name).Name
		for _, model := range file.Models {
			var table *tableColumns
			if state != nil {
				schema := state.Models[model.Name]
				table = &tableColumns{name: schema.Table, module: module, columns: make(map[string][]Site, len(schema.Columns))}
				for name := range schema.Columns {
					table.columns[name] = nil
				}
				index.tables[schema.Table] = table
			}
			index.models[modelName{module, model.Name}] = modelColumns{table, sourceColumns(model, table, enums)}
		}
	}
}

func sourceColumns(model *ast.ModelDecl, table *tableColumns, enums map[string]bool) map[string]string {
	fields := make(map[string]string, len(model.Fields))
	for _, field := range model.Fields {
		if field.Computed == nil && field.Type != nil && (semantic.IsBuiltinTypeName(field.Type.Name) || enums[field.Type.Name]) {
			addSourceColumn(fields, table, field.Name)
		}
	}
	for _, name := range [...]string{"createdAt", "updatedAt", "deletedAt"} {
		if inferred.ManagedTimestampName(model, name) != "" {
			addSourceColumn(fields, table, name)
		}
	}
	return fields
}

func addSourceColumn(fields map[string]string, table *tableColumns, name string) {
	if table == nil {
		fields[name] = ""
		return
	}
	if column := str.ToSnakeCase(name); table.hasColumn(column) {
		fields[name] = column
	}
}

func (table *tableColumns) hasColumn(name string) bool {
	_, exists := table.columns[name]
	return exists
}

func (index *Index) addMigrations(migrations map[string]string) {
	for _, file := range slices.SortedFunc(maps.Keys(migrations), compareMigrationPaths) {
		module, ok := migrationModule(file)
		if ok {
			index.scanSQL(file, module, migrations[file])
		}
	}
}

func compareMigrationPaths(left, right string) int {
	if order := strings.Compare(path.Dir(left), path.Dir(right)); order != 0 {
		return order
	}
	return migrationfile.Compare(left, right)
}

func migrationModule(file string) (string, bool) {
	path, rooted := strings.CutPrefix(file, "migrations/")
	if !rooted || !strings.HasSuffix(path, ".sql") {
		return "", false
	}
	module, name, nested := strings.Cut(path, "/")
	if !nested {
		return "", true
	}
	return module, module != "" && module != "." && module != ".." && !strings.ContainsRune(name, '/')
}

// Lookup returns a field's physical storage. False means no stored field matched.
func (index *Index) Lookup(module, model, field string) (Column, bool) {
	entry := index.models[modelName{module, model}]
	column, exists := entry.fields[field]
	if !exists {
		return Column{}, false
	}
	if entry.table == nil {
		return Column{Unknown: index.schemaError}, true
	}
	unknown := index.unknown[""]
	if module != "" {
		unknown = slices.Concat(unknown, index.unknown[module])
	}
	result := Column{
		Table: entry.table.name, Column: column, Migrations: entry.table.columns[column],
		ModuleReferences: entry.table.references[column], Unknown: unknown,
	}
	if len(result.Migrations) == 0 {
		result.Unknown = append(slices.Clip(result.Unknown), "no migration statement located for this column")
	} else if result.Migrations[0].Direction == sectionDown {
		// Only a forward history can replace the rollback-only locations in table.columns.
		result.Unknown = append(slices.Clip(result.Unknown), "no forward migration statement located for this column")
	}
	return result, true
}
