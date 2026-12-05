package gqlfixture

import (
	contract "luxo-benchmark-contract"
	"reflect"
	"testing"
)

func TestPostPlan(t *testing.T) {
	request := contract.ListRequest{Page: 2, PageSize: 2, Filters: []contract.Filter{{Field: "views", Operator: "ne", Value: "9007199254740993"}}, Sorters: []contract.Sorter{{Field: "title", Order: "desc"}}}
	plan, err := makePostPlan(request, []string{"title", "user"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.query != "SELECT title, user_id FROM posts WHERE deleted_at IS NULL AND views <> $1 ORDER BY title DESC, id ASC LIMIT $2 OFFSET $3" {
		t.Fatal(plan.query)
	}
	if !reflect.DeepEqual(plan.args, []any{int64(9007199254740993), 2, 2}) {
		t.Fatal(plan.args)
	}
	if plan.count != "SELECT COUNT(*) FROM posts WHERE deleted_at IS NULL AND views <> $1" {
		t.Fatal(plan.count)
	}
	if _, err = makePostPlan(contract.ListRequest{}, []string{"missing"}); err == nil {
		t.Fatal("unknown projection accepted")
	}
	if _, err = makePostPlan(contract.ListRequest{PageSize: 101}, []string{"id"}); err == nil {
		t.Fatal("invalid page accepted")
	}
}
