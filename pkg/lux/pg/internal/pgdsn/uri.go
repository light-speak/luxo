package pgdsn

import "strings"

// PreserveURIQuerySpaces keeps the existing interpretation of Go URL query
// encoding when passing connection strings to newer pgx versions.
func PreserveURIQuerySpaces(dsn string) string {
	if !strings.Contains(dsn, "+") || !(strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")) {
		return dsn
	}
	start := strings.IndexAny(dsn, "?#")
	if start < 0 || dsn[start] != '?' {
		return dsn
	}
	start++
	query, fragment, hasFragment := strings.Cut(dsn[start:], "#")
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
	if hasFragment {
		result.WriteByte('#')
		result.WriteString(fragment)
	}
	return result.String()
}
