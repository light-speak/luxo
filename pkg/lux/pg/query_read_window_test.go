package pg

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/shopspring/decimal"
)

func rankedItems(t *testing.T) *Query[int64] {
	t.Helper()
	db := testDB(t)
	_, err := Exec(t.Context(), db, `CREATE TABLE ranked_items (id bigint PRIMARY KEY, score bigint, amount numeric, ratio float8);
		INSERT INTO ranked_items VALUES (1,2,1.25,0.75), (2,3,3.75,1.25), (3,5,9.25,4.5), (4,7,11.50,8.25)`)
	if err != nil {
		t.Fatal(err)
	}
	return NewQuery(db, "ranked_items", scanMethodValue, []lux.Condition{lux.NewIntField("id").Gt(1)}).
		Select("score").OrderBy("score DESC")
}

func TestReadWindowZeroLimit(t *testing.T) {
	q := rankedItems(t).Limit(0).Offset(1)
	ctx := t.Context()
	if rows, err := q.All(ctx); err != nil || len(rows) != 0 {
		t.Errorf("empty read = %v, %v", rows, err)
	}
	if row, err := q.First(ctx); row != nil || err != nil {
		t.Errorf("first = %v, %v", row, err)
	}
	if row, err := q.FirstRequired(ctx); row != nil || !errors.Is(err, luxerrors.NotFound) {
		t.Errorf("required = %v, %v", row, err)
	}
	if rows, total, err := q.AllWithCount(ctx); err != nil || total != 3 || len(rows) != 0 {
		t.Errorf("page = %v, total = %d, err = %v", rows, total, err)
	}
	if rows, err := q.GroupBy(ctx, []string{"score"}, []lux.GroupAgg{{Fn: "COUNT"}}, scanReadWindowCount); err != nil || len(rows) != 0 {
		t.Errorf("groups = %v, %v", rows, err)
	}
	if rows, total, err := q.Limit(1).AllWithCount(ctx); err != nil || total != 3 || len(rows) != 1 || *rows[0] != 5 {
		t.Errorf("reuse = %v, total = %d, err = %v", rows, total, err)
	}
}

func TestReadWindowPageWithCount(t *testing.T) {
	q := rankedItems(t)
	for _, tc := range []struct {
		page, size int
		scores     []int64
	}{
		{2, 0, []int64{7, 5, 3}},
		{1, 2, []int64{7, 5}},
		{2, 2, []int64{3}},
		{math.MaxInt, 2, nil},
	} {
		rows, total, err := q.PageWithCount(t.Context(), tc.page, tc.size)
		if err != nil || total != 3 || len(rows) != len(tc.scores) {
			t.Fatalf("page %d size %d: rows=%v total=%d err=%v", tc.page, tc.size, rows, total, err)
		}
		for i, want := range tc.scores {
			if *rows[i] != want {
				t.Errorf("page %d size %d: score=%d want=%d", tc.page, tc.size, *rows[i], want)
			}
		}
		if n, err := q.Count(t.Context()); err != nil || n != 3 {
			t.Fatalf("page changed the receiver: count=%d err=%v", n, err)
		}
	}
}

func TestReadWindowPageBeyondOffsetRange(t *testing.T) {
	// A 32-bit builder cannot represent this offset, even though the table
	// can hold enough rows for the requested page to be nonempty.
	const page, size = math.MaxInt32, 2
	const offset = int64(page-1) * size
	conn := &queryMethodConn{rows: queryMethodRows{value: offset + 1}}
	q := NewQuery(&DB{conn: conn}, "ranked_items", scanMethodValue, nil)
	_, _, err := q.pageBeyondOffset(t.Context(), page, size)
	assertReadWindowParamError(t, err, "page")
	conn.rows.value = offset
	rows, total, err := q.pageBeyondOffset(t.Context(), page, size)
	if err != nil || total != offset || len(rows) != 0 {
		t.Fatalf("offset at end: rows=%v total=%d err=%v", rows, total, err)
	}
}

func TestReadWindowPageRejectsConflicts(t *testing.T) {
	base := rankedItems(t)
	for _, tt := range []struct {
		name      string
		configure func(*Query[int64])
	}{
		{"limit", func(q *Query[int64]) { q.Limit(1) }},
		{"zero limit", func(q *Query[int64]) { q.Limit(0) }},
		{"offset", func(q *Query[int64]) { q.Offset(1) }},
		{"zero offset", func(q *Query[int64]) { q.Offset(0) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := *base
			tt.configure(&q)
			before, err := q.Count(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = q.PageWithCount(t.Context(), 1, 0)
			assertReadWindowParamError(t, err, "page")
			if after, err := q.Count(t.Context()); err != nil || after != before {
				t.Fatalf("conflict modified the receiver: before=%d after=%d err=%v", before, after, err)
			}
		})
	}
	for _, bounds := range []struct {
		page, size int
		param      string
	}{{0, 1, "page"}, {-1, 1, "page"}, {1, -1, "pageSize"}} {
		_, _, err := base.PageWithCount(t.Context(), bounds.page, bounds.size)
		assertReadWindowParamError(t, err, bounds.param)
	}
}

func assertReadWindowParamError(t *testing.T, err error, param string) {
	t.Helper()
	var app *luxerrors.AppError
	if !errors.As(err, &app) || app.Code != 400 {
		t.Fatalf("%s = %v, want BadRequest", param, err)
	}
	if detail, ok := app.Data.(*luxerrors.ParamError); !ok || detail.Param != param {
		t.Fatalf("%s detail = %v", param, app.Data)
	}
}

func scanReadWindowCount(rows Rows) (int64, error) {
	var n int64
	err := rows.Scan(&n)
	return n, err
}

func TestReadWindowRejectsNegativeBounds(t *testing.T) {
	ctx := t.Context()
	q := rankedItems(t)
	check := func(name, param string, err error) {
		t.Helper()
		var app *luxerrors.AppError
		if !errors.As(err, &app) || app.Code != 400 {
			t.Errorf("%s %s returned %v", name, param, err)
			return
		}
		if detail, ok := app.Data.(*luxerrors.ParamError); !ok || detail.Param != param {
			t.Errorf("%s %s detail = %v", name, param, app.Data)
		}
	}
	for _, param := range []string{"limit", "offset"} {
		if param == "limit" {
			q.Limit(-1)
		} else {
			q.Limit(0).Offset(-1)
		}
		_, err := q.All(ctx)
		check("All", param, err)
		_, err = q.First(ctx)
		check("First", param, err)
		_, _, err = q.AllWithCount(ctx)
		check("AllWithCount", param, err)
		_, err = q.GroupBy(ctx, []string{"score"}, []lux.GroupAgg{{Fn: "COUNT"}}, scanReadWindowCount)
		check("GroupBy", param, err)
		_, err = q.Count(ctx)
		check("Count", param, err)
		_, err = q.Exists(ctx)
		check("Exists", param, err)
		_, err = q.Sum(ctx, "score")
		check("Sum", param, err)
		_, err = q.Avg(ctx, "score")
		check("Avg", param, err)
		_, err = q.SumDecimal(ctx, "amount")
		check("SumDecimal", param, err)
		_, err = q.AggregateBatch(ctx, lux.AggregateSpec{Function: lux.AggregateCount})
		check("Batch", param, err)
		var count int64
		err = q.AggregateBatchTo(ctx, []AggregateDestination{{Int: &count}}, lux.AggregateSpec{Function: lux.AggregateCount})
		check("BatchTo", param, err)
	}
}

func TestReadWindowAggregateRows(t *testing.T) {
	base := rankedItems(t)
	ctx := t.Context()
	const unset = -1
	for _, tc := range []struct {
		limit, offset        int
		count, sum, max, min int64
		avg                  float64
	}{
		{unset, 0, 3, 15, 7, 3, 5}, {unset, 1, 2, 8, 5, 3, 4}, {unset, 3, 0, 0, 0, 0, 0},
		{2, 0, 2, 12, 7, 5, 6}, {1, 1, 1, 5, 5, 5, 5}, {4, 3, 0, 0, 0, 0, 0}, {0, 1, 0, 0, 0, 0, 0},
	} {
		q := *base
		q.Offset(tc.offset)
		if tc.limit != unset {
			q.Limit(tc.limit)
		}
		if got, err := q.Count(ctx); err != nil || got != tc.count {
			t.Errorf("%+v count = %v %v", tc, got, err)
		}
		if got, err := q.Exists(ctx); err != nil || got != (tc.count != 0) {
			t.Errorf("%+v exists = %v %v", tc, got, err)
		}
		if got, err := q.Sum(ctx, "score"); err != nil || got != tc.sum {
			t.Errorf("%+v sum = %v %v", tc, got, err)
		}
		if got, err := q.Min(ctx, "score"); err != nil || got != tc.min {
			t.Errorf("%+v min = %v %v", tc, got, err)
		}
		if got, err := q.Max(ctx, "score"); err != nil || got != tc.max {
			t.Errorf("%+v max = %v %v", tc, got, err)
		}
		if got, err := q.Avg(ctx, "score"); err != nil || got != tc.avg {
			t.Errorf("%+v avg = %v %v", tc, got, err)
		}
	}
}

func TestReadWindowModifierOrder(t *testing.T) {
	ctx := t.Context()
	base := rankedItems(t)
	belowSeven := lux.NewIntField("score").Lt(7)
	early, late := *base, *base
	for _, q := range []*Query[int64]{
		early.Where(belowSeven).Offset(1).Limit(1),
		late.Limit(1).Offset(1).Where(belowSeven),
	} {
		if score, err := q.Sum(ctx, "ranked_items.score"); err != nil || score != 3 {
			t.Errorf("sum = %d, %v", score, err)
		}
		if rows, total, err := q.AllWithCount(ctx); err != nil || total != 2 || len(rows) != 1 || *rows[0] != 3 {
			t.Errorf("rows = %v, total = %d, err = %v", rows, total, err)
		}
		if n, err := q.Offset(0).Limit(2).Count(ctx); err != nil || n != 2 {
			t.Errorf("reconfigured window count = %d, %v", n, err)
		}
	}
}

func TestReadWindowQualifiedBatch(t *testing.T) {
	q := rankedItems(t).Limit(2).Offset(1)
	specs := []lux.AggregateSpec{
		{Function: lux.AggregateCount, Conditions: []lux.Condition{lux.RawCondition("ranked_items.score < $1", int64(5))}},
		{Function: lux.AggregateSum, Column: "ranked_items.score", Conditions: []lux.Condition{lux.NewIntField("id").Gt(2)}},
		{Function: lux.AggregateMin, Column: "ranked_items.score"},
	}
	if values, err := q.AggregateBatch(t.Context(), specs...); err != nil || !slices.Equal(values, []int64{1, 5, 3}) {
		t.Errorf("qualified batch = %v, %v", values, err)
	}
	for _, spec := range [][]lux.AggregateSpec{specs, {{Function: lux.AggregateCount}}} {
		if sql, _, err := q.aggregateBatchSQL(spec); err != nil || strings.Contains(sql, "SELECT *") {
			t.Errorf("window should only read aggregate inputs: %q, %v", sql, err)
		}
	}
	if _, err := q.AggregateBatch(t.Context(), lux.AggregateSpec{Function: lux.AggregateSum}); err == nil {
		t.Fatal("missing aggregate column was accepted")
	}
}

func TestReadWindowBatchPreservesSortColumn(t *testing.T) {
	ctx := t.Context()
	base := rankedItems(t)
	if _, err := Exec(ctx, base.db, "ALTER TABLE ranked_items ADD COLUMN _v0 bigint; UPDATE ranked_items SET _v0 = -score"); err != nil {
		t.Fatal(err)
	}
	q := NewQuery(base.db, "ranked_items", scanMethodValue, nil).OrderBy("_v0").Limit(2)
	values, err := q.AggregateBatch(ctx, lux.AggregateSpec{Function: lux.AggregateSum, Column: "score"})
	if err != nil || !slices.Equal(values, []int64{12}) {
		t.Fatalf("sort column should keep the two largest scores: %v, %v", values, err)
	}
}

func TestReadWindowBatchPreservesOptionalConditions(t *testing.T) {
	base := rankedItems(t)
	conditions := []lux.Condition{nil, lux.NewIntField("id").Gt(1), nil}
	q := NewQuery(base.db, "ranked_items", scanMethodValue, conditions).OrderBy("score DESC").Limit(2)
	spec := lux.AggregateSpec{Function: lux.AggregateSum, Column: "score",
		Conditions: []lux.Condition{nil, lux.NewIntField("score").Lt(7)}}
	if got, err := q.AggregateBatch(t.Context(), spec); err != nil || !slices.Equal(got, []int64{5}) {
		t.Errorf("filtered sum = %v, %v", got, err)
	}
	if conditions[0] != nil || conditions[1] == nil || conditions[2] != nil {
		t.Fatal("aggregate modified caller-owned conditions")
	}
}

func TestReadWindowNumericAndFilteredBatch(t *testing.T) {
	q := rankedItems(t).Offset(1).Limit(2)
	ctx := t.Context()
	if v, err := q.SumFloat(ctx, "ratio"); err != nil || v != 5.75 {
		t.Errorf("sum float %v %v", v, err)
	}
	if v, err := q.AvgDecimal(ctx, "amount"); err != nil || v.String() != "6.5" {
		t.Errorf("avg decimal %v %v", v, err)
	}
	specs := []lux.AggregateSpec{
		{Function: lux.AggregateCount},
		{Function: lux.AggregateSum, Column: "score", Conditions: []lux.Condition{lux.NewIntField("score").Gt(4)}},
	}
	if values, err := q.AggregateBatch(ctx, specs...); err != nil || !slices.Equal(values, []int64{2, 5}) {
		t.Errorf("batch = %v %v", values, err)
	}
	var count, filtered int64
	var avg float64
	var total decimal.Decimal
	targets := []AggregateDestination{{Int: &count}, {Int: &filtered}, {Float: &avg}, {Decimal: &total}}
	specs = append(specs, lux.AggregateSpec{Function: lux.AggregateAvg, Column: "ratio"}, lux.AggregateSpec{Function: lux.AggregateSum, Column: "amount"})
	if err := q.AggregateBatchTo(ctx, targets, specs...); err != nil || count != 2 || filtered != 5 || avg != 2.875 || total.String() != "13" {
		t.Errorf("mixed batch = %d %d %v %v %v", count, filtered, avg, total, err)
	}
	if err := q.Limit(0).AggregateBatchTo(ctx, targets, specs...); err != nil || count != 0 || filtered != 0 || avg != 0 || !total.IsZero() {
		t.Errorf("empty batch = %d %d %v %v %v", count, filtered, avg, total, err)
	}
	if _, err := q.AggregateBatch(ctx); err == nil {
		t.Error("zero limit hid invalid batch")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := q.All(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled zero read = %v", err)
	}
}
