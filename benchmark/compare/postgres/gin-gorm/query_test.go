package main

import (
	contract "luxo-benchmark-contract"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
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

func TestPaginationBounds(t *testing.T) {
	req := ListRequest{}
	if err := req.normalizePage(); err != nil {
		t.Fatal(err)
	}
	if req.Page != 1 || req.PageSize != 20 {
		t.Fatalf("defaults=%+v", req)
	}
	req = ListRequest{Page: math.MaxInt, PageSize: 20}
	if req.normalizePage() == nil {
		t.Fatal("accepted offset overflow")
	}
}

func TestTypedFilters(t *testing.T) {
	cases := []struct {
		filter Filter
		want   any
	}{
		{Filter{Field: "id", Operator: "eq", Value: "9007199254740993"}, int64(9007199254740993)},
		{Filter{Field: "published", Operator: "ne", Value: "false"}, false},
		{Filter{Field: "title", Operator: "contains", Value: "hello"}, "%hello%"},
	}
	for _, tc := range cases {
		predicate, err := contract.FilterCondition(tc.filter)
		value := predicate.Value
		if err != nil || value != tc.want {
			t.Fatalf("%+v value=%v error=%v", tc.filter, value, err)
		}
	}
}

func TestOrderingAlwaysHasUniqueTieBreaker(t *testing.T) {
	for _, tc := range []struct {
		sorters    []Sorter
		columns    string
		descending bool
	}{
		{nil, "id", false},
		{[]Sorter{{Field: "title", Order: "DESC"}}, "title,id", true},
		{[]Sorter{{Field: "id", Order: "asc"}}, "id", false},
	} {
		plan, err := prepareQuery(ListRequest{Sorters: tc.sorters})
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, len(plan.Orders))
		for i, order := range plan.Orders {
			names[i] = order.Column
		}
		if strings.Join(names, ",") != tc.columns || plan.Orders[0].Desc != tc.descending {
			t.Fatalf("orders=%+v", plan.Orders)
		}
	}
}

func TestUnsupportedFilterValues(t *testing.T) {
	for _, filter := range []Filter{
		{Field: "id", Operator: "eq", Value: "9223372036854775808"}, {Field: "views", Operator: "eq", Value: "1.5"},
		{Field: "published", Operator: "eq", Value: "1"}, {Field: "createdAt", Operator: "eq", Value: "2026-01-01"},
		{Field: "unknown", Operator: "eq", Value: "1"}, {Field: "title", Operator: "gt", Value: "a"},
	} {
		if _, err := contract.FilterCondition(filter); err == nil {
			t.Fatalf("accepted %+v", filter)
		}
	}
}

func TestBareListRejectsNegativePagination(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	newRouter(nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/bare/listPosts", strings.NewReader(`{"pageSize":-1}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", w.Code)
	}
}
