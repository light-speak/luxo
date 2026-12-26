package migrate

import (
	"context"
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/lux"
	pgdialect "github.com/light-speak/luxo/pkg/lux/dialect/pg"
)

// TableKeys describes the primary key, unique constraint columns and indexes
// declared for a physical table. These are taken from the migration plan.
type TableKeys struct {
	PrimaryKey    string
	UniqueColumns []string
	Indexes       []lux.IndexInfo
}

type schemaKey struct {
	table, name, kind string
}

const (
	schemaPrimaryKey = "primary key"
	schemaUnique     = "unique constraint"
	schemaIndex      = "index"
)

type schemaKeyDefinition struct {
	schemaKey
	index lux.IndexInfo
}

type catalogSchemaIndex struct {
	definition, constraintType, constraintDefinition string
	valid, immediate, builtinExpression              bool
}

func (r *migrationOperation) verifySchemaKeys(ctx context.Context, tables map[string]TableKeys, actual TableColumns) ([]string, error) {
	var names, tableNames []string
	var expected []schemaKeyDefinition
	dialect := pgdialect.Dialect{}
	for table, keys := range tables {
		if _, exists := actual[table]; !exists {
			continue
		}
		tableNames = append(tableNames, table)
		if keys.PrimaryKey != "" {
			expected = append(expected, schemaConstraint(table, "", schemaPrimaryKey, keys.PrimaryKey))
		}
		for _, column := range keys.UniqueColumns {
			name := dialect.UniqueConstraintName(table, column)
			expected = append(expected, schemaConstraint(table, name, schemaUnique, column))
			names = append(names, name)
		}
		for _, index := range keys.Indexes {
			kind := schemaIndex
			if index.Kind == lux.CompositeUnique {
				// Match the owning constraint and compare the ordered backing index.
				kind, index.Kind = schemaUnique, lux.UniqueIndex
			}
			expected = append(expected, schemaKeyDefinition{schemaKey{table, index.Name, kind}, index})
			names = append(names, index.Name)
		}
	}
	if len(expected) == 0 {
		return nil, nil
	}
	indexes, err := r.readSchemaIndexes(ctx, tableNames, names)
	if err != nil {
		return nil, err
	}
	var drifts []string
	for _, key := range expected {
		index, exists := indexes[key.schemaKey]
		if drift := key.drift(dialect, index, exists); drift != "" {
			drifts = append(drifts, drift)
		}
	}
	return drifts, nil
}

func schemaConstraint(table, name, kind, column string) schemaKeyDefinition {
	return schemaKeyDefinition{
		schemaKey{table, name, kind},
		lux.IndexInfo{Name: name, Columns: []string{column}, Kind: lux.UniqueIndex},
	}
}

const schemaIndexesSQL = `
	SELECT t.relname::text, x.relname::text, COALESCE(c.conname::text, ''), COALESCE(c.contype::text, ''),
	       COALESCE(pg_catalog.pg_get_constraintdef(c.oid), ''), pg_catalog.pg_get_indexdef(x.oid),
	       i.indisvalid AND i.indisready AND i.indislive AND COALESCE(c.convalidated, true),
	       (NOT i.indisunique OR i.indimmediate) AND NOT i.indisexclusion AND NOT COALESCE(c.condeferrable OR c.condeferred, false),
	       i.indexprs IS NULL OR NOT EXISTS (
	           SELECT FROM pg_catalog.pg_depend d
		   WHERE d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = x.oid
		     AND d.refclassid IN ('pg_catalog.pg_proc'::pg_catalog.regclass, 'pg_catalog.pg_ts_config'::pg_catalog.regclass)
	       )
	FROM pg_catalog.pg_namespace n
	JOIN pg_catalog.pg_class t ON t.relnamespace = n.oid
	JOIN pg_catalog.pg_index i ON i.indrelid = t.oid
	JOIN pg_catalog.pg_class x ON x.oid = i.indexrelid
	LEFT JOIN pg_catalog.pg_constraint c ON c.conrelid = t.oid AND c.conindid = x.oid AND c.contype IN ('p', 'u', 'x')
	WHERE n.nspname = $1 AND t.relkind IN ('r', 'p') AND t.relname::text = ANY($2)
	  AND (x.relname::text = ANY($3) OR c.conname::text = ANY($3) OR c.contype = 'p')`

func (r *migrationOperation) readSchemaIndexes(ctx context.Context, tables, names []string) (map[schemaKey]catalogSchemaIndex, error) {
	rows, err := r.db.Query(ctx, schemaIndexesSQL, r.metadata.schema, tables, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	indexes := make(map[schemaKey]catalogSchemaIndex)
	for rows.Next() {
		var table, indexName, constraintName string
		var index catalogSchemaIndex
		if err := rows.Scan(&table, &indexName, &constraintName, &index.constraintType, &index.constraintDefinition,
			&index.definition, &index.valid, &index.immediate, &index.builtinExpression); err != nil {
			return nil, err
		}
		indexes[schemaKey{table, indexName, schemaIndex}] = index
		switch index.constraintType {
		case "p":
			indexes[schemaKey{table, "", schemaPrimaryKey}] = index
		case "u":
			indexes[schemaKey{table, constraintName, schemaUnique}] = index
		}
	}
	if err := migrationRowsError(rows); err != nil {
		return nil, err
	}
	return indexes, nil
}

func (key schemaKeyDefinition) drift(dialect pgdialect.Dialect, index catalogSchemaIndex, exists bool) string {
	object := key.table
	if key.name != "" {
		object += "." + key.name
	}
	columns := strings.Join(key.index.Columns, ", ")
	if !exists {
		return fmt.Sprintf("missing %s: %s (%s)", key.kind, object, columns)
	}
	if !index.valid {
		return fmt.Sprintf("invalid %s: %s", key.kind, object)
	}
	// Primary-key names are picked by PostgreSQL. The index parser needs a
	// name to parse the generated shape, even when identity is by table.
	expected := key.index
	if key.kind == schemaPrimaryKey {
		expected.Name = "pkey"
	}
	indexSQL := dialect.CreateIndexSQL(expected, key.table)
	if key.matches(indexSQL, index) {
		return ""
	}
	if key.kind == schemaIndex {
		return fmt.Sprintf("index definition: %s expected %s, found %q", object, strings.TrimSuffix(indexSQL, ";\n"), index.definition)
	}
	return fmt.Sprintf("%s definition: %s expected %s (%s), found %q with index %q",
		key.kind, object, strings.ToUpper(key.kind), columns, index.constraintDefinition, index.definition)
}

func (key schemaKeyDefinition) matches(indexSQL string, index catalogSchemaIndex) bool {
	if !index.immediate || key.kind == schemaIndex && index.constraintType != "" {
		return false
	}
	want, ok := readConcurrentIndexDefinition(indexSQL)
	if !ok {
		return false
	}
	got, ok := readConcurrentIndexDefinition(index.definition)
	if !ok || got.partial || got.unique != want.unique || got.method != want.method || got.include != "" || got.nullsNotDistinct {
		return false
	}
	if key.index.Kind == lux.SearchIndex {
		return index.builtinExpression && sameSchemaSearchKeys(want.keys, got.keys)
	}
	return sameIndexColumns(want.keys, got.keys, want.method == "btree")
}

func sameSchemaSearchKeys(want, got string) bool {
	wantConfig, wantColumn := schemaSearchKey(want)
	gotConfig, gotColumn := schemaSearchKey(got)
	return wantConfig != "" && wantConfig == gotConfig && sameIndexColumnIdentifier(wantColumn, gotColumn)
}

// PostgreSQL deparses the generated search expression with an explicit
// regconfig cast, and may display the implicit varchar-to-text cast.
func schemaSearchKey(sql string) (configuration, column string) {
	c := migrationTokens{sql: sql}
	if catalogObjectName(&c) != "to_tsvector" || !c.accept("(") {
		return "", ""
	}
	configuration = c.next()
	if c.accept(":") && (!c.accept(":") || catalogObjectName(&c) != "regconfig") {
		return "", ""
	}
	if !c.accept(",") {
		return "", ""
	}
	wrapped := c.accept("(")
	column = c.next()
	if !migrationIdentifier(column) || wrapped && !c.accept(")") {
		return "", ""
	}
	if c.accept(":") && (!c.accept(":") || catalogObjectName(&c) != "text") {
		return "", ""
	}
	if !c.accept(")") || c.next() != "" {
		return "", ""
	}
	if len(configuration) < 3 || configuration[0] != '\'' || configuration[len(configuration)-1] != '\'' {
		return "", ""
	}
	config := migrationTokens{sql: configuration[1 : len(configuration)-1]}
	name := catalogObjectName(&config)
	if config.next() != "" {
		return "", ""
	}
	return name, column
}

// quote_all_identifiers affects names inside the regconfig literal as well.
func catalogObjectName(c *migrationTokens) string {
	name := indexIdentifier(c.next())
	if name == "pg_catalog" && c.accept(".") {
		return indexIdentifier(c.next())
	}
	return name
}
