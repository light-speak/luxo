package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

func checkGenerationJournalEncoding(t *testing.T, journal generationJournal) {
	t.Helper()
	want, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	var scratch [256]byte
	for _, buffer := range [][]byte{nil, scratch[:0]} {
		got, err := marshalGenerationJournal(journal, buffer)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("journal = %s, want %s", got, want)
		}
	}
}

func TestGenerationJournalRawPathsRoundTrip(t *testing.T) {
	for _, field := range []struct {
		name string
		path func(*generationJournal) *string
	}{
		{"logical", func(journal *generationJournal) *string { return &journal.Entries[0].Path }},
		{"destination", func(journal *generationJournal) *string { return &journal.Entries[0].Destination }},
		{"directory", func(journal *generationJournal) *string { return &journal.Directories[0].Path }},
	} {
		t.Run(field.name, func(t *testing.T) {
			journal := rawGenerationJournalFixture()
			path := field.path(&journal)
			*path += "-\xff\xfe"
			want := *path
			encoded, err := marshalGenerationJournal(journal, nil)
			if err != nil {
				t.Fatal(err)
			}
			if *path != want {
				t.Fatalf("encoding changed the caller's path to %q", *path)
			}
			decoded, err := unmarshalGenerationJournal(encoded)
			if err != nil || decoded.Format != rawGenerationPathFormat {
				t.Fatalf("decoded format = %d, %v", decoded.Format, err)
			}
			if !slices.Equal(decoded.Entries, journal.Entries) || !slices.Equal(decoded.Directories, journal.Directories) {
				t.Fatalf("decoded paths = %#v, %#v", decoded.Entries, decoded.Directories)
			}
		})
	}
}

func TestGenerationJournalRawPathsRejectMalformedRecords(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*generationJournal)
		want string
	}{
		{"logical", func(j *generationJournal) { j.Entries[0].Path = "?" }, "invalid generation journal path encoding"},
		{"destination", func(j *generationJournal) { j.Entries[0].Destination = "?" }, "invalid generation journal path encoding"},
		{"directory", func(j *generationJournal) { j.Directories[0].Path = "?" }, "invalid generation journal path encoding"},
		{"scope", func(j *generationJournal) { j.Scope = "compose" }, "unexpected scope"},
	} {
		t.Run(test.name, func(t *testing.T) {
			wire := encodeRawGenerationJournalPaths(rawGenerationJournalFixture())
			test.edit(&wire)
			encoded, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			journal, err := unmarshalGenerationJournal(encoded)
			if err == nil || !strings.Contains(err.Error(), test.want) || journal.Entries != nil || journal.Directories != nil {
				t.Fatalf("decoded malformed journal = %+v, %v", journal, err)
			}
		})
	}
}

func TestGenerationJournalRawPathsPreserveExistingFormats(t *testing.T) {
	for _, format := range []int{legacyGenerationFormat, generationFormat} {
		journal := rawGenerationJournalFixture()
		journal.Format = format
		journal.Entries[0].Destination = "目录/状态"
		encoded, err := marshalGenerationJournal(journal, nil)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := unmarshalGenerationJournal(encoded)
		if err != nil || decoded.Format != format || !slices.Equal(decoded.Entries, journal.Entries) {
			t.Fatalf("decoded format-%d journal = %+v, %v", format, decoded, err)
		}
	}
}

func rawGenerationJournalFixture() generationJournal {
	return generationJournal{
		Format:      generationFormat,
		Entries:     []generationEntry{{Path: "luxo.lock", Destination: "state/lock", Stage: ".luxo-stage-lock", Backup: "old-0"}},
		Directories: []generationDirectory{{Path: "state", Witness: ".luxo-stage-directory"}},
	}
}

func TestGenerationSmallJournalUsesCallerBuffer(t *testing.T) {
	journal := generationJournal{Format: generationFormat, Entries: []generationEntry{{
		Path: "luxo.schema.json", Destination: "luxo.schema.json", Stage: ".luxo-stage-schema",
	}}}
	want, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	var scratch [256]byte
	allocs := testing.AllocsPerRun(100, func() {
		got, err := marshalGenerationJournal(journal, scratch[:0])
		if err != nil || !bytes.Equal(got, want) || &got[0] != &scratch[0] {
			t.Fatalf("encoded small journal = %s, %v", got, err)
		}
	})
	if allocs != 0 {
		t.Fatalf("small journal allocated %g times", allocs)
	}
}

func TestGenerationDefaultJournalEncodingMatchesJSONMarshal(t *testing.T) {
	fixture := func() generationJournal {
		return generationJournal{
			Format: generationFormat,
			Entries: []generationEntry{
				{Path: "service/user/resolver/resolver.go", Destination: "service/user/resolver/resolver.go", Action: createGeneratedFile, Stage: ".luxo-stage-first"},
				{Path: "service/user/luxo/old.gen.go", Destination: "service/user/luxo/old.gen.go", Action: removeGeneratedFile, Backup: "old-1"},
				{Path: "luxo.lock", Destination: "state/lock", Action: replaceGeneratedFile, Stage: ".luxo-stage-lock", Backup: "old-2",
					errorContext: "not persisted", stageRecordPath: "not persisted", backupRecordPath: "not persisted"},
			},
			Directories: []generationDirectory{{Path: "service", Witness: ".luxo-stage-parent"}, {Path: "service/user", Witness: ".luxo-stage-child"}},
		}
	}
	for _, sample := range []struct {
		name string
		edit func(*generationJournal)
	}{
		{"ordinary", func(*generationJournal) {}},
		{"nil slices", func(j *generationJournal) { j.Entries, j.Directories = nil, nil }},
		{"nil entries", func(j *generationJournal) { j.Entries = nil }},
		{"nil directories", func(j *generationJournal) { j.Directories = nil }},
		{"empty slices", func(j *generationJournal) { j.Entries, j.Directories = j.Entries[:0], j.Directories[:0] }},
		{"empty entries", func(j *generationJournal) { j.Entries = j.Entries[:0] }},
		{"empty directories", func(j *generationJournal) { j.Directories = j.Directories[:0] }},
		{"path escapes", func(j *generationJournal) { j.Entries[0].Path += "\n" }},
		{"destination escapes", func(j *generationJournal) { j.Entries[0].Destination += "\u2028\u2029" }},
		{"stage escapes", func(j *generationJournal) { j.Entries[0].Stage += "<>&" }},
		{"backup invalid UTF-8", func(j *generationJournal) { j.Entries[0].Backup += "\xff\xfe" }},
		{"directory path escapes", func(j *generationJournal) { j.Directories[0].Path += "\"\\" }},
		{"directory witness Unicode", func(j *generationJournal) { j.Directories[0].Witness += "目录" }},
		{"unknown action", func(j *generationJournal) { j.Entries[0].Action = 255 }},
		{"unknown format", func(j *generationJournal) { j.Format = rawGenerationPathFormat + 1 }},
		{"short bound", func(j *generationJournal) { j.Entries[0].Path = strings.Repeat("a", 255) }},
		{"long field fallback", func(j *generationJournal) { j.Directories[0].Path = strings.Repeat("a", 256) }},
	} {
		t.Run(sample.name, func(t *testing.T) {
			journal := fixture()
			sample.edit(&journal)
			checkGenerationJournalEncoding(t, journal)
		})
	}
	for value := range 256 {
		journal := fixture()
		journal.Directories[0].Witness += string([]byte{byte(value)})
		checkGenerationJournalEncoding(t, journal)
	}
}

func TestCompactGenerationJournalSizeBounds(t *testing.T) {
	maxEntries := (math.MaxInt - generationJournalBaseMax) / generationJournalEntryMax
	maxDirectories := (math.MaxInt - generationJournalBaseMax) / generationJournalDirectoryMax
	if !compactGenerationJournalFits(maxEntries, 0) || !compactGenerationJournalFits(0, maxDirectories) ||
		compactGenerationJournalFits(maxEntries+1, 0) || compactGenerationJournalFits(0, maxDirectories+1) ||
		compactGenerationJournalFits(maxEntries, maxDirectories) {
		t.Fatal("journal size bound admitted an overflow or rejected a safe size")
	}
}

func TestGenerationDefaultJournalAllocatesOnlyResult(t *testing.T) {
	journal := generationJournal{Format: generationFormat}
	for i := range 128 {
		path := fmt.Sprintf("service/mod%03d/luxo/model.gen.go", i)
		stage := fmt.Sprintf(".luxo-stage-AAAAAAAAAAAAAAAAAAAAAAA%03d", i)
		journal.Entries = append(journal.Entries, generationEntry{Path: path, Destination: path, Stage: stage})
		journal.Directories = append(journal.Directories, generationDirectory{Path: fmt.Sprintf("service/mod%03d", i), Witness: stage})
	}
	checkGenerationJournalEncoding(t, journal)
	measure := func(encode func(generationJournal) ([]byte, error)) float64 {
		var result []byte
		allocs := testing.AllocsPerRun(50, func() {
			var err error
			result, err = encode(journal)
			if err != nil {
				t.Fatal(err)
			}
		})
		if len(result) == 0 {
			t.Fatal("journal was not encoded")
		}
		return allocs
	}
	stock := measure(func(journal generationJournal) ([]byte, error) { return json.Marshal(journal) })
	var scratch [256]byte
	current := measure(func(journal generationJournal) ([]byte, error) {
		return marshalGenerationJournal(journal, scratch[:0])
	})
	t.Logf("stock %.2f allocations, current %.2f allocations", stock, current)
	if current > 1 || current >= stock {
		t.Fatalf("default journal used %.2f allocations, want at most one and fewer than stock %.2f", current, stock)
	}
}

func TestGenPersistsExactGenerationJournal(t *testing.T) {
	enterCacheGenerationScratch(t)
	operations := publicationTestOperations(t)
	before := addProjectSnapshot(t)
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareGenerationPublication(t.Context(), root, operations)
		if err != nil {
			return err
		}
		assertGenerationJournalBytesOnDisk(t, root, journal)
		return restoreGenerationPublication(root)
	})
	if err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}

func assertGenerationJournalBytesOnDisk(t *testing.T, root *os.Root, journal generationJournal) {
	t.Helper()
	want, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	got, err := root.ReadFile(journal.transaction.record(generationJournalName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("persisted journal = %s, want %s", got, want)
	}
}
