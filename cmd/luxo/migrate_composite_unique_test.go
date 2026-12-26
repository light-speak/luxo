package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/light-speak/luxo/pkg/lux/pg"
)

const membershipOrigin = `model Membership @noTime %s {
	id: Int @id @auto
	accountId: Int
	teamId: Int?
}`
const membershipUnique = "@unique(fields: [accountId, teamId])"
const membershipConstraint = "uq_memberships_account_id_team_id"

func TestMigrateCompositeUniqueUpgrade(t *testing.T) {
	db, _ := newMigrateVerifyKeysFixture(t)
	cmd := newMigrationCLICommand(t)
	change := func(directive, want string) {
		t.Helper()
		writeCoverageFile(t, "origin/member.luxo", fmt.Sprintf(membershipOrigin, directive))
		out, err := captureCLIResponse(t, func() error { return runMigrateDiff(cmd, nil) })
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("expected %q: %v, %s", want, err, out)
		}
	}
	change("@index(fields: [accountId, teamId])", "CREATE TABLE")
	assertMigrationCLICommand(t, db, cmd, runMigrateUp, nil, 1)
	const insert = "INSERT INTO memberships(account_id,team_id) VALUES "
	migrationVerifyExec(t, db, insert+"(1,1),(1,1),(1,2),(2,1),(2,NULL),(2,NULL)")
	change(membershipUnique, "ADD UNIQUE")
	if err := runMigrateUp(cmd, nil); err == nil || !strings.Contains(err.Error(), "23505") {
		t.Fatalf("existing duplicates must block the upgrade: %v", err)
	}
	assertMigrationCLIHistory(t, db, 1)
	count, err := pg.QueryScalar[int64](t.Context(), db, "SELECT count(*) FROM memberships WHERE to_regclass('idx_memberships_account_id_team_id') IS NOT NULL")
	if err != nil || count != 6 {
		t.Fatalf("failed upgrade lost rows or the original index: count=%d, %v", count, err)
	}
	migrationVerifyExec(t, db, "DELETE FROM memberships WHERE id=2")
	assertMigrationCLICommand(t, db, cmd, runMigrateUp, nil, 2)
	assertMigrationCLICommand(t, db, cmd, runMigrateVerify, nil, 2, migrationVerifySuccess)
	for _, sql := range []string{insert + "(1,1)", insert + "(9,9),(9,9)", "UPDATE memberships SET team_id=1 WHERE account_id=1 AND team_id=2"} {
		_, err := pg.Exec(t.Context(), db, sql)
		if cause, ok := errors.AsType[*pgconn.PgError](err); !ok || cause.Code != "23505" || cause.ConstraintName != membershipConstraint {
			t.Fatalf("expected duplicate pair violation for %s: %v", sql, err)
		}
	}
	change("", "DROP UNIQUE")
	assertMigrationCLICommand(t, db, cmd, runMigrateUp, nil, 3)
	assertMigrationCLICommand(t, db, cmd, runMigrateDown, []string{"1"}, 2)
	if _, err := pg.Exec(t.Context(), db, insert+"(1,1)"); err == nil {
		t.Fatal("rollback did not restore the unique constraint")
	}
	assertMigrationCLICommand(t, db, cmd, runMigrateDown, []string{"1"}, 1)
	migrationVerifyExec(t, db, insert+"(1,1)")
}

func TestMigrateVerifyCompositeUnique(t *testing.T) {
	db, _ := newMigrateVerifyKeysFixture(t)
	cmd := newMigrationCLICommand(t)
	writeCoverageFile(t, "origin/member.luxo", fmt.Sprintf(membershipOrigin, membershipUnique))
	if err := runMigrateDiff(cmd, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, cmd, runMigrateUp, nil, 1)
	migrationVerifyExec(t, db, "CREATE INDEX dba_membership_team ON memberships(team_id)")
	assertMigrationCLICommand(t, db, cmd, runMigrateVerify, nil, 1, migrationVerifySuccess)
	const drop = "ALTER TABLE memberships DROP CONSTRAINT " + membershipConstraint
	const add = "ALTER TABLE memberships ADD CONSTRAINT " + membershipConstraint + " UNIQUE "
	for _, wrong := range []string{"(team_id, account_id)", "(team_id)", "(account_id, team_id) DEFERRABLE", "NULLS NOT DISTINCT (account_id, team_id)"} {
		migrationVerifyExec(t, db, drop+"; "+add+wrong)
		assertMigrationCLIVerifyDrift(t, cmd, "unique constraint definition: memberships."+membershipConstraint)
	}
	migrationVerifyExec(t, db, drop+"; CREATE UNIQUE INDEX "+membershipConstraint+" ON memberships(account_id,team_id)")
	assertMigrationCLIVerifyDrift(t, cmd, "missing unique constraint: memberships."+membershipConstraint+" (account_id, team_id)")
	assertMigrationCLIHistory(t, db, 1)
}
