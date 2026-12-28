package migrationfile

import (
	"errors"
	"fmt"
	"strings"

	"github.com/light-speak/luxo/internal/sqllex"
)

// ErrManualRollback identifies a DOWN section requiring an explicit data migration.
var ErrManualRollback = errors.New("migration requires manual rollback; use an explicit data migration")

// Section records byte offsets in the original migration file. Header also
// identifies the manual rollback marker when LocateSection returns ErrManualRollback.
type Section struct {
	Header int
	Start  int
	End    int
}

// LocateSection finds the first UP or DOWN section and stops at the next header.
func LocateSection(content, direction string) (Section, error) {
	marker := "-- ====== " + direction + " ======"
	section := Section{Start: -1}
	for i := 0; i < len(content); {
		end := SkipToken(content, i)
		if end == i {
			i++
			continue
		}
		token := content[i:end]
		if strings.HasPrefix(token, "-- ======") && migrationHeaderStartsLine(content, i) {
			if section.Start >= 0 {
				section.End = i
				return section, nil
			}
			if direction == "DOWN" && strings.TrimSpace(token) == "-- ====== MANUAL DOWN ======" {
				return Section{Header: i}, ErrManualRollback
			}
			if strings.TrimSpace(token) == marker {
				section = Section{Header: i, Start: end}
			}
		}
		i = end
	}
	if section.Start >= 0 {
		section.End = len(content)
		return section, nil
	}
	return Section{}, fmt.Errorf("section %s not found", direction)
}

func migrationHeaderStartsLine(content string, index int) bool {
	line := strings.LastIndexAny(content[:index], "\r\n") + 1
	return strings.TrimSpace(content[line:index]) == ""
}

// SkipToken skips a comment, quoted identifier, or SQL literal at index.
func SkipToken(sql string, index int) int {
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
