package codegen

import (
	"fmt"
	"slices"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/semantic"
)

// SQL names are validated once at generation/migration boundaries, never per request.
func validateDatabaseIdentifiers(result *semantic.Result, enums map[string]bool, dialect lux.Dialect) error {
	files := inferred.ExpandedFiles(result.Files)
	v := sqlNameValidation{dialect: dialect}
	for _, file := range files {
		for _, model := range file.Models {
			if err := v.addRelation(modelTableName(model.Name), "model "+model.Name); err != nil {
				return fmt.Errorf("%s: %w", model.Pos, err)
			}
		}
	}
	for _, file := range files {
		for _, model := range file.Models {
			if err := v.validateModel(model, enums); err != nil {
				return err
			}
		}
		for _, ext := range file.Extends {
			if err := v.validateExternal(ext, enums); err != nil {
				return err
			}
		}
	}
	return nil
}

type sqlNameValidation struct {
	dialect   lux.Dialect
	relations map[string]string
	fields    fieldNameValidation
}

func (v *sqlNameValidation) validateName(name, owner string) error {
	if v.dialect == nil {
		return fmt.Errorf("database identifier validation requires an explicit dialect")
	}
	if err := v.dialect.ValidateIdentifier(name); err != nil {
		return fmt.Errorf("%s: %w", owner, err)
	}
	return nil
}

// The current PostgreSQL adapter has a shared table/index relation namespace.
func (v *sqlNameValidation) addRelation(name, owner string) error {
	if err := v.validateName(name, owner); err != nil {
		return err
	}
	if previous, ok := v.relations[name]; ok {
		return fmt.Errorf("database name %q for %s conflicts with %s", name, owner, previous)
	}
	if v.relations == nil {
		v.relations = make(map[string]string)
	}
	v.relations[name] = owner
	return nil
}

func (v *sqlNameValidation) validateColumns(owner string, fields []*ast.FieldDecl, enums map[string]bool) error {
	if v.dialect == nil {
		return fmt.Errorf("database identifier validation requires an explicit dialect")
	}
	v.fields.databaseDialect = v.dialect
	return v.fields.validateDatabaseColumnNames(owner, fields, enums)
}

func (v *sqlNameValidation) validateModel(model *ast.ModelDecl, enums map[string]bool) error {
	if err := v.validateColumns(model.Name, model.Fields, enums); err != nil {
		return err
	}
	if err := v.validateManagedColumns(model); err != nil {
		return err
	}
	table := modelTableName(model.Name)
	for _, field := range model.Fields {
		if len(field.Directives) == 0 || field.Type == nil || field.Type.IsList || field.Computed != nil || isRelationField(field, enums) {
			continue
		}
		primary, _, _ := inferred.ColumnKeyDirectives(field.Directives)
		if !primary && !hasDirective(field.Directives, "unique") {
			continue
		}
		if err := v.validateKeyField(model.Name, field); err != nil {
			return err
		}
		if primary {
			continue
		}
		name := v.dialect.UniqueConstraintName(table, databaseFieldColumnName(field.Name))
		if err := v.addRelation(name, "unique constraint for "+model.Name+"."+field.Name); err != nil {
			return err
		}
	}
	for _, index := range collectIndexes(model, table, v.dialect) {
		if err := v.validateIndexShape(table, &index); err != nil {
			return err
		}
		if err := v.addRelation(index.Name, "index on "+model.Name); err != nil {
			return err
		}
		for _, column := range index.Columns {
			field, exists := v.fields.columns[column]
			if !exists {
				return fmt.Errorf("index %q refers to non-stored column %q", index.Name, column)
			}
			if orderedIndex(index.Kind) && field != nil {
				if err := v.validateKeyField(model.Name, field); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func orderedIndex(kind lux.IndexKind) bool {
	return kind != lux.SearchIndex && kind != lux.BrinIndex
}

// Unmodified scalar types and key markers cannot select a specialized storage
// type. Resolve changed column types through the same mapping used by DDL.
func (v *sqlNameValidation) validateKeyField(owner string, field *ast.FieldDecl) error {
	validator, ok := v.dialect.(lux.KeyColumnValidator)
	if !ok || field.Type.IsList {
		return nil
	}
	for _, d := range field.Directives {
		switch d.Name {
		case "id", "serial", "auto", "unique", "index", "filterable":
			continue
		}
		infos, err := extractDirectiveInfos(field.Directives)
		if err != nil {
			return err
		}
		_, serial, automatic := inferred.ColumnKeyDirectives(field.Directives)
		typ := v.dialect.ColumnType(field.Type.Name, serial || automatic && field.Type.Name == "Int", infos)
		if err := validator.ValidateKeyColumn(typ); err != nil {
			return fmt.Errorf("%s: key column %s.%s: %w", field.Pos, owner, field.Name, err)
		}
		break
	}
	return nil
}

func (v *sqlNameValidation) validateIndexShape(table string, key *lux.IndexInfo) error {
	if len(key.Columns) == 0 || key.Kind == lux.SearchIndex && len(key.Columns) != 1 {
		return fmt.Errorf("index %q has an invalid column count", key.Name)
	}
	if key.Kind != lux.CompositeUnique {
		return nil
	}
	typed, ok := v.dialect.(lux.CompositeUniqueDialect)
	if !ok {
		return fmt.Errorf("dialect %q does not support model @unique on %q", v.dialect.Name(), table)
	}
	if limit := typed.MaxIndexColumns(); len(key.Columns) < 2 || len(key.Columns) > limit {
		return fmt.Errorf("model @unique on %q requires 2..%d columns for %s", table, limit, typed.Name())
	}
	if key.Lang != "" {
		return fmt.Errorf("unique constraint %q cannot have a search language", key.Name)
	}
	for i, column := range key.Columns {
		if slices.Contains(key.Columns[:i], column) {
			return fmt.Errorf("constraint %q repeats column %q", key.Name, column)
		}
	}
	return nil
}

func (v *sqlNameValidation) validateManagedColumns(model *ast.ModelDecl) error {
	noTime, soft := hasDirective(model.Directives, "noTime"), isSoftDelete(model)
	for index, field := range [3]string{"createdAt", "updatedAt", "deletedAt"} {
		if index < 2 && noTime || index == 2 && !soft {
			continue
		}
		column := databaseFieldColumnName(field)
		if previous, exists := v.fields.columns[column]; exists {
			if previous.Name != field {
				return fmt.Errorf("%s field %q conflicts with managed database column %q for %s", model.Name, previous.Name, column, field)
			}
			continue
		}
		v.fields.columns[column] = nil
	}
	return nil
}

func (v *sqlNameValidation) validateExternal(ext *ast.ExtendDecl, enums map[string]bool) error {
	if err := v.validateName(modelTableName(ext.Name), "external model "+ext.Name); err != nil {
		return err
	}
	return v.validateColumns(ext.Name, ext.Fields, enums)
}
