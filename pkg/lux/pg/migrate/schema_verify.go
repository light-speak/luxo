package migrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// TableColumns maps physical table names to their columns in one database schema.
type TableColumns map[string]map[string]ColumnDefinition

// ColumnDefinition describes the SQL type and nullability of a stored column.
type ColumnDefinition struct {
	Type     string // SQL type spelling produced by the Luxo PostgreSQL dialect.
	Nullable bool
}

// VerifyTables compares the live tables and columns with the caller's schema and
// checks the migration history without changing it.
func (r *Runner) VerifyTables(ctx context.Context, expected TableColumns) ([]string, error) {
	return r.withMigrationLock(ctx, false, func(operation *migrationOperation, ctx context.Context) ([]string, error) {
		return operation.verifyTables(ctx, expected)
	})
}

func (r *migrationOperation) verifyTables(ctx context.Context, expected TableColumns) ([]string, error) {
	if r.metadata.schema == "" {
		return nil, errors.New("PostgreSQL search_path has no schema to verify")
	}
	if err := r.ensureNoMigrationAttempt(ctx); err != nil {
		return nil, err
	}
	if r.metadata.historyExists {
		if err := r.verifyChecksums(ctx); err != nil {
			return nil, fmt.Errorf("check applied migrations: %w", err)
		}
	}
	pending, err := r.pendingPlan(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("check pending migrations: %w", err)
	}
	actual, err := r.readTableColumns(ctx)
	if err != nil {
		return nil, fmt.Errorf("read PostgreSQL table columns: %w", err)
	}
	drifts := compareTableColumns(expected, actual)
	for _, migration := range pending {
		drifts = append(drifts, fmt.Sprintf("pending migration: %s", migration.name))
	}
	slices.Sort(drifts)
	return drifts, nil
}

func (r *migrationOperation) readTableColumns(ctx context.Context) (TableColumns, error) {
	rows, err := r.db.Query(ctx, `
		SELECT c.relname::text, COALESCE(a.attname::text, ''),
		       COALESCE(pg_catalog.format_type(a.atttypid, a.atttypmod), ''),
		       COALESCE(NOT a.attnotnull, false)
		FROM pg_catalog.pg_class AS c
		JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
		LEFT JOIN pg_catalog.pg_attribute AS a
		  ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p')
		  AND c.relname NOT IN ($2, $3)
	`, r.metadata.schema, migrationHistoryTable, migrationAttemptTable)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tables := make(TableColumns)
	for rows.Next() {
		var table, column string
		var definition ColumnDefinition
		if err := rows.Scan(&table, &column, &definition.Type, &definition.Nullable); err != nil {
			return nil, err
		}
		if tables[table] == nil {
			tables[table] = make(map[string]ColumnDefinition)
		}
		if column != "" {
			tables[table][column] = definition
		}
	}
	if err := migrationRowsError(rows); err != nil {
		return nil, err
	}
	return tables, nil
}

func compareTableColumns(expected, actual TableColumns) []string {
	var drifts []string
	for table, columns := range expected {
		current, ok := actual[table]
		if !ok {
			drifts = append(drifts, fmt.Sprintf("missing table: %s (expected by schema)", table))
			continue
		}
		drifts = append(drifts, compareColumns(table, columns, current)...)
	}
	for table := range actual {
		if _, ok := expected[table]; !ok {
			drifts = append(drifts, fmt.Sprintf("unexpected table: %s (not in schema)", table))
		}
	}
	return drifts
}

func compareColumns(table string, expected, actual map[string]ColumnDefinition) []string {
	var drifts []string
	for name, expectedColumn := range expected {
		actualColumn, ok := actual[name]
		if !ok {
			drifts = append(drifts, fmt.Sprintf("missing column: %s.%s", table, name))
			continue
		}
		if want := catalogColumnType(expectedColumn.Type); actualColumn.Type != want {
			drifts = append(drifts, fmt.Sprintf("column type: %s.%s expected %s, found %s", table, name, want, actualColumn.Type))
		}
		if actualColumn.Nullable != expectedColumn.Nullable {
			drifts = append(drifts, fmt.Sprintf("column nullability: %s.%s expected nullable=%t, found nullable=%t",
				table, name, expectedColumn.Nullable, actualColumn.Nullable))
		}
	}
	for name := range actual {
		if _, ok := expected[name]; !ok {
			drifts = append(drifts, fmt.Sprintf("unexpected column: %s.%s", table, name))
		}
	}
	return drifts
}

// Align the generated PostgreSQL type spellings with pg_catalog.format_type.
func catalogColumnType(sqlType string) string {
	base, array := strings.CutSuffix(strings.ToLower(sqlType), "[]")
	name, modifiers, hasModifiers := strings.Cut(base, "(")
	switch name {
	case "serial":
		name = "integer"
	case "varchar":
		name = "character varying"
	case "decimal":
		name = "numeric"
	case "timestamptz":
		name = "timestamp with time zone"
	case "time":
		name = "time without time zone"
	}
	if hasModifiers {
		name += catalogTypeModifiers(name, strings.TrimSuffix(modifiers, ")"))
	}
	if array {
		name += "[]"
	}
	return name
}

func catalogTypeModifiers(name, modifiers string) string {
	parts := strings.Split(modifiers, ",")
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if value, err := strconv.Atoi(part); err == nil {
			part = strconv.Itoa(value)
		}
		parts[i] = part
	}
	if name == "numeric" && len(parts) == 1 {
		// PostgreSQL displays the implicit zero scale in a precision-only type.
		parts = append(parts, "0")
	}
	return "(" + strings.Join(parts, ",") + ")"
}
