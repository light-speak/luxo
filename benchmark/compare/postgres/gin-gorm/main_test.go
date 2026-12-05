package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestRequestsRejectMalformedJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := newRouter(nil)
	for _, path := range []string{"/bare/getPost", "/bare/listPosts", "/fair/getPost", "/fair/listPosts"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader("{")))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestDatabaseFailureIsNotSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(postgres.Open("host=127.0.0.1 port=1 user=test dbname=test sslmode=disable"), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	router := newRouter(db)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, path := range []string{"/bare/getPost", "/bare/listPosts", "/fair/getPost", "/fair/listPosts"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"id":1,"$select":"id,title"}`)).WithContext(ctx)
			router.ServeHTTP(w, req)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), `"data"`) {
				t.Fatal("failed query returned data")
			}
		})
	}
}

func TestQueryFailureStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		failed bool
	}{
		{"success", nil, http.StatusOK, false},
		{"missing", gorm.ErrRecordNotFound, http.StatusNotFound, true},
		{"wrapped missing", fmt.Errorf("query: %w", gorm.ErrRecordNotFound), http.StatusNotFound, true},
		{"database error", errors.New("private database details"), http.StatusInternalServerError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			if got := queryFailed(c, tc.err); got != tc.failed {
				t.Fatalf("failed=%v", got)
			}
			if w.Code != tc.status {
				t.Fatalf("status=%d", w.Code)
			}
			if strings.Contains(w.Body.String(), "private database") {
				t.Fatal("leaked database error")
			}
		})
	}
}

func TestInvalidSelectionDoesNotQueryDatabase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := newRouter(nil)
	for _, path := range []string{"/fair/getPost", "/fair/listPosts"} {
		for _, body := range []string{`{"id":1}`, `{"$select":"password"}`, `{"$select":"user{name,}"}`} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: status=%d body=%s", path, w.Code, w.Body.String())
			}
		}
	}
}

func TestFairGetQueriesProjectionAndReturnsOnlySelectedFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(postgres.Open("host=127.0.0.1 port=1 user=test dbname=test sslmode=disable"), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	queries := 0
	err = db.Callback().Query().Replace("gorm:query", func(tx *gorm.DB) {
		queries++
		switch target := tx.Statement.Dest.(type) {
		case *Post:
			if strings.Join(tx.Statement.Selects, ",") != "id,title,views,user_id" {
				t.Errorf("post columns=%v", tx.Statement.Selects)
			}
			*target = Post{ID: 7, Title: "hello", Views: 0, UserID: 9, Content: "unselected"}
		case **User:
			if strings.Join(tx.Statement.Selects, ",") != "id, name" {
				t.Errorf("user columns=%v", tx.Statement.Selects)
			}
			*target = &User{ID: 9, Name: "author", Email: "unselected"}
		default:
			t.Errorf("unexpected query destination %T", target)
		}
		tx.RowsAffected = 1
	})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	newRouter(db).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/fair/getPost", strings.NewReader(`{"id":7,"$select":"id,title,views,user{name}"}`)))
	if w.Code != http.StatusOK || queries != 2 {
		t.Fatalf("status=%d queries=%d body=%s", w.Code, queries, w.Body.String())
	}
	if w.Body.String() != `{"data":{"id":7,"title":"hello","user":{"name":"author"},"views":0}}` {
		t.Fatalf("body=%s", w.Body.String())
	}
}
