package schema

import (
	"testing"

	"github.com/light-speak/luxo/internal/testdeps"
)

// The compiler and language server consume schema without an HTTP server.
func TestSchemaDoesNotImportHTTP(t *testing.T) {
	testdeps.Excludes(t, "net/http")
}
