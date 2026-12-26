package codegen

import (
	"fmt"

	"github.com/light-speak/luxo/pkg/lux"
)

func validateMigrationSQL(ops []DiffOp, desired *SchemaState, dialect lux.Dialect) error {
	v := sqlNameValidation{dialect: dialect}
	for index, op := range ops {
		if err := v.validateName(op.Table, "migration table"); err != nil {
			return fmt.Errorf("migration operation %d: %w", index, err)
		}
		if err := validateMigrationOperation(op, desired, &v); err != nil {
			return fmt.Errorf("migration operation %d on %q: %w", index, op.Table, err)
		}
	}
	return nil
}

func validateMigrationOperation(op DiffOp, desired *SchemaState, v *sqlNameValidation) error {
	switch op.Kind {
	case CreateTable:
		return validateMigrationCreate(op, desired, v)
	case DropTable:
		return nil
	case AddColumn:
		return validateMigrationColumn(op.Table, op.Column, op.NewColumn, v)
	case DropColumn:
		return validateMigrationColumn(op.Table, op.Column, op.OldColumn, v)
	case AlterColumn, RenameColumn:
		oldName := op.Column
		if op.Kind == RenameColumn {
			oldName = op.OldName
		}
		if err := validateMigrationColumn(op.Table, oldName, op.OldColumn, v); err != nil {
			return err
		}
		if err := validateMigrationColumn(op.Table, op.Column, op.NewColumn, v); err != nil {
			return err
		}
		if op.Kind == RenameColumn && (op.OldColumn.Encrypted || op.NewColumn.Encrypted) {
			return encryptedRenameError(op.Model, op.OldName)
		}
		return validateColumnTransition(op.Model, op.Column, op.OldColumn, op.NewColumn)
	case AddIndex, DropIndex:
		var model *ModelState
		if op.Kind == AddIndex && desired != nil {
			model = desired.Models[op.Model]
		}
		return validateMigrationIndex(op.Table, op.Index, model, v)
	default:
		return fmt.Errorf("unknown migration operation %d", op.Kind)
	}
}

func validateMigrationColumn(table, name string, column *ColumnState, v *sqlNameValidation) error {
	if err := v.validateName(name, "migration column"); err != nil {
		return err
	}
	if column == nil || column.Type == "" {
		return fmt.Errorf("migration column %q requires a type definition", name)
	}
	if column.Encrypted && (column.Default != "" || column.Unique || column.PK || column.Serial || column.Type != v.dialect.ColumnType("String", false, nil)) {
		return fmt.Errorf("migration column %q with @encrypt must be an unkeyed String without a database default", name)
	}
	if column.PK || column.Unique {
		if err := v.validateKeyType(name, column.Type); err != nil {
			return err
		}
	}
	if column.separateUnique() {
		return v.validateName(v.dialect.UniqueConstraintName(table, name), "unique constraint")
	}
	return nil
}

func (v *sqlNameValidation) validateKeyType(column, typ string) error {
	if validator, ok := v.dialect.(lux.KeyColumnValidator); ok {
		if err := validator.ValidateKeyColumn(typ); err != nil {
			return fmt.Errorf("key column %q: %w", column, err)
		}
	}
	return nil
}

func validateMigrationIndex(table string, index *lux.IndexInfo, model *ModelState, v *sqlNameValidation) error {
	if index == nil {
		return fmt.Errorf("migration index requires a definition")
	}
	if err := v.validateName(index.Name, "migration index"); err != nil {
		return err
	}
	if index.Kind < lux.BTreeIndex || index.Kind > lux.CompositeUnique {
		return fmt.Errorf("unknown index kind %d", index.Kind)
	}
	if err := v.validateIndexShape(table, index); err != nil {
		return err
	}
	for _, column := range index.Columns {
		if err := v.validateName(column, "index column"); err != nil {
			return err
		}
		if model == nil {
			continue
		}
		col := model.Columns[column]
		if col == nil {
			return fmt.Errorf("index %q refers to missing column %q", index.Name, column)
		}
		if orderedIndex(index.Kind) {
			if err := v.validateKeyType(column, col.Type); err != nil {
				return err
			}
		}
	}
	// Corrupt state must never turn a composite key drop into a primary key drop.
	if index.Kind == lux.CompositeUnique && index.Name != v.dialect.GeneratedIdentifier(modelIndexName(index.Kind, table, index.Columns)) {
		return fmt.Errorf("invalid composite unique constraint metadata for %q", index.Name)
	}
	return nil
}

func validateMigrationCreate(op DiffOp, desired *SchemaState, v *sqlNameValidation) error {
	if desired == nil || desired.Models[op.Model] == nil {
		return fmt.Errorf("CREATE TABLE requires desired model %q", op.Model)
	}
	model := desired.Models[op.Model]
	if model.Table != op.Table {
		return fmt.Errorf("CREATE TABLE %q differs from desired table %q", op.Table, model.Table)
	}
	if err := v.addRelation(model.Table, "CREATE TABLE "+op.Model); err != nil {
		return err
	}
	for _, name := range sortedMigrationKeys(model.Columns) {
		column := model.Columns[name]
		if err := validateMigrationColumn(model.Table, name, column, v); err != nil {
			return err
		}
		if column.separateUnique() {
			if err := v.addRelation(v.dialect.UniqueConstraintName(model.Table, name), "unique constraint on "+op.Model); err != nil {
				return err
			}
		}
	}
	for _, index := range model.Indexes {
		if err := validateMigrationIndex(model.Table, &index, model, v); err != nil {
			return err
		}
		if err := v.addRelation(index.Name, "index on "+op.Model); err != nil {
			return err
		}
	}
	return nil
}
