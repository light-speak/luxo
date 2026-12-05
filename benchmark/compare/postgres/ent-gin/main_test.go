package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bench-ent/ent"
	entapi "entgo.io/ent"
	"github.com/gin-gonic/gin"
)

func TestMalformedRequestDoesNotQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, path := range []string{"/fair/getPost", "/fair/listPosts"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			newRouter(nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader("{")))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%d", w.Code)
			}
		})
	}
}

func TestCanceledQueryDoesNotReturnSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	driver, err := openDriver("host=127.0.0.1 port=1 user=test dbname=test sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	client := ent.NewClient(ent.Driver(driver))
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, path := range []string{"/fair/getPost", "/fair/listPosts"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"id":1,"$select":"id,title"}`)).WithContext(ctx)
			newRouter(client).ServeHTTP(w, req)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), `"data"`) {
				t.Fatal("query failure returned data")
			}
		})
	}
}

func TestQueryFailureDoesNotLeakDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if !queryFailed(c, errors.New("private database details")) || w.Code != http.StatusInternalServerError {
		t.Fatal("missing database failure")
	}
	if strings.Contains(w.Body.String(), "private") {
		t.Fatal("leaked database error")
	}
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	if queryFailed(c, nil) || w.Body.Len() != 0 {
		t.Fatal("success wrote error response")
	}
}

func TestListQueryStagesPropagateFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, failCount := range []bool{true, false} {
		client := ent.NewClient()
		calls := 0
		client.Post.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
			return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
				calls++
				if entapi.QueryFromContext(ctx).Op == entapi.OpQueryCount && !failCount {
					return 1, nil
				}
				return nil, errors.New("injected database failure")
			})
		}))
		w := httptest.NewRecorder()
		newRouter(client).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/fair/listPosts", strings.NewReader(`{"$select":"id"}`)))
		wantCalls := 2
		if failCount {
			wantCalls = 1
		}
		if w.Code != http.StatusInternalServerError || calls != wantCalls {
			t.Fatalf("failCount=%v status=%d calls=%d", failCount, w.Code, calls)
		}
		if strings.Contains(w.Body.String(), `"data"`) {
			t.Fatal("partial successful result after query failure")
		}
	}
}

func TestMissingRecordReturnsNotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := ent.NewClient()
	client.Post.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) { return []*ent.Post{}, nil })
	}))
	w := httptest.NewRecorder()
	newRouter(client).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/fair/getPost", strings.NewReader(`{"id":1,"$select":"id"}`)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestPostgresDriverDialect(t *testing.T) {
	driver, err := openDriver("host=127.0.0.1 port=1 user=test dbname=test sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	if driver.Dialect() != "postgres" {
		t.Fatalf("dialect=%q; driver name must not become SQL dialect", driver.Dialect())
	}
}
