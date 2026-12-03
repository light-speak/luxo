package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"unicode/utf8"
)

const (
	generationJournalStart     = "{\"Format\":3,\"Entries\":"
	generationJournalDirs      = ",\"Directories\":"
	generationJournalEntry     = "{\"Path\":\""
	generationJournalTarget    = "\",\"Destination\":\""
	generationJournalAction    = "\",\"Action\":"
	generationJournalStage     = ",\"Stage\":\""
	generationJournalBackup    = "\",\"Backup\":\""
	generationJournalWitness   = "\",\"Witness\":\""
	generationJournalObjectEnd = "\"}"
	generationJournalFieldMax  = 255
	generationJournalEntryBase = len(generationJournalEntry+generationJournalTarget+generationJournalAction+
		generationJournalStage+generationJournalBackup+generationJournalObjectEnd) + 1 // One action digit.
	generationJournalDirectoryBase = len(generationJournalEntry + generationJournalWitness + generationJournalObjectEnd)
	generationJournalEntryMax      = generationJournalEntryBase + 4*generationJournalFieldMax + 1
	generationJournalDirectoryMax  = generationJournalDirectoryBase + 2*generationJournalFieldMax + 1
	generationJournalBaseMax       = len(generationJournalStart + generationJournalDirs + "nullnull}")
)

const (
	composeJournalStart       = "{\"Format\":3,\"Scope\":\"compose\",\"Entries\":["
	composeJournalEnd         = "],\"Directories\":null}"
	composeJournalEntryStart  = generationJournalEntry
	composeJournalDestination = generationJournalTarget
	composeJournalStage       = generationJournalAction + "0" + generationJournalStage
	composeJournalBackup      = generationJournalBackup
	composeJournalEntryEnd    = generationJournalObjectEnd
	composeJournalFixedEntry  = len(composeJournalEntryStart + composeJournalDestination +
		composeJournalStage + composeJournalBackup + composeJournalEntryEnd)
)

// Keep the established Compose encoder separate from the larger default
// generation journal, whose directories and action values differ.
func marshalGenerationJournal(journal generationJournal, scratch []byte) ([]byte, error) {
	if journal.Scope != "" {
		return marshalComposeGenerationJournal(journal, scratch)
	}
	if journal.Format != generationFormat || !compactGenerationJournalFits(len(journal.Entries), len(journal.Directories)) {
		return marshalGenerationJournalJSON(journal)
	}
	size, ok := compactGenerationJournalSize(journal, generationJournalStart)
	if !ok {
		return marshalGenerationJournalJSON(journal)
	}
	data := generationJournalBuffer(scratch, size)
	data = append(data, generationJournalStart...)
	data = appendCompactJournalEntries(data, journal.Entries)
	data = append(data, generationJournalDirs...)
	data = appendCompactJournalDirectories(data, journal.Directories)
	return append(data, '}'), nil
}

func marshalGenerationJournalJSON(journal generationJournal) ([]byte, error) {
	if journal.Format == generationFormat && generationJournalHasRawPaths(journal) {
		journal = encodeRawGenerationJournalPaths(journal)
	}
	return json.Marshal(journal)
}

func generationJournalHasRawPaths(journal generationJournal) bool {
	return slices.ContainsFunc(journal.Entries, func(entry generationEntry) bool {
		return !utf8.ValidString(entry.Path) || !utf8.ValidString(entry.Destination)
	}) || slices.ContainsFunc(journal.Directories, func(directory generationDirectory) bool {
		return !utf8.ValidString(directory.Path)
	})
}

// Format 4 stores filesystem paths as unpadded base64. JSON encodes other
// fields normally and cannot replace any bytes in these paths during replay.
func encodeRawGenerationJournalPaths(journal generationJournal) generationJournal {
	journal.Format = rawGenerationPathFormat
	journal.Entries = slices.Clone(journal.Entries)
	journal.Directories = slices.Clone(journal.Directories)
	encode := base64.RawStdEncoding.EncodeToString
	for i := range journal.Entries {
		entry := &journal.Entries[i]
		entry.Path = encode([]byte(entry.Path))
		entry.Destination = encode([]byte(entry.Destination))
	}
	for i := range journal.Directories {
		directory := &journal.Directories[i]
		directory.Path = encode([]byte(directory.Path))
	}
	return journal
}

func unmarshalGenerationJournal(data []byte) (generationJournal, error) {
	var journal generationJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		return generationJournal{}, err
	}
	if journal.Format != rawGenerationPathFormat {
		return journal, nil
	}
	if journal.Scope != "" {
		return generationJournal{}, fmt.Errorf("unexpected scope %q for raw generation paths", journal.Scope)
	}
	if err := decodeRawGenerationJournalPaths(&journal); err != nil {
		return generationJournal{}, fmt.Errorf("invalid generation journal path encoding: %w", err)
	}
	return journal, nil
}

func decodeRawGenerationJournalPaths(journal *generationJournal) error {
	for i := range journal.Entries {
		entry := &journal.Entries[i]
		if err := decodeRawGenerationPath(&entry.Path); err != nil {
			return err
		}
		if err := decodeRawGenerationPath(&entry.Destination); err != nil {
			return err
		}
	}
	for i := range journal.Directories {
		if err := decodeRawGenerationPath(&journal.Directories[i].Path); err != nil {
			return err
		}
	}
	return nil
}

func decodeRawGenerationPath(path *string) error {
	decoded, err := base64.RawStdEncoding.Strict().DecodeString(*path)
	if err != nil {
		return err
	}
	*path = string(decoded)
	return nil
}

func generationJournalBuffer(scratch []byte, size int) []byte {
	if size <= cap(scratch) {
		return scratch[:0]
	}
	return make([]byte, 0, size)
}

func compactGenerationJournalFits(entries, directories int) bool {
	// The extra byte in each record's maximum accounts for its separator.
	space := math.MaxInt - generationJournalBaseMax
	return entries <= space/generationJournalEntryMax &&
		directories <= (space-entries*generationJournalEntryMax)/generationJournalDirectoryMax
}

func compactGenerationJournalSize(journal generationJournal, prefix string) (int, bool) {
	size := len(prefix) + len(generationJournalDirs) + 1 +
		generationJournalArraySize(journal.Entries == nil, len(journal.Entries)) +
		generationJournalArraySize(journal.Directories == nil, len(journal.Directories))
	for _, entry := range journal.Entries {
		if entry.Action > removeGeneratedFile ||
			!canAppendComposeJournalString(entry.Path) || !canAppendComposeJournalString(entry.Destination) ||
			!canAppendComposeJournalString(entry.Stage) || !canAppendComposeJournalString(entry.Backup) {
			return 0, false
		}
		size += generationJournalEntryBase + len(entry.Path) + len(entry.Destination) + len(entry.Stage) + len(entry.Backup)
	}
	for _, directory := range journal.Directories {
		if !canAppendComposeJournalString(directory.Path) || !canAppendComposeJournalString(directory.Witness) {
			return 0, false
		}
		size += generationJournalDirectoryBase + len(directory.Path) + len(directory.Witness)
	}
	return size, true
}

func generationJournalArraySize(absent bool, count int) int {
	if absent {
		return len("null")
	}
	return len("[]") + max(count-1, 0)
}

func appendCompactJournalEntries(data []byte, entries []generationEntry) []byte {
	if entries == nil {
		return append(data, "null"...)
	}
	data = append(data, '[')
	for i, entry := range entries {
		if i != 0 {
			data = append(data, ',')
		}
		data = append(data, generationJournalEntry...)
		data = append(data, entry.Path...)
		data = append(data, generationJournalTarget...)
		data = append(data, entry.Destination...)
		data = append(data, generationJournalAction...)
		data = append(data, '0'+byte(entry.Action))
		data = append(data, generationJournalStage...)
		data = append(data, entry.Stage...)
		data = append(data, generationJournalBackup...)
		data = append(data, entry.Backup...)
		data = append(data, generationJournalObjectEnd...)
	}
	return append(data, ']')
}

func appendCompactJournalDirectories(data []byte, directories []generationDirectory) []byte {
	if directories == nil {
		return append(data, "null"...)
	}
	data = append(data, '[')
	for i, directory := range directories {
		if i != 0 {
			data = append(data, ',')
		}
		data = append(data, generationJournalEntry...)
		data = append(data, directory.Path...)
		data = append(data, generationJournalWitness...)
		data = append(data, directory.Witness...)
		data = append(data, generationJournalObjectEnd...)
	}
	return append(data, ']')
}

// A normal Compose journal contains at most three top-level
// replacements. Encode that shape directly while preserving the stock JSON
// representation for all other shapes and strings.
func marshalComposeGenerationJournal(journal generationJournal, scratch []byte) ([]byte, error) {
	if journal.Format != generationFormat || journal.Scope != "compose" || journal.Directories != nil ||
		len(journal.Entries) == 0 || len(journal.Entries) > 3 {
		return json.Marshal(journal)
	}
	size := len(composeJournalStart+composeJournalEnd) + (len(journal.Entries) - 1)
	for _, entry := range journal.Entries {
		if entry.Action != 0 || !canAppendComposeJournalString(entry.Path) ||
			!canAppendComposeJournalString(entry.Destination) || !canAppendComposeJournalString(entry.Stage) ||
			!canAppendComposeJournalString(entry.Backup) {
			return json.Marshal(journal)
		}
		size += composeJournalFixedEntry + len(entry.Path) + len(entry.Destination) + len(entry.Stage) + len(entry.Backup)
	}
	data := generationJournalBuffer(scratch, size)
	data = append(data, composeJournalStart...)
	for i, entry := range journal.Entries {
		if i != 0 {
			data = append(data, ',')
		}
		data = append(data, composeJournalEntryStart...)
		data = append(data, entry.Path...)
		data = append(data, composeJournalDestination...)
		data = append(data, entry.Destination...)
		data = append(data, composeJournalStage...)
		data = append(data, entry.Stage...)
		data = append(data, composeJournalBackup...)
		data = append(data, entry.Backup...)
		data = append(data, composeJournalEntryEnd...)
	}
	return append(data, composeJournalEnd...), nil
}

func canAppendComposeJournalString(value string) bool {
	if len(value) > 255 {
		return false
	}
	for i := range len(value) {
		switch c := value[i]; {
		case c < ' ' || c > '~':
			return false
		case c == '"' || c == '\\' || c == '<' || c == '>' || c == '&':
			return false
		}
	}
	return true
}
