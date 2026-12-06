// Package check verifies benchmark fixture semantics without measuring performance.
package check

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func Verify(t *testing.T, handler http.Handler, observations ...*Observation) {
	t.Helper()
	selected := cases
	switch mode := os.Getenv("BENCH_TEST_DATASET"); mode {
	case "", "small":
	case "large":
		selected = largeCases(t, false)
	case "mixed":
		selected = largeCases(t, true)
	default:
		t.Fatalf("unknown dataset %q", mode)
	}
	for _, tc := range selected {
		t.Run(tc.name, func(t *testing.T) {
			for _, observation := range observations {
				observation.Reset()
			}
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.request))
			request = request.WithContext(context.WithValue(request.Context(), caseKey{}, tc.name))
			handler.ServeHTTP(response, request)
			for _, observation := range observations {
				snapshot := observation.Snapshot(len(tc.request), response.Body.Len())
				if (tc.name == "projected list" || tc.name == "wide list" || tc.name == "last page") && len(snapshot.SQL) != 3 {
					t.Errorf("expected main/count/batched users, got %d SQL", len(snapshot.SQL))
				}
				if tc.name == "empty" && len(snapshot.SQL) != 2 {
					t.Errorf("empty list: expected count and post query only, got %d SQL statements", len(snapshot.SQL))
				}
				report, err := json.Marshal(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("CONTRACT_OBSERVATION %s", report)
			}
			if response.Code != tc.status {
				t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
			}
			if tc.response == "" {
				return
			}
			got, want := decode(t, response.Body.String()), decode(t, tc.response)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("response mismatch: got %d bytes, want %d bytes; got prefix=%.512s", response.Body.Len(), len(tc.response), response.Body.String())
			}
		})
	}
}

func decode(t *testing.T, input string) any {
	t.Helper()
	var value any
	decoder := json.NewDecoder(strings.NewReader(input))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

type testCase struct {
	name, path, request, response string
	status                        int
}

var cases = []testCase{
	{"get projection", "/fair/getPost", `{"id":1,"$select":"id,title,views,published,summary,user{name}"}`, `{"data":{"id":1,"title":"alpha","views":0,"published":false,"summary":null,"user":{"name":"alice"}}}`, 200},
	{"precise values", "/fair/getPost", `{"id":2,"$select":"id,views,user{id,name}"}`, `{"data":{"id":2,"views":9007199254740993,"user":{"id":20,"name":"bob"}}}`, 200},
	{"precise id", "/fair/getPost", `{"id":9007199254740993,"$select":"id"}`, `{"data":{"id":9007199254740993}}`, 200},
	{"deleted", "/fair/getPost", `{"id":3,"$select":"id"}`, "", 404},
	{"missing", "/fair/getPost", `{"id":4,"$select":"id"}`, "", 404},
	{"stable page", "/fair/listPosts", `{"pageSize":2,"$select":"id,user{name}","$sorters":[{"field":"title","order":"asc"}]}`, `{"data":{"items":[{"id":1,"user":{"name":"alice"}},{"id":2,"user":{"name":"bob"}}],"total":3,"page":1,"pageSize":2}}`, 200},
	{"next page", "/fair/listPosts", `{"page":2,"pageSize":2,"$select":"id","$sorters":[{"field":"title","order":"asc"}]}`, `{"data":{"items":[{"id":9007199254740993}],"total":3,"page":2,"pageSize":2}}`, 200},
	{"boolean ne", "/fair/listPosts", `{"$select":"id","$filters":[{"field":"published","op":"ne","value":"false"}]}`, `{"data":{"items":[{"id":2}],"total":1,"page":1,"pageSize":20}}`, 200},
	{"int ne", "/fair/listPosts", `{"$select":"id","$filters":[{"field":"id","op":"ne","value":"1"}]}`, `{"data":{"items":[{"id":2},{"id":9007199254740993}],"total":2,"page":1,"pageSize":20}}`, 200},
	{"contains", "/fair/listPosts", `{"$select":"id","$filters":[{"field":"title","op":"contains","value":"alph"}]}`, `{"data":{"items":[{"id":1},{"id":2}],"total":2,"page":1,"pageSize":20}}`, 200},
	{"empty", "/fair/listPosts", `{"$select":"id,user{name}","$filters":[{"field":"title","op":"eq","value":"missing"}]}`, `{"data":{"items":[],"total":0,"page":1,"pageSize":20}}`, 200},
}

type caseKey struct{}
