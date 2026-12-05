package check

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

type listUser struct {
	Name string `json:"name"`
}
type projectedPost struct {
	ID    int64    `json:"id"`
	Title string   `json:"title"`
	User  listUser `json:"user"`
}
type widePost struct {
	projectedPost
	Content   string  `json:"content"`
	Summary   *string `json:"summary"`
	Views     int64   `json:"views"`
	Published bool    `json:"published"`
}

type listResult[T any] struct {
	Data struct {
		Items    []T `json:"items"`
		Total    int `json:"total"`
		Page     int `json:"page"`
		PageSize int `json:"pageSize"`
	} `json:"data"`
}

func largeCases(t *testing.T) []testCase {
	t.Helper()
	projected := make([]projectedPost, 128)
	wide := make([]widePost, 128)
	for i := range projected {
		id := int64(i + 1)
		projected[i] = projectedPost{ID: id, Title: fmt.Sprintf("post-%03d", id), User: listUser{Name: fmt.Sprintf("user-%02d", i%16+1)}}
		wide[i] = widePost{projectedPost: projected[i], Content: strings.Repeat("界", 1024), Views: 9007199254740992 + id, Published: id%2 == 0}
		if id%2 == 0 {
			summary := "摘要"
			wide[i].Summary = &summary
		}
	}
	return []testCase{
		{"projected list", "/fair/listPosts", `{"pageSize":100,"$select":"id,title,user{name}","$sorters":[{"field":"id","order":"asc"}]}`, listJSON(t, projected[:100], 1), 200},
		{"wide list", "/fair/listPosts", `{"pageSize":100,"$select":"id,title,content,summary,views,published,user{name}","$sorters":[{"field":"id","order":"asc"}]}`, listJSON(t, wide[:100], 1), 200},
		{"last page", "/fair/listPosts", `{"page":2,"pageSize":100,"$select":"id,title,user{name}","$sorters":[{"field":"id","order":"asc"}]}`, listJSON(t, projected[100:], 2), 200},
	}
}

func listJSON[T any](t *testing.T, items []T, page int) string {
	t.Helper()
	var result listResult[T]
	result.Data.Items = items
	result.Data.Total, result.Data.Page, result.Data.PageSize = 128, page, 100
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
