package migrate

import (
	"context"
	"fmt"
	"strings"
)

type concurrentIndexHeader struct {
	unique               bool
	guardStart, guardEnd int
}

type concurrentIndexDefinition struct {
	concurrentIndexHeader
	nullsNotDistinct, partial bool
	method, keys              string
	include, options, space   string
}

func readConcurrentIndexHeader(c *migrationTokens) (concurrentIndexHeader, bool) {
	for c.accept(";") {
	}
	if !c.accept("CREATE") {
		return concurrentIndexHeader{}, false
	}
	header := concurrentIndexHeader{unique: c.accept("UNIQUE")}
	if !c.accept("INDEX") {
		return header, false
	}
	if c.accept("CONCURRENTLY") {
		header.guardStart = c.pos
		if c.accept("IF") && c.accept("NOT") && c.accept("EXISTS") {
			header.guardEnd = c.pos
		}
	}
	return header, true
}

func readConcurrentIndexDefinition(sql string) (concurrentIndexDefinition, bool) {
	c := migrationTokens{sql: sql}
	header, ok := readConcurrentIndexHeader(&c)
	def := concurrentIndexDefinition{concurrentIndexHeader: header, method: "btree"}
	if !ok {
		return def, false
	}
	if !migrationIdentifier(c.next()) || !c.accept("ON") {
		return def, false
	}
	c.accept("ONLY")
	if c.executionObject(migrationRelation).kind == migrationNoObject {
		return def, false
	}
	if c.accept("USING") {
		token := c.next()
		// Single-byte PostgreSQL encodings may fold high bytes by locale.
		// Keep the original spelling unless identifier folding is known.
		def.method = token
		if strings.IndexFunc(token, func(r rune) bool { return r > 127 }) < 0 {
			def.method = indexIdentifier(token)
		}
	}
	def.keys = readIndexGroup(&c)
	if def.keys == "" {
		return def, false
	}
	ok = readConcurrentIndexTail(&c, &def)
	return def, ok
}

func readConcurrentIndexTail(c *migrationTokens, def *concurrentIndexDefinition) bool {
	if c.accept("INCLUDE") {
		def.include = readIndexGroup(c)
		if def.include == "" {
			return false
		}
	}
	if c.accept("NULLS") {
		def.nullsNotDistinct = c.accept("NOT")
		if !c.accept("DISTINCT") {
			return false
		}
	}
	if c.accept("WITH") {
		def.options = readIndexGroup(c)
		if def.options == "" {
			return false
		}
	}
	if c.accept("TABLESPACE") {
		space := c.executionObject(migrationSchema)
		if space.kind == migrationNoObject {
			return false
		}
		def.space = space.name
	}
	def.partial = c.accept("WHERE")
	if def.partial {
		token := c.next()
		return token != "" && token != ";"
	}
	return c.accept(";") || c.next() == ""
}

func readIndexGroup(c *migrationTokens) string {
	if !c.accept("(") {
		return ""
	}
	start := c.pos
	if !c.finishExecutionGroup() {
		return ""
	}
	return strings.Trim(c.sql[start:c.pos-1], migrationSQLWhitespace)
}

// PostgreSQL's ordinary unquoted identifiers fold ASCII uppercase. Keep the
// exact spelling of quoted identifiers and all non-ASCII bytes.
func indexIdentifier(token string) string {
	if len(token) >= 2 && token[0] == '"' {
		return strings.ReplaceAll(token[1:len(token)-1], `""`, `"`)
	}
	for i := range len(token) {
		if token[i] >= 'A' && token[i] <= 'Z' {
			folded := []byte(token)
			for j := i; j < len(folded); j++ {
				if folded[j] >= 'A' && folded[j] <= 'Z' {
					folded[j] += 'a' - 'A'
				}
			}
			return string(folded)
		}
	}
	return token
}

func sameIndexDefinition(want, got concurrentIndexDefinition) bool {
	if want.partial || got.partial || want.unique != got.unique ||
		want.nullsNotDistinct != got.nullsNotDistinct || want.method != got.method || want.options != got.options {
		return false
	}
	if want.include != got.include && !sameIndexColumns(want.include, got.include, false) {
		return false
	}
	return want.keys == got.keys || want.method == "btree" && sameIndexColumns(want.keys, got.keys, true)
}

// A bare column and a quoted identifier naming that same column bind to the
// same attribute of the already verified table. Compound key options require
// an exact match against PostgreSQL's reconstructed definition.
func sameIndexColumns(left, right string, keys bool) bool {
	a, b := migrationTokens{sql: left}, migrationTokens{sql: right}
	for {
		an, bn := a.next(), b.next()
		if !migrationIdentifier(an) || !migrationIdentifier(bn) || !sameIndexColumnIdentifier(an, bn) {
			return false
		}
		if keys {
			ad, anull := indexKeyOrder(&a)
			bd, bnull := indexKeyOrder(&b)
			if ad != bd || anull != bnull {
				return false
			}
		}
		aNext, bNext := a.next(), b.next()
		if aNext != bNext || aNext != "," {
			return aNext == "" && bNext == ""
		}
	}
}

func indexKeyOrder(c *migrationTokens) (descending, nullsFirst bool) {
	descending = c.accept("DESC")
	if !descending {
		c.accept("ASC")
	}
	nullsFirst = descending
	start := c.pos
	if c.accept("NULLS") {
		nullsFirst = c.accept("FIRST")
		if !nullsFirst && !c.accept("LAST") {
			// Leave the invalid modifier visible to the end-of-key check.
			c.pos = start
		}
	}
	return descending, nullsFirst
}

// Unquoting a source column is safe when PostgreSQL itself rendered the
// catalog column unquoted. Do not equate a bare keyword to a quoted column.
func sameIndexColumnIdentifier(want, got string) bool {
	if got[0] == '"' {
		return want == got
	}
	return indexIdentifier(want) == got
}

const existingConcurrentIndexDefinition = `
	SELECT identity.same_role, COALESCE(idx.valid, false),
	       COALESCE(idx.definition, ''), COALESCE(idx.options_match, false),
	       COALESCE(idx.columns_only, false)
	FROM (SELECT $4::text IS NULL OR ` + migrationExecutionRole + ` = $4 AS same_role) identity
	LEFT JOIN LATERAL (
		SELECT i.indisvalid AND i.indisready AND i.indislive AS valid,
		       CASE WHEN i.indexprs IS NULL AND i.indpred IS NULL
		           THEN pg_catalog.pg_get_indexdef(x.oid, 0, false)
		       END AS definition,
		       i.indexprs IS NULL AND i.indpred IS NULL AS columns_only,
		       i.indimmediate AND NOT i.indisexclusion AND
		       (t.relpersistence <> 't' OR $6::text <> '') AND NOT EXISTS (
		           SELECT 1 FROM pg_catalog.pg_constraint c
		           WHERE c.conrelid = t.oid AND c.conindid = x.oid AND c.contype IN ('p', 'u', 'x')
		       ) AND NOT EXISTS (
		           SELECT 1 FROM pg_catalog.pg_inherits inh WHERE inh.inhrelid = x.oid
		       ) AND COALESCE(NULLIF(x.reltablespace, 0), db.dattablespace) = CASE
		           WHEN $5::pg_catalog.oid <> 0 THEN $5
		           WHEN $6::text <> '' THEN sp.oid
		           ELSE COALESCE(sp.oid, db.dattablespace)
		       END AS options_match
		FROM pg_catalog.pg_class t
		JOIN pg_catalog.pg_index i ON i.indrelid = t.oid
		JOIN pg_catalog.pg_class x ON x.oid = i.indexrelid AND x.relnamespace = t.relnamespace
		JOIN pg_catalog.pg_database db ON db.datname = pg_catalog.current_database()
		LEFT JOIN pg_catalog.pg_tablespace sp ON sp.spcname = CASE
		    WHEN $6::text <> '' THEN (pg_catalog.parse_ident($6))[1]::pg_catalog.name
		    ELSE NULLIF(pg_catalog.current_setting('default_tablespace'), '')::pg_catalog.name
		END
		WHERE t.oid = CASE
		  WHEN NOT identity.same_role THEN NULL
		  WHEN $3::pg_catalog.oid = 0 THEN pg_catalog.to_regclass($2)::pg_catalog.oid
		  ELSE $3 END
		  AND x.relname = (pg_catalog.parse_ident($1))[1]::pg_catalog.name
		  AND x.relkind = 'i'
	) idx ON identity.same_role`

func (r *migrationOperation) verifyExistingConcurrentIndex(ctx context.Context, migration plannedMigration, target, tablespace uint32, role *string) error {
	mode := migration.mode
	want, ok := readConcurrentIndexDefinition(migration.sql)
	if !ok {
		return fmt.Errorf("cannot inspect the concurrent index definition for %s", mode.index)
	}
	if target != 0 && tablespace == 0 && want.space != "" {
		return fmt.Errorf("no recorded tablespace identity for index %s on %s", mode.index, mode.table)
	}
	var sameRole, valid, optionsMatch, columnsOnly bool
	var definition string
	err := r.db.QueryRow(ctx, existingConcurrentIndexDefinition, mode.index, mode.table, target, role, tablespace, want.space).
		Scan(&sameRole, &valid, &definition, &optionsMatch, &columnsOnly)
	if err == nil && !sameRole {
		return errMigrationExecutionRoleChanged
	}
	if err := concurrentIndexResult(mode, valid, err); err != nil {
		return err
	}
	// The deparser can round expression constants according to session
	// settings. Text equality cannot prove an expression or predicate matches.
	if !columnsOnly {
		return fmt.Errorf("cannot verify the definition of existing expression or partial index %s on %s; migration history was not changed", mode.index, mode.table)
	}
	got, ok := readConcurrentIndexDefinition(definition)
	if !ok || !optionsMatch || !sameIndexDefinition(want, got) {
		return fmt.Errorf("index %s on %s could not verify that the existing index matches the migration definition; PostgreSQL reports %q; inspect the existing index before retrying", mode.index, mode.table, definition)
	}
	return nil
}
