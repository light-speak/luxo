package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"bench-ent/ent"
	"entgo.io/ent/dialect"
)

var errCapturedQuery = errors.New("query captured without database")

type captureDriver struct {
	statement string
	args      any
}

func (d *captureDriver) Query(_ context.Context, statement string, args, result any) error {
	d.statement, d.args = statement, args
	return errCapturedQuery
}
func (d *captureDriver) Exec(context.Context, string, any, any) error { return errCapturedQuery }
func (d *captureDriver) Tx(context.Context) (dialect.Tx, error)       { return nil, errCapturedQuery }
func (d *captureDriver) Close() error                                 { return nil }
func (d *captureDriver) Dialect() string                              { return dialect.Postgres }

func TestEntQueryUsesTypedBoundValuesAndStableOrdering(t *testing.T) {
	driver := &captureDriver{}
	client := ent.NewClient(ent.Driver(driver))
	plan, err := prepareQuery(ListRequest{Filters: []Filter{
		{Field: "published", Operator: "eq", Value: "false"}, {Field: "views", Operator: "ne", Value: "9007199254740993"}, {Field: "title", Operator: "contains", Value: "needle"},
	}, Sorters: []Sorter{{Field: "title", Order: "desc"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = plan.applyOrder(plan.applyFilters(client.Post.Query())).All(context.Background())
	if !errors.Is(err, errCapturedQuery) {
		t.Fatalf("error=%v", err)
	}
	for _, fragment := range []string{`NOT "posts"."published"`, `"views" <> $1`, `"title" LIKE $2`, `ORDER BY "posts"."title" DESC, "posts"."id" ASC`} {
		if !strings.Contains(driver.statement, fragment) {
			t.Fatalf("missing %s in %s", fragment, driver.statement)
		}
	}
	if !reflect.DeepEqual(driver.args, []any{int64(9007199254740993), "%needle%"}) {
		t.Fatalf("args=%#v", driver.args)
	}
}
