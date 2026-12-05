package gqlfixture

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	contract "luxo-benchmark-contract"
	"luxo-benchmark-contract/check"
)

type queryTrace struct{ observation *check.Observation }

func (q queryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	q.observation.Query(d.SQL)
	return ctx
}
func (q queryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPostgresContract(t *testing.T) {
	dsn := os.Getenv("BENCH_TEST_DSN")
	if dsn == "" {
		t.Skip("explicit owned database required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	observation := new(check.Observation)
	cfg.ConnConfig.Tracer = queryTrace{observation}
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	handler := NewHandler(&PGStore{Pool: pool})
	check.Verify(t, contractAdapter(t, check.Network(t, handler), observation), observation)
}

// Correctness adapter only; timed requests replay the actual GraphQL exchange.
func contractAdapter(t *testing.T, next http.Handler, observation *check.Observation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ID int64 `json:"id"`
			contract.ListRequest
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Fatal(err)
		}
		fields, err := contract.ParseSelection(input.Select)
		if err != nil {
			t.Fatal(err)
		}
		selected := make([]string, 0, len(fields.Fields))
		for _, field := range fields.Fields {
			if field == "user" {
				selected = append(selected, "user { "+strings.Join(fields.UserFields, " ")+" }")
			} else {
				selected = append(selected, field)
			}
		}
		name := strings.TrimPrefix(r.URL.Path, "/fair/")
		query := "query($id:Int64!) { getPost(id:$id) { " + strings.Join(selected, " ") + " } }"
		variables := map[string]any{"id": input.ID}
		if name == "listPosts" {
			if err := input.NormalizePage(); err != nil {
				t.Fatal(err)
			}
			query = "query($page:Int!,$size:Int!,$filters:[FilterInput!],$sorters:[SorterInput!]) { listPosts(page:$page,pageSize:$size,filters:$filters,sorters:$sorters) { items { " + strings.Join(selected, " ") + " } total page pageSize } }"
			variables = map[string]any{"page": input.Page, "size": input.PageSize, "filters": input.Filters, "sorters": input.Sorters}
		}
		body, err := json.Marshal(struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}{query, variables})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body)).WithContext(r.Context())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, req)
		observation.Body(len(body), rec.Body.Len())
		var envelope struct {
			Data   map[string]json.RawMessage `json:"data"`
			Errors json.RawMessage            `json:"errors"`
		}
		if err = json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if len(envelope.Errors) > 0 {
			t.Fatalf("GraphQL error: %s", rec.Body.String())
		}
		value := envelope.Data[name]
		if bytes.Equal(value, []byte("null")) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if len(value) == 0 {
			t.Fatal("missing GraphQL data")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(append(append([]byte(`{"data":`), value...), '}'))
	})
}

func TestUserIDSQLProjection(t *testing.T) {
	dsn := os.Getenv("BENCH_TEST_DSN")
	if dsn == "" {
		t.Skip("explicit owned database required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	observation := new(check.Observation)
	cfg.ConnConfig.Tracer = queryTrace{observation}
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ getPost(id:1) { user { id } } }"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	NewHandler(&PGStore{Pool: pool}).ServeHTTP(rec, req)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"errors"`) {
		t.Fatal(rec.Body.String())
	}
	report := observation.Snapshot(0, 0)
	if len(report.SQL) != 2 || report.SQL[1] != "SELECT id FROM users WHERE id = ANY($1)" {
		t.Fatal(report.SQL)
	}
}
