package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/pg/migrate"
)

func TestMigrationSearchUsesBuiltinConfiguration(t *testing.T) {
	db, schema := newMigrateVerifyKeysFixture(t)
	migrationVerifyExec(t, db, `
CREATE TEXT SEARCH CONFIGURATION simple (COPY = pg_catalog.english);
CREATE FUNCTION to_tsvector(pg_catalog.regconfig, pg_catalog.text)
RETURNS pg_catalog.tsvector IMMUTABLE LANGUAGE SQL AS $$ SELECT ''::pg_catalog.tsvector $$;
CREATE FUNCTION plainto_tsquery(pg_catalog.regconfig, pg_catalog.text)
RETURNS pg_catalog.tsquery IMMUTABLE LANGUAGE SQL AS $$ SELECT ''::pg_catalog.tsquery $$;
CREATE FUNCTION ignore_full_text(pg_catalog.tsvector, pg_catalog.tsquery)
RETURNS pg_catalog.bool IMMUTABLE LANGUAGE SQL AS $$ SELECT false $$;
CREATE OPERATOR @@ (FUNCTION = ignore_full_text, LEFTARG = pg_catalog.tsvector, RIGHTARG = pg_catalog.tsquery);
`)
	t.Setenv("PGOPTIONS", "-c search_path="+schema+",pg_catalog")
	writeCoverageFile(t, "origin/article.luxo", `
model Article @noTime {
	id: Int @id
	title: String @search @varchar(80)
}`)
	command := newMigrationCLICommand(t)
	if err := runMigrateDiff(command, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 1)
	t.Run("verify", func(t *testing.T) {
		assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 1, migrationVerifySuccess)
	})
	t.Run("search and index", func(t *testing.T) {
		searchDB, err := pg.NewDB(t.Context(), migrate.BuildDatabaseURL())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(searchDB.Close)
		migrationVerifyExec(t, searchDB, `INSERT INTO articles VALUES (1, 'runner'), (2, 'runners'), (3, 'other')`)
		checkBuiltinSearchPlan(t, searchDB)
	})
}

func checkBuiltinSearchPlan(t *testing.T, db *pg.DB) {
	t.Helper()
	predicate, args := lux.NewSearchField("title").Match("runner").ToSQL(1)
	query := "SELECT id FROM articles WHERE " + predicate
	err := db.Tx(t.Context(), func(tx *pg.DB) error {
		result, err := pg.QueryScalar[[]int64](t.Context(), tx, "SELECT array("+query+" ORDER BY id)", args...)
		if err != nil {
			return err
		}
		if !slices.Equal(result, []int64{1}) {
			return fmt.Errorf("unexpected search result: %v", result)
		}
		if _, err := pg.Exec(t.Context(), tx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		return checkBuiltinSearchIndex(t.Context(), tx, query, args)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkBuiltinSearchIndex(ctx context.Context, tx *pg.DB, query string, args []any) error {
	plan, err := pg.QueryScalar[string](ctx, tx, "EXPLAIN (FORMAT JSON, COSTS OFF) "+query, args...)
	if err != nil {
		return err
	}
	if !strings.Contains(plan, `"Index Name": "idx_articles_title_search"`) {
		return fmt.Errorf("the default search query did not use the search index: %s", plan)
	}
	return nil
}
