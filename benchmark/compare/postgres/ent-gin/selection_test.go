package main

import (
	"context"
	"encoding/json"
	entapi "entgo.io/ent"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bench-ent/ent"
	"github.com/gin-gonic/gin"
)

func TestSelectedEntOutput(t *testing.T) {
	selection, err := parsePostSelection("id,views,published,summary,user{name}")
	if err != nil {
		t.Fatal(err)
	}
	row := &ent.Post{ID: 7, Content: "not selected", Edges: ent.PostEdges{User: &ent.User{ID: 9, Name: "author"}}}
	data, err := json.Marshal(selection.project(row))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"id":7,"published":false,"summary":null,"user":{"name":"author"},"views":0}` {
		t.Fatalf("body=%s", data)
	}
	if strings.Join(selection.columns(), ",") != "id,views,published,summary,user_id" {
		t.Fatalf("columns=%v", selection.columns())
	}
}

func TestInvalidSelectionDoesNotQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, path := range []string{"/fair/getPost", "/fair/listPosts"} {
		for _, body := range []string{`{}`, `{"$select":"password"}`, `{"$select":"user{name,}"}`} {
			w := httptest.NewRecorder()
			newRouter(nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s status=%d", path, w.Code)
			}
		}
	}
}

func TestProjectedEntRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := ent.NewClient()
	client.Post.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			fields := entapi.QueryFromContext(ctx).Fields
			if strings.Join(fields, ",") != "id,views,published,summary,user_id" {
				t.Errorf("fields=%v", fields)
			}
			return []*ent.Post{{ID: 7, Content: "not selected", Edges: ent.PostEdges{User: &ent.User{ID: 9, Name: "author"}}}}, nil
		})
	}))
	w := httptest.NewRecorder()
	newRouter(client).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/fair/getPost", strings.NewReader(`{"id":7,"$select":"id,views,published,summary,user{name}"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Body.String() != `{"data":{"id":7,"published":false,"summary":null,"user":{"name":"author"},"views":0}}` {
		t.Fatalf("body=%s", w.Body.String())
	}
}

func TestEmptyEntProjection(t *testing.T) {
	selection, err := parsePostSelection("user{name}")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(selection.projectList(nil))
	if err != nil || string(data) != "[]" {
		t.Fatalf("list=%s error=%v", data, err)
	}
	data, err = json.Marshal(selection.project(&ent.Post{}))
	if err != nil || string(data) != `{"user":null}` {
		t.Fatalf("record=%s error=%v", data, err)
	}
}
