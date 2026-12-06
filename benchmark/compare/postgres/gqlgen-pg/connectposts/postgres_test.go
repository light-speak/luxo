package connectposts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	contract "luxo-benchmark-contract"
	"luxo-benchmark-contract/check"
	gqlfixture "luxo-benchmark-gqlgen"
	"luxo-benchmark-gqlgen/connectposts"
	"luxo-benchmark-gqlgen/connectposts/connectpostsconnect"
)

type sqlTrace struct{ *check.Observation }

func (trace sqlTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.Query(data.SQL)
	return ctx
}

func (sqlTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type payloadCodec struct {
	contentType string
	marshal     func(proto.Message) ([]byte, error)
	unmarshal   func([]byte, proto.Message) error
}

func TestPostgresContract(t *testing.T) {
	checkPostgresContract(t, payloadCodec{"application/proto", proto.Marshal, proto.Unmarshal})
}

func TestPostgresJSONContract(t *testing.T) {
	checkPostgresContract(t, payloadCodec{"application/json", protojson.Marshal, protojson.Unmarshal})
}

func checkPostgresContract(t *testing.T, codec payloadCodec) {
	t.Helper()
	dsn := os.Getenv("BENCH_TEST_DSN")
	if dsn == "" {
		t.Skip("explicit owned database required")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	observation := new(check.Observation)
	config.ConnConfig.Tracer = sqlTrace{observation}
	config.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	_, handler := connectpostsconnect.NewPostsServiceHandler(connectposts.NewService(&gqlfixture.PGStore{Pool: pool}))
	check.Verify(t, contractHandler(t, check.Network(t, handler), observation, codec), observation)
}

// contractHandler translates only the test oracle. Network records the original
// Protobuf exchange for replay, and timing never includes this adapter.
func contractHandler(t *testing.T, next http.Handler, observation *check.Observation, codec payloadCodec) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var input struct {
			ID int64 `json:"id"`
			contract.ListRequest
		}
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
			t.Fatal(err)
		}
		selection, err := contract.ParseSelection(input.Select)
		if err != nil {
			t.Fatal(err)
		}
		procedure, message := contractMessage(req.URL.Path, input.ID, input.ListRequest, selection)
		payload, err := codec.marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		wire := httptest.NewRequest(http.MethodPost, procedure, bytes.NewReader(payload)).WithContext(req.Context())
		wire.Header.Set("Content-Type", codec.contentType)
		wire.Header.Set("Connect-Protocol-Version", "1")
		response := httptest.NewRecorder()
		next.ServeHTTP(response, wire)
		observation.Body(len(payload), response.Body.Len())
		statements := observation.Snapshot(0, 0).SQL
		verifyColumns(t, selection, statements)
		verifyRelationColumns(t, selection.UserFields, statements)
		w.WriteHeader(response.Code)
		if response.Code != http.StatusOK {
			return
		}
		value, err := semanticResponse(procedure, response.Body.Bytes(), codec.unmarshal)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": value}); err != nil {
			t.Fatal(err)
		}
	})
}

func contractMessage(path string, id int64, input contract.ListRequest, selection contract.Selection) (string, proto.Message) {
	mask := &fieldmaskpb.FieldMask{}
	for _, field := range selection.Fields {
		if field != "user" {
			mask.Paths = append(mask.Paths, field)
		}
	}
	for _, field := range selection.UserFields {
		mask.Paths = append(mask.Paths, "user."+field)
	}
	if path == "/fair/getPost" {
		return connectpostsconnect.PostsServiceGetPostProcedure, &connectposts.GetPostRequest{Id: id, ReadMask: mask}
	}
	message := &connectposts.ListPostsRequest{Page: int32(input.Page), PageSize: int32(input.PageSize), ReadMask: mask}
	for _, filter := range input.Filters {
		message.Filters = append(message.Filters, &connectposts.Filter{Field: filter.Field, Op: filter.Operator, Value: filter.Value})
	}
	for _, sorter := range input.Sorters {
		message.Sorters = append(message.Sorters, &connectposts.Sorter{Field: sorter.Field, Order: sorter.Order})
	}
	return connectpostsconnect.PostsServiceListPostsProcedure, message
}

func verifyColumns(t *testing.T, selection contract.Selection, statements []string) {
	t.Helper()
	for _, query := range statements {
		columns, _, ok := strings.Cut(strings.TrimPrefix(query, "SELECT "), " FROM posts")
		if !ok || columns == "COUNT(*)" {
			continue
		}
		got, want := strings.Split(columns, ", "), selection.Columns()
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("Connect read SQL columns %v, expected %v", got, want)
		}
		return
	}
	t.Fatal("missing primary post query")
}

func verifyRelationColumns(t *testing.T, fields, statements []string) {
	t.Helper()
	want := "id"
	if slices.Contains(fields, "name") {
		want += ", name"
	}
	for _, query := range statements {
		columns, _, userQuery := strings.Cut(strings.TrimPrefix(query, "SELECT "), " FROM users")
		if userQuery && (len(fields) == 0 || columns != want) {
			t.Fatalf("unexpected user columns %q for projection %v", columns, fields)
		}
	}
}

func semanticResponse(procedure string, payload []byte, unmarshal func([]byte, proto.Message) error) (map[string]any, error) {
	if procedure == connectpostsconnect.PostsServiceGetPostProcedure {
		post := new(connectposts.Post)
		if err := unmarshal(payload, post); err != nil {
			return nil, err
		}
		return semanticPost(post), nil
	}
	page := new(connectposts.ListPostsResponse)
	if err := unmarshal(payload, page); err != nil {
		return nil, err
	}
	items := make([]map[string]any, len(page.Items))
	for i, post := range page.Items {
		items[i] = semanticPost(post)
	}
	return map[string]any{"items": items, "page": page.Page, "pageSize": page.PageSize, "total": page.Total}, nil
}

func semanticPost(post *connectposts.Post) map[string]any {
	out := make(map[string]any)
	putSelected(out, "id", post.Id)
	putSelected(out, "title", post.Title)
	putSelected(out, "slug", post.Slug)
	putSelected(out, "content", post.Content)
	putSelected(out, "published", post.Published)
	putSelected(out, "views", post.Views)
	if post.Summary != nil {
		out["summary"] = post.Summary.Value
	}
	if post.User != nil {
		user := make(map[string]any)
		putSelected(user, "id", post.User.Id)
		putSelected(user, "name", post.User.Name)
		out["user"] = user
	}
	return out
}

func putSelected[T any](output map[string]any, name string, value *T) {
	if value != nil {
		output[name] = *value
	}
}
