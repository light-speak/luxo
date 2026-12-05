package main

import (
	"encoding/json"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestExportMatchesRegisteredBenchmarkAPI(t *testing.T) {
	data, err := exportSchema()
	if err != nil {
		t.Fatal(err)
	}
	var got schema.Schema
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.APIs) != 1 {
		t.Fatalf("APIs: %v", got.APIs)
	}
	api := got.APIs["echo"]
	if api == nil || api.ID != 1 || api.Internal || api.ReturnType != "Bytes" || api.ReturnList || api.ReturnNullable {
		t.Fatalf("API: %+v", api)
	}
	if len(api.Params) != 1 || api.Params[0].ID != 1 || api.Params[0].Name != "data" || api.Params[0].Type != schema.FieldBytes {
		t.Fatalf("params: %+v", api.Params)
	}
}
