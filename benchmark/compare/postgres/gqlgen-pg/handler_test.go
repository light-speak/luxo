package gqlfixture

import (
	"bytes"
	"context"
	"encoding/json"
	contract "luxo-benchmark-contract"
	"luxo-benchmark-gqlgen/model"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeStore struct {
	mu        sync.Mutex
	fields    []string
	users     []int64
	calls     int
	namePlans []bool
}

func (s *fakeStore) Get(ctx context.Context, id int64, fields []string) (*model.Post, error) {
	s.fields = fields
	return &model.Post{ID: id, Views: 9007199254740993}, nil
}
func (s *fakeStore) List(ctx context.Context, r contract.ListRequest, fields []string) (*model.PostPage, error) {
	s.fields = fields
	return &model.PostPage{Items: []*model.Post{{ID: 1, UserID: 9}, {ID: 2, UserID: 9}, {ID: 3, UserID: 10}}, Total: 3, Page: r.Page, PageSize: r.PageSize}, nil
}
func (s *fakeStore) Users(ctx context.Context, keys []int64, withName bool) ([]*model.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.namePlans = append(s.namePlans, withName)
	s.users = append(s.users, keys...)
	out := make([]*model.User, len(keys))
	for i, key := range keys {
		out[i] = &model.User{ID: key}
		if withName {
			out[i].Name = "name"
		}
	}
	return out, nil
}

func TestGraphQLPrecision(t *testing.T) {
	s := &fakeStore{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ getPost(id: 9007199254740993) { id views } }"}`))
	r.Header.Set("Content-Type", "application/json")
	NewHandler(s).ServeHTTP(w, r)
	if w.Code != 200 || w.Body.String() != `{"data":{"getPost":{"id":9007199254740993,"views":9007199254740993}}}` {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestGraphQLBatchAndFragment(t *testing.T) {
	s := &fakeStore{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ listPosts { items { ...Fields } total page pageSize } } fragment Fields on Post { renamed: id user { name } }"}`))
	r.Header.Set("Content-Type", "application/json")
	NewHandler(s).ServeHTTP(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"errors"`) || !strings.Contains(w.Body.String(), `"renamed":3`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if s.calls != 1 || len(s.users) != 2 {
		t.Fatalf("user batches=%d keys=%v", s.calls, s.users)
	}
	if len(s.fields) != 2 || s.fields[0] != "id" || s.fields[1] != "user" {
		t.Fatal(s.fields)
	}
}

func TestGraphQLSkippedRelation(t *testing.T) {
	s := &fakeStore{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ listPosts { items { id user @skip(if:true) { name } } } }"}`))
	r.Header.Set("Content-Type", "application/json")
	NewHandler(s).ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), `"errors"`) || s.calls != 0 || len(s.fields) != 1 || s.fields[0] != "id" {
		t.Fatal(w.Body.String(), s.fields, s.calls)
	}
}

func TestGraphQLInvalidControlsBeforeStore(t *testing.T) {
	for _, query := range []string{
		`{ listPosts(pageSize:101) { total } }`,
		`{ listPosts(filters:[{field:"missing",op:"eq",value:"1"}]) { total } }`,
	} {
		s := &fakeStore{}
		body, err := json.Marshal(map[string]string{"query": query})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		NewHandler(s).ServeHTTP(w, r)
		if !strings.Contains(w.Body.String(), `"errors"`) || s.fields != nil {
			t.Fatal(w.Body.String(), s.fields)
		}
	}
}

func TestGraphQLUserProjection(t *testing.T) {
	for _, tc := range []struct {
		fields string
		name   bool
	}{{"user { id }", false}, {"user { name }", true}, {"a: user { id } b: user { name }", true}} {
		s := &fakeStore{}
		body, _ := json.Marshal(map[string]string{"query": "{ listPosts { items { " + tc.fields + " } } }"})
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		NewHandler(s).ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), `"errors"`) {
			t.Fatal(w.Body.String())
		}
		for _, plan := range s.namePlans {
			if !tc.name && plan {
				t.Fatal("unrequested name column")
			}
		}
		if tc.name && !strings.Contains(w.Body.String(), `"name":"name"`) {
			t.Fatal("narrow cached user hid name", w.Body.String())
		}
	}
}
