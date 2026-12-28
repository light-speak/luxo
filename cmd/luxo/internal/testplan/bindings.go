package testplan

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"slices"
)

type contractBinding struct {
	id     string
	digest string
}

// bound copies the inventory before attaching the declared coverage and
// runner-provided contract evidence to each case's inputs.
func (s Snapshot) bound() Snapshot {
	if len(s.Cases) == 0 {
		return s
	}
	var linked map[string][]contractBinding
	if s.Graph != nil {
		for _, contract := range s.Graph.Contracts() {
			binding := contractBinding{contract.ID, s.ContractSources[contract.ID]}
			for _, id := range contract.Tests {
				if _, exists := s.Cases[id]; !exists {
					continue
				}
				if linked == nil {
					linked = make(map[string][]contractBinding)
				}
				linked[id] = append(linked[id], binding)
			}
		}
	}
	s.Cases = maps.Clone(s.Cases)
	for id, test := range s.Cases {
		test.Inputs.binding = bindingDigest(test.Entries, linked[id])
		s.Cases[id] = test
	}
	return s
}

func bindingDigest(entries []string, linked []contractBinding) string {
	sortedEntries := sortedCaseEntries(entries)
	slices.SortFunc(linked, func(a, b contractBinding) int {
		return cmp.Or(cmp.Compare(a.id, b.id), cmp.Compare(a.digest, b.digest))
	})

	// Frame both collections and every string before hashing.
	var storage [256]byte
	encoded := append(storage[:0], "luxo:testplan:binding:v1\x00"...)
	encoded = binary.AppendUvarint(encoded, uint64(len(sortedEntries)))
	for _, entry := range sortedEntries {
		encoded = appendBindingString(encoded, entry)
	}
	encoded = binary.AppendUvarint(encoded, uint64(len(linked)))
	for _, contract := range linked {
		encoded = appendBindingString(encoded, contract.id)
		encoded = appendBindingString(encoded, contract.digest)
	}
	return formatEvidenceDigest(sha256.Sum256(encoded))
}

func appendBindingString(encoded []byte, value string) []byte {
	encoded = binary.AppendUvarint(encoded, uint64(len(value)))
	return append(encoded, value...)
}

func sortedCaseEntries(entries []string) []string {
	if slices.IsSorted(entries) {
		return entries
	}
	sorted := slices.Clone(entries)
	slices.Sort(sorted)
	return sorted
}
