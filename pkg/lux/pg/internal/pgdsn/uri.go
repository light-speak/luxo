package pgdsn

import "strings"

// NormalizeURI preserves Go URL query spaces and discards the URI fragment
// before passing a connection string to pgx. Keyword DSNs are unchanged.
func NormalizeURI(dsn string) string {
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return dsn
	}
	dsn, _, _ = strings.Cut(dsn, "#")
	start := strings.IndexByte(dsn, '?') + 1
	if start == 0 {
		return dsn
	}
	query := dsn[start:]
	count := strings.Count(query, "+")
	if count == 0 {
		return dsn
	}

	var result strings.Builder
	result.Grow(len(dsn) + count*2)
	result.WriteString(dsn[:start])
	for index := strings.IndexByte(query, '+'); index >= 0; index = strings.IndexByte(query, '+') {
		result.WriteString(query[:index])
		result.WriteString("%20")
		query = query[index+1:]
	}
	result.WriteString(query)
	return result.String()
}
