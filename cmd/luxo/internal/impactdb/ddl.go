package impactdb

import "maps"

// Recognize explicit targets in PostgreSQL DDL emitted by Luxo. The remaining
// statements may also matter, but their effects require evidence beyond this index.
func (m *migrationSQL) inspect(statement sqlTokens) {
	if len(statement) == 0 {
		return
	}
	line := statement[0].line
	if m.opaque {
		m.unresolved(line, "statement follows SQL with unresolved effects")
		return
	}
	var resolved bool
	switch {
	case statement.starts("create", "table"):
		resolved = m.createTable(statement[2:])
	case statement.starts("alter", "table"):
		resolved = m.alterTable(statement[2:])
	case statement.starts("drop", "table"):
		resolved = m.dropTable(statement[2:], line)
	case statement.starts("create", "index"), statement.starts("create", "unique", "index"):
		resolved = m.createIndex(statement[1:].skip("unique")[1:], line)
	case statement.starts("drop", "index"):
		m.unresolved(line, "index name does not establish column identity")
		return
	default:
		// An unsupported statement may contain a routine body or change name
		// resolution. Do not identify subsequent targets in this section.
		m.opaque = true
	}
	if !resolved {
		m.unresolved(line, "migration statement target or effect is unresolved")
	}
}

func (m migrationSQL) table(tokens sqlTokens) (*tableColumns, sqlTokens, bool) {
	if len(tokens) == 0 || len(tokens) > 1 && tokens[1].isSymbol(".") {
		return nil, nil, false
	}
	name := tokens[0].identifier()
	if name == "" {
		return nil, nil, false
	}
	table := m.index.tables[name]
	if table != nil && m.module != "" && table.module != m.module {
		table = nil
	}
	return table, tokens[1:], true
}

func (m *migrationSQL) createTable(tokens sqlTokens) bool {
	table, rest, valid := m.table(tokens.skip("if", "not", "exists"))
	parts := parenthesized(rest)
	if !valid || parts == nil {
		return false
	}
	return visitParts(parts, func(part sqlTokens) bool {
		if len(part) < 2 || part[0].identifier() == "" || part[1].identifier() == "" || tableClause(part) {
			return false
		}
		m.column(table, part[0], part[0].line)
		return true
	})
}

func tableClause(tokens sqlTokens) bool {
	return tokens.starts("constraint") || tokens.starts("primary") || tokens.starts("unique") ||
		tokens.starts("check") || tokens.starts("foreign") || tokens.starts("exclude") || tokens.starts("like")
}

func (m *migrationSQL) dropTable(tokens sqlTokens, line int) bool {
	table, rest, valid := m.table(tokens.skip("if", "exists"))
	if !valid || len(rest.skip("restrict")) != 0 {
		return false
	}
	if table == nil {
		return true
	}
	if m.reference {
		for name := range table.columns {
			m.noteReference(table, name, line)
		}
		return true
	}
	columns := m.activeColumns(table)
	if len(columns) == 0 {
		return false
	}
	site := Site{m.file, line, m.direction}
	for name, history := range columns {
		noteColumnSite(table, name, history, site)
	}
	clear(columns)
	return true
}

func (m *migrationSQL) alterTable(tokens sqlTokens) bool {
	table, rest, valid := m.table(tokens.skip("if", "exists").skip("only"))
	if !valid {
		return false
	}
	return visitParts(rest, func(part sqlTokens) bool {
		return m.alterAction(table, part)
	})
}

func (m *migrationSQL) alterAction(table *tableColumns, part sqlTokens) bool {
	line := part[0].line
	switch {
	case part.starts("add", "column"):
		tokens := part[2:].skip("if", "not", "exists")
		return len(tokens) >= 2 && tokens[1].identifier() != "" && m.column(table, tokens[0], line)
	case part.starts("alter", "column"):
		action := part[2:]
		if len(action) < 3 || !action[1:].starts("type") && !action[1:].starts("set") && !action[1:].starts("drop") {
			return false
		}
		return m.column(table, action[0], line)
	case part.starts("drop", "column"):
		tokens := part[2:].skip("if", "exists")
		return len(tokens) > 0 && len(tokens[1:].skip("restrict")) == 0 && m.dropColumn(table, tokens[0], line)
	case part.starts("rename", "column"):
		return len(part) == 5 && part[3:].starts("to") && m.renameColumn(table, part[2], part[4], line)
	case part.starts("add", "constraint"):
		return len(part) > 4 && part[2].identifier() != "" && part[3:].starts("unique") &&
			m.columnList(table, parenthesized(part[4:]), line)
	default:
		return false
	}
}

func (m *migrationSQL) createIndex(tokens sqlTokens, line int) bool {
	head := tokens.skip("concurrently").skip("if", "not", "exists")
	if len(head) < 3 || head[0].identifier() == "" || !head[1:].starts("on") {
		return false
	}
	table, rest, valid := m.table(head[2:].skip("only"))
	if !valid {
		return false
	}
	method := ""
	if len(rest) >= 2 && rest.starts("using") {
		method, rest = rest[1].identifier(), rest[2:]
		if method == "" {
			return false
		}
	}
	columns := parenthesized(rest)
	if method == "gin" {
		if column, ok := searchIndexColumn(columns); ok {
			return m.column(table, column, line)
		}
	}
	return m.columnList(table, columns, line)
}

func searchIndexColumn(tokens sqlTokens) (sqlToken, bool) {
	if qualifiedSQLName(tokens, "to_tsvector") {
		tokens = tokens[2:]
	}
	if !tokens.starts("to_tsvector") {
		return sqlToken{}, false
	}
	args := parenthesized(tokens[1:])
	if len(args) < 3 || args[0].kind != literal {
		return sqlToken{}, false
	}
	column := args[1:]
	if len(column) >= 3 && column[0].isSymbol(":") && column[1].isSymbol(":") {
		cast := column[2:]
		if !qualifiedSQLName(cast, "regconfig") {
			return sqlToken{}, false
		}
		column = cast[3:]
	}
	if len(column) != 2 || !column[0].isSymbol(",") || column[1].identifier() == "" {
		return sqlToken{}, false
	}
	return column[1], true
}

func qualifiedSQLName(tokens sqlTokens, name string) bool {
	return len(tokens) >= 3 && tokens.starts("pg_catalog") && tokens[1].isSymbol(".") && tokens[2:].starts(name)
}

func parenthesized(tokens sqlTokens) sqlTokens {
	if len(tokens) >= 2 && tokens[0].isSymbol("(") && tokens[len(tokens)-1].isSymbol(")") {
		return tokens[1 : len(tokens)-1]
	}
	return nil
}

func visitParts(tokens sqlTokens, visit func(sqlTokens) bool) bool {
	if len(tokens) == 0 {
		return false
	}
	start, parens, brackets := 0, 0, 0
	valid := true
	for i, token := range tokens {
		switch {
		case token.isSymbol("("):
			parens++
		case token.isSymbol(")"):
			parens--
		case token.isSymbol("["):
			brackets++
		case token.isSymbol("]"):
			brackets--
		case token.isSymbol(",") && parens == 0 && brackets == 0:
			if start == i {
				return false
			}
			valid = visit(tokens[start:i]) && valid
			start = i + 1
		}
		if parens < 0 || brackets < 0 {
			return false
		}
	}
	if parens != 0 || brackets != 0 || start == len(tokens) {
		return false
	}
	return visit(tokens[start:]) && valid
}

func (m *migrationSQL) columnList(table *tableColumns, tokens sqlTokens, line int) bool {
	if len(tokens)%2 == 0 {
		return false
	}
	for i, token := range tokens {
		if i%2 == 0 && token.identifier() == "" || i%2 == 1 && !token.isSymbol(",") {
			return false
		}
	}
	for i := 0; i < len(tokens); i += 2 {
		m.column(table, tokens[i], line)
	}
	return true
}

func (m *migrationSQL) column(table *tableColumns, token sqlToken, line int) bool {
	name := token.identifier()
	if name == "" {
		return false
	}
	if table != nil {
		if m.reference {
			m.noteReference(table, name, line)
			return true
		}
		columns := m.activeColumns(table)
		history := columns[name]
		if history == nil {
			history = &columnHistory{rollbackOnly: m.direction == sectionDown}
			columns[name] = history
		}
		noteColumnSite(table, name, history, Site{m.file, line, m.direction})
	}
	return true
}

func (m migrationSQL) noteReference(table *tableColumns, name string, line int) {
	if !table.hasColumn(name) {
		return
	}
	if table.references == nil {
		table.references = make(map[string][]Site)
	}
	table.references[name] = appendSite(table.references[name], Site{m.file, line, m.direction})
}

func noteColumnSite(table *tableColumns, name string, history *columnHistory, site Site) {
	history.sites = appendSite(history.sites, site)
	if history.rollbackOnly && table.hasColumn(name) {
		table.columns[name] = appendSite(table.columns[name], site)
	}
}

func appendSite(sites []Site, site Site) []Site {
	if len(sites) == 0 || sites[len(sites)-1] != site {
		return append(sites, site)
	}
	return sites
}

func (m *migrationSQL) dropColumn(table *tableColumns, token sqlToken, line int) bool {
	if !m.column(table, token, line) {
		return false
	}
	if table != nil && !m.reference {
		delete(m.activeColumns(table), token.identifier())
	}
	return true
}

func (m *migrationSQL) renameColumn(table *tableColumns, old, next sqlToken, line int) bool {
	from, to := old.identifier(), next.identifier()
	if from == "" || to == "" || from == to {
		return false
	}
	if table == nil {
		return true
	}
	if m.reference {
		m.noteReference(table, from, line)
		m.noteReference(table, to, line)
		return true
	}
	columns := m.activeColumns(table)
	if columns[to] != nil {
		return false
	}
	m.column(table, old, line)
	columns[to] = columns[from]
	delete(columns, from)
	return m.column(table, next, line)
}

// DOWN tracks the alternate sequence of names without mutating the forward mapping.
func (m *migrationSQL) activeColumns(table *tableColumns) map[string]*columnHistory {
	if m.direction != sectionDown {
		if table.active == nil {
			table.active = make(map[string]*columnHistory)
		}
		return table.active
	}
	if m.rollback == nil {
		m.rollback = make(map[*tableColumns]map[string]*columnHistory)
	}
	columns := m.rollback[table]
	if columns == nil {
		columns = make(map[string]*columnHistory, len(table.active))
		maps.Copy(columns, table.active)
		m.rollback[table] = columns
	}
	return columns
}
