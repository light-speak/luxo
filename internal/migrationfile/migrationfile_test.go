package migrationfile

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestCompareUsesNaturalBasenameOrder(t *testing.T) {
	want := []string{
		"migrations/001_initial.sql", "migrations/2_drop.sql", "migrations/10_restore.sql",
		"migrations/20261227_009.sql", "migrations/20261227_010.sql",
		"migrations/20261228_0001.sql", "migrations/20261228_01.sql",
		"migrations/20261228_1.sql", "migrations/20261228_1000000000000000000000000.sql",
		"migrations/20261228_9999999999999999999999999.sql",
	}
	actual := slices.Clone(want)
	slices.Reverse(actual)
	slices.SortFunc(actual, Compare)
	if !slices.Equal(actual, want) {
		t.Fatalf("ordered paths = %v, want %v", actual, want)
	}
	if Compare("first/002_same.sql", "second/002_same.sql") != 0 {
		t.Fatal("directories changed basename order")
	}
	for _, pair := range [][2]string{{"a.sql", "b.sql"}, {"a", "ax"}} {
		if Compare(pair[0], pair[1]) >= 0 || Compare(pair[1], pair[0]) <= 0 {
			t.Errorf("expected %q before %q", pair[0], pair[1])
		}
	}
}

func TestLocateSectionReturnsOriginalOffsets(t *testing.T) {
	const firstUp = "  -- ====== UP ======\r\n"
	const secondUp = "-- ====== UP ======\r\n"
	const firstDown = "-- ====== DOWN ======\r\n"
	const manual = "-- ====== MANUAL DOWN ======"
	const upSQL = "SELECT \"a--;\", 'up'; -- ====== DOWN ======\r\n"
	const downSQL = "SELECT 'down';\r\n"
	source := "SELECT $name$\r\n-- ====== UP ======\r\n$name$;\r\n" +
		"/*\r\n-- ====== UP ======\r\n*/\r\n" + firstUp + upSQL +
		secondUp + "SELECT 'later';\r\n" + firstDown + downSQL + manual
	for _, sample := range []struct{ direction, header, sql string }{
		{"UP", strings.TrimLeft(firstUp, " "), upSQL},
		{"DOWN", firstDown, downSQL},
	} {
		t.Run(sample.direction, func(t *testing.T) {
			section, err := LocateSection(source, sample.direction)
			if err != nil {
				t.Fatal(err)
			}
			start := strings.Index(source, sample.sql)
			want := Section{Header: start - len(sample.header), Start: start - 1, End: start + len(sample.sql)}
			if section != want || strings.TrimSpace(source[section.Start:section.End]) != strings.TrimSpace(sample.sql) {
				t.Fatalf("%s section = %+v, want %+v", sample.direction, section, want)
			}
		})
	}
}

func TestLocateSectionMissingEmptyAndManualRollback(t *testing.T) {
	const header = "-- ====== MANUAL DOWN ======"
	const up = "-- ====== UP ======\nSELECT 1;\n"
	source := up + header + "\nSELECT 2;\n-- ====== DOWN ======\nSELECT 3;"
	section, err := LocateSection(source, "DOWN")
	if !errors.Is(err, ErrManualRollback) || section.Header != len(up) {
		t.Fatalf("manual rollback = %+v, %v", section, err)
	}
	section, err = LocateSection(up, "UP")
	if err != nil || section.End != len(up) || strings.TrimSpace(up[section.Start:section.End]) != "SELECT 1;" {
		t.Fatalf("UP section at end of file = %+v, %v", section, err)
	}
	const empty = "-- ====== DOWN ======"
	section, err = LocateSection(empty, "DOWN")
	if err != nil || section.Start != len(empty) || section.End != len(empty) {
		t.Fatalf("empty DOWN section = %+v, %v", section, err)
	}
	if _, err := LocateSection(empty, "UP"); err == nil || err.Error() != "section UP not found" {
		t.Fatalf("missing UP section = %v", err)
	}
}
