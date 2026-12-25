package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/light-speak/luxo/internal/sqllex"
)

type rollbackFile struct {
	path     string
	checksum *string
}

type plannedMigration struct {
	name     string
	sql      string
	checksum string
	digest   string
	mode     migrationMode
}

type migrationMode struct {
	autocommit bool
	index      string
	table      string
}

var errSplitMigration = errors.New("split this section into numbered migration files, with each standalone statement in its own file")

func planPendingFiles(paths []string, withChecksum bool) ([]plannedMigration, error) {
	plan := make([]plannedMigration, 0, len(paths))
	for _, path := range paths {
		migration, err := planMigration(path, "UP", withChecksum, nil)
		if err != nil {
			return nil, migrationPlanError(path, "UP", err)
		}
		plan = append(plan, migration)
	}
	return plan, nil
}

func planRollbackFiles(files []rollbackFile) ([]plannedMigration, error) {
	plan := make([]plannedMigration, 0, len(files))
	for _, file := range files {
		migration, err := planMigration(file.path, "DOWN", false, file.checksum)
		if err != nil {
			return nil, migrationPlanError(file.path, "DOWN", err)
		}
		plan = append(plan, migration)
	}
	return plan, nil
}

func migrationPlanError(path, direction string, err error) error {
	if direction == "DOWN" && errors.Is(err, errSplitMigration) {
		err = fmt.Errorf("%w; for an already applied migration, create new compensating migrations without editing applied files", err)
	}
	return fmt.Errorf("%s: %s: %w", filepath.Base(path), direction, err)
}

func planMigration(path, direction string, withChecksum bool, recordedChecksum *string) (plannedMigration, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return plannedMigration{}, err
	}
	var checksum string
	var sum [sha256.Size]byte
	hashed := withChecksum || recordedChecksum != nil
	if hashed {
		sum = sha256.Sum256(data)
		checksum = hex.EncodeToString(sum[:16])
		if recordedChecksum != nil && *recordedChecksum != checksum {
			return plannedMigration{}, fmt.Errorf("migration file has been modified (checksum mismatch: stored=%s, current=%s)", *recordedChecksum, checksum)
		}
	}
	sql, err := migrationSection(string(data), direction)
	if err != nil {
		return plannedMigration{}, err
	}
	mode, err := planMigrationSQL(sql)
	if err != nil {
		return plannedMigration{}, err
	}
	var digest string
	if mode.autocommit && (withChecksum || direction == "DOWN") {
		if !hashed {
			sum = sha256.Sum256(data)
		}
		digest = hex.EncodeToString(sum[:])
	}
	return plannedMigration{name: filepath.Base(path), sql: sql, checksum: checksum, digest: digest, mode: mode}, nil
}

const migrationSQLWhitespace = " \t\r\n\f\v"

func migrationSection(content, direction string) (string, error) {
	marker := "-- ====== " + direction + " ======"
	body := -1
	for i := 0; i < len(content); {
		end := skipMigrationToken(content, i)
		if end == i {
			i++
			continue
		}
		token := content[i:end]
		if strings.HasPrefix(token, "-- ======") && migrationHeaderStartsLine(content, i) {
			if body >= 0 {
				return strings.Trim(content[body:i], migrationSQLWhitespace), nil
			}
			if direction == "DOWN" && strings.TrimSpace(token) == "-- ====== MANUAL DOWN ======" {
				return "", fmt.Errorf("migration requires manual rollback; use an explicit data migration")
			}
			if strings.TrimSpace(token) == marker {
				body = end
			}
		}
		i = end
	}
	if body >= 0 {
		return strings.Trim(content[body:], migrationSQLWhitespace), nil
	}
	return "", fmt.Errorf("section %s not found", direction)
}

func migrationHeaderStartsLine(content string, index int) bool {
	line := strings.LastIndexAny(content[:index], "\r\n") + 1
	return strings.TrimSpace(content[line:index]) == ""
}

type migrationSQLKind uint8

const (
	migrationSQLComment migrationSQLKind = iota
	migrationSQLTransaction
	migrationSQLAutocommit
	migrationSQLGuardedCreate
	migrationSQLBoundary
)

func planMigrationSQL(sql string) (migrationMode, error) {
	var mode migrationMode
	var statements, firstAutocommit int
	var guarded bool
	for start := 0; start < len(sql); {
		end := migrationStatementEnd(sql, start)
		cursor := migrationTokens{sql: sql[start:end]}
		start = end + 1
		kind := cursor.firstStatementKind()
		if kind == migrationSQLComment {
			continue
		}
		statements++
		if kind == migrationSQLBoundary {
			return migrationMode{}, fmt.Errorf("statement %d controls a transaction boundary managed by Luxo", statements)
		}
		if kind == migrationSQLTransaction || firstAutocommit != 0 {
			continue
		}
		firstAutocommit = statements
		mode.autocommit = true
		guarded = kind == migrationSQLGuardedCreate
		if guarded {
			mode.index, mode.table = cursor.indexTarget()
		}
	}
	if firstAutocommit != 0 && statements > 1 {
		return migrationMode{}, fmt.Errorf("statement %d must run outside a transaction; %w", firstAutocommit, errSplitMigration)
	}
	if guarded && mode.table == "" {
		return migrationMode{}, fmt.Errorf("statement %d: cannot inspect CREATE INDEX CONCURRENTLY IF NOT EXISTS target; use standard PostgreSQL identifiers or remove IF NOT EXISTS", firstAutocommit)
	}
	return mode, nil
}

func migrationStatementEnd(sql string, start int) int {
	cursor := migrationTokens{sql: sql, pos: start}
	if cursor.accept("CREATE") && cursor.acceptRoutineDeclaration() {
		return migrationRoutineStatementEnd(cursor)
	}
	depth := 0
	for i := start; i < len(sql); {
		if next := skipMigrationToken(sql, i); next != i {
			i = next
			continue
		}
		switch sql[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ';':
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return len(sql)
}

// SQL routine bodies end only between child statements. Keywords inside expressions
// (such as CASE ... END) are part of a child statement, even outside parentheses.
func migrationRoutineStatementEnd(cursor migrationTokens) int {
	var parenDepth, atomicDepth int
	routineHeader, childStart := true, false
	for token := cursor.next(); token != ""; token = cursor.next() {
		switch token {
		case "(":
			parenDepth++
			continue
		case ")":
			parenDepth--
			continue
		}
		if parenDepth != 0 {
			continue
		}
		if token == ";" {
			if atomicDepth == 0 {
				return cursor.pos - 1
			}
			routineHeader, childStart = false, true
			continue
		}
		if childStart {
			childStart = false
			if strings.EqualFold(token, "END") && cursor.endsRoutine() {
				atomicDepth--
			}
			routineHeader = strings.EqualFold(token, "CREATE") && cursor.acceptRoutineDeclaration()
			continue
		}
		if routineHeader && strings.EqualFold(token, "BEGIN") && cursor.accept("ATOMIC") {
			atomicDepth++
			routineHeader, childStart = false, true
		}
	}
	return len(cursor.sql)
}

func skipMigrationToken(sql string, index int) int {
	switch sql[index] {
	case '-', '/':
		end, _ := sqllex.SkipComment(sql, index)
		return end
	case '\'', '$':
		end, _ := sqllex.SkipLiteral(sql, index)
		return end
	case '"':
		return sqllex.SkipQuoted(sql, index+1, '"', false)
	default:
		return index
	}
}

type migrationTokens struct {
	sql string
	pos int
}

func (c *migrationTokens) next() string {
	for c.pos < len(c.sql) {
		if end, ok := sqllex.SkipComment(c.sql, c.pos); ok {
			c.pos = end
			continue
		}
		if strings.ContainsRune(migrationSQLWhitespace, rune(c.sql[c.pos])) {
			c.pos++
			continue
		}
		break
	}
	if c.pos == len(c.sql) {
		return ""
	}
	start := c.pos
	if end, ok := sqllex.SkipLiteral(c.sql, start); ok {
		c.pos = end
	} else if c.sql[start] == '"' {
		c.pos = sqllex.SkipQuoted(c.sql, start+1, '"', false)
	} else {
		c.pos++
		if sqllex.IsIdentifierStart(c.sql[start]) {
			for c.pos < len(c.sql) && sqllex.IsIdentifierByte(c.sql[c.pos]) {
				c.pos++
			}
		}
	}
	return c.sql[start:c.pos]
}

func (c *migrationTokens) accept(keyword string) bool {
	start := c.pos
	token := c.next()
	// Every keyword is ASCII. PostgreSQL does not fold Unicode lookalikes.
	if len(token) == len(keyword) && strings.EqualFold(token, keyword) {
		return true
	}
	c.pos = start
	return false
}

func (c *migrationTokens) acceptRoutineDeclaration() bool {
	if c.accept("OR") && !c.accept("REPLACE") {
		return false
	}
	return c.accept("FUNCTION") || c.accept("PROCEDURE")
}

func (c migrationTokens) endsRoutine() bool {
	token := c.next()
	// CREATE FUNCTION allows the legacy WITH (...) option after the body.
	return token == "" || token == ";" || strings.EqualFold(token, "WITH")
}

func (c *migrationTokens) firstStatementKind() migrationSQLKind {
	token := c.next()
	switch {
	case token == "":
		return migrationSQLComment
	case strings.EqualFold(token, "CREATE"):
		c.accept("UNIQUE")
		if c.accept("INDEX") && c.accept("CONCURRENTLY") {
			if c.accept("IF") && c.accept("NOT") && c.accept("EXISTS") {
				return migrationSQLGuardedCreate
			}
			return migrationSQLAutocommit
		}
	case strings.EqualFold(token, "DROP"):
		if c.accept("INDEX") && c.accept("CONCURRENTLY") {
			return migrationSQLAutocommit
		}
	case strings.EqualFold(token, "REINDEX"):
		if c.reindexAutocommit() {
			return migrationSQLAutocommit
		}
	case strings.EqualFold(token, "ALTER"):
		if c.concurrentDetach() {
			return migrationSQLAutocommit
		}
	case strings.EqualFold(token, "BEGIN"), strings.EqualFold(token, "START"),
		strings.EqualFold(token, "COMMIT"), strings.EqualFold(token, "END"), strings.EqualFold(token, "ABORT"):
		return migrationSQLBoundary
	case strings.EqualFold(token, "ROLLBACK"):
		if !c.accept("WORK") {
			c.accept("TRANSACTION")
		}
		if !c.accept("TO") {
			return migrationSQLBoundary
		}
	case strings.EqualFold(token, "PREPARE"):
		if c.accept("TRANSACTION") {
			next := c.next()
			if !strings.EqualFold(next, "AS") && next != "(" {
				return migrationSQLBoundary
			}
		}
	}
	return migrationSQLTransaction
}

func (c *migrationTokens) concurrentDetach() bool {
	if !c.accept("TABLE") {
		return false
	}
	if c.accept("IF") && !c.accept("EXISTS") {
		return false
	}
	if c.accept("ONLY") && c.accept("(") {
		c.skipRelation()
		if !c.accept(")") {
			return false
		}
	} else {
		c.skipRelation()
		c.accept("*")
	}
	if !c.accept("DETACH") || !c.accept("PARTITION") {
		return false
	}
	c.skipRelation()
	return c.accept("CONCURRENTLY")
}

func (c *migrationTokens) indexTarget() (string, string) {
	index := c.next()
	if !migrationIdentifier(index) || !c.accept("ON") {
		return "", ""
	}
	c.accept("ONLY")
	var table strings.Builder
	for {
		part := c.next()
		if !migrationIdentifier(part) {
			return index, ""
		}
		table.WriteString(part)
		if !c.accept(".") {
			break
		}
		table.WriteByte('.')
	}
	if c.accept("USING") && !migrationIdentifier(c.next()) {
		return index, ""
	}
	if !c.accept("(") {
		return index, ""
	}
	return index, table.String()
}

func migrationIdentifier(token string) bool {
	return token != "" && (token[0] == '"' || sqllex.IsIdentifierStart(token[0]))
}

func (c *migrationTokens) skipRelation() {
	c.next()
	for c.accept(".") {
		c.next()
	}
}
