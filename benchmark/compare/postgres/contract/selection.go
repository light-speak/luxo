package contract

import (
	"errors"
	"strings"
)

var errSelection = errors.New("invalid benchmark field selection")

var postColumns = map[string]string{
	"id": "id", "title": "title", "slug": "slug", "content": "content", "summary": "summary",
	"published": "published", "views": "views", "userId": "user_id", "createdAt": "created_at",
	"updatedAt": "updated_at", "deletedAt": "deleted_at",
}

type Selection struct {
	Fields     []string
	UserFields []string
}

func ParseSelection(input string) (Selection, error) {
	var result Selection
	parts, err := selectionParts(input)
	if err != nil {
		return result, err
	}
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		name, children, nested := strings.Cut(part, "{")
		name = strings.TrimSpace(name)
		if seen[name] {
			return result, errSelection
		}
		seen[name] = true
		if name == "user" {
			if !nested || !strings.HasSuffix(children, "}") {
				return result, errSelection
			}
			result.UserFields, err = parseUserSelection(strings.TrimSuffix(children, "}"))
			if err != nil {
				return result, err
			}
		} else if nested || postColumns[name] == "" {
			return result, errSelection
		}
		result.Fields = append(result.Fields, name)
	}
	return result, nil
}

func selectionParts(input string) ([]string, error) {
	var parts []string
	start, depth := 0, 0
	for i, c := range input {
		switch c {
		case '{':
			depth++
			if depth > 1 {
				return nil, errSelection
			}
		case '}':
			depth--
			if depth < 0 {
				return nil, errSelection
			}
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(input[start:i]))
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, errSelection
	}
	parts = append(parts, strings.TrimSpace(input[start:]))
	for _, part := range parts {
		if part == "" {
			return nil, errSelection
		}
	}
	return parts, nil
}

func parseUserSelection(input string) ([]string, error) {
	fields := strings.Split(input, ",")
	seen := make(map[string]bool, len(fields))
	for i, field := range fields {
		field = strings.TrimSpace(field)
		if (field != "id" && field != "name") || seen[field] {
			return nil, errSelection
		}
		fields[i], seen[field] = field, true
	}
	return fields, nil
}

func (s Selection) Columns() []string {
	columns := make([]string, 0, len(s.Fields))
	hasUserID := false
	for _, field := range s.Fields {
		if field == "user" {
			continue
		}
		columns = append(columns, postColumns[field])
		hasUserID = hasUserID || field == "userId"
	}
	// The relation key is needed for loading, but is not implicitly returned.
	if len(s.UserFields) > 0 && !hasUserID {
		columns = append(columns, "user_id")
	}
	return columns
}

func PostColumn(field string) string { return postColumns[field] }
