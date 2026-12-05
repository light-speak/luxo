package main

import (
	"github.com/gin-gonic/gin"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInvalidListDoesNotQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := newRouter(nil)
	for _, body := range []string{
		`{"$select":"id","page":-1}`, `{"$select":"id","pageSize":-1}`,
		`{"$select":"id","pageSize":101}`,
		`{"$select":"id","$filters":[{"field":"id OR true","op":"eq","value":"1"}]}`,
		`{"$select":"id","$filters":[{"field":"published","op":"eq","value":"maybe"}]}`,
		`{"$select":"id","$filters":[{"field":"views","op":"contains","value":"1"}]}`,
		`{"$select":"id","$filters":[{"field":"title","op":"unknown","value":"x"}]}`,
		`{"$select":"id","$sorters":[{"field":"title; SELECT 1","order":"asc"}]}`,
		`{"$select":"id","$sorters":[{"field":"title","order":"sideways"}]}`,
	} {
		t.Run(body, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/fair/listPosts", strings.NewReader(body)))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}
