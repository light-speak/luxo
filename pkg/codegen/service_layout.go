package codegen

import (
	"fmt"
	"strings"
)

// ServiceLayout maps logical service names to the existing directories of their Go packages.
type ServiceLayout struct {
	directories map[string]string
}

// NewServiceLayout snapshots directory overrides that only differ in case from
// their service names. An empty layout needs no overrides and returns nil.
func NewServiceLayout(overrides map[string]string) (*ServiceLayout, error) {
	if len(overrides) == 0 {
		return nil, nil
	}
	directories := make(map[string]string, len(overrides))
	folded := make(map[string]string, len(overrides))
	for name, directory := range overrides {
		if !validServiceDirectory(name) || !validServiceDirectory(directory) {
			return nil, fmt.Errorf("codegen: invalid Go service directory override %q to %q", name, directory)
		}
		if name == directory || !strings.EqualFold(name, directory) {
			return nil, fmt.Errorf("codegen: Go service directory %q must differ from service %q only in case", directory, name)
		}
		key := strings.ToLower(name)
		if previous, exists := folded[key]; exists {
			return nil, fmt.Errorf("codegen: service directory overrides for %q and %q differ only in case", previous, name)
		}
		folded[key], directories[name] = name, directory
	}
	return &ServiceLayout{directories: directories}, nil
}

func validServiceDirectory(name string) bool {
	if name == "" {
		return false
	}
	// The logical name also forms the prefix of generated Go identifiers.
	for i := range len(name) {
		c := name[i]
		if !(c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || i != 0 && '0' <= c && c <= '9') {
			return false
		}
	}
	switch strings.ToUpper(name) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return false
	}
	return true
}

// Directory returns the Go package directory for a logical service.
func (layout *ServiceLayout) Directory(logical string) string {
	if layout != nil {
		if directory := layout.directories[logical]; directory != "" {
			return directory
		}
	}
	return logical
}
