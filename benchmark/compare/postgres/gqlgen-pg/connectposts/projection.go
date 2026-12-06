package connectposts

import (
	"fmt"
	"slices"
)

var postScalarFields = []string{"id", "title", "slug", "content", "summary", "published", "views"}

type readProjection struct {
	scalars          map[string]bool
	userID, userName bool
}

func parseReadMask(paths []string) (readProjection, error) {
	projection := readProjection{scalars: make(map[string]bool, len(postScalarFields))}
	if len(paths) == 0 {
		for _, field := range postScalarFields {
			projection.scalars[field] = true
		}
		projection.userID, projection.userName = true, true
		return projection, nil
	}
	for _, path := range paths {
		switch path {
		case "user":
			projection.userID, projection.userName = true, true
		case "user.id":
			projection.userID = true
		case "user.name":
			projection.userName = true
		default:
			if !slices.Contains(postScalarFields, path) {
				return readProjection{}, fmt.Errorf("unsupported read mask path %q", path)
			}
			projection.scalars[path] = true
		}
	}
	return projection, nil
}

func (p readProjection) postFields() []string {
	fields := make([]string, 0, len(p.scalars)+1)
	// Stable column order keeps equivalent masks on the same prepared query.
	for _, field := range postScalarFields {
		if p.scalars[field] {
			fields = append(fields, field)
		}
	}
	if p.userID || p.userName {
		fields = append(fields, "user")
	}
	return fields
}
