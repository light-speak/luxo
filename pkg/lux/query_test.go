package lux

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAppendSelectFromContinuesOuterBindings(t *testing.T) {
	var b strings.Builder
	b.WriteString("SELECT $1 FROM (SELECT id, score")
	args := []any{"outer"}
	args = AppendSelectFrom(&b, args, "jobs",
		[]Condition{NewIntField("owner").Eq(2), RawCondition("score > $1", int64(4))},
		[]string{"id DESC", "score"}, 8, 2)
	b.WriteString(") AS jobs")
	const want = "SELECT $1 FROM (SELECT id, score FROM jobs WHERE owner = $2 AND (score > $3) ORDER BY id DESC, score LIMIT $4 OFFSET $5) AS jobs"
	if b.String() != want || !slices.Equal(args, []any{"outer", int64(2), int64(4), 8, 2}) {
		t.Fatalf("composed SELECT = %s %#v", b.String(), args)
	}
}

func TestSelectUnboundedProjection(t *testing.T) {
	for _, tt := range []struct {
		fields []string
		want   string
	}{
		{nil, "SELECT * FROM jobs"},
		{[]string{}, "SELECT * FROM jobs"},
		{[]string{"id"}, "SELECT id FROM jobs"},
		{[]string{"jobs.id", "jobs.name AS title"}, "SELECT jobs.id, jobs.name AS title FROM jobs"},
	} {
		got, args := BuildSelectSQLStartingAt(12, "jobs", tt.fields, []Condition{}, []string{}, 0, 0)
		if got != tt.want || args != nil {
			t.Fatalf("fields %v: got %q %#v, want %q with no bindings", tt.fields, got, args, tt.want)
		}
	}

	var b strings.Builder
	b.WriteString("SELECT $1")
	outer := []any{"label"}
	args := AppendSelectFrom(&b, outer, "jobs", nil, nil, 0, 0)
	if b.String() != "SELECT $1 FROM jobs" || len(args) != 1 || &args[0] != &outer[0] || args[0] != "label" {
		t.Fatalf("composed projection = %q %#v", b.String(), args)
	}
}

func TestSelectWindowWithoutConditionsOrOrder(t *testing.T) {
	const prefix = "SELECT id FROM jobs"
	for _, tt := range []struct {
		name          string
		limit, offset int
		suffix        string
		args          []any
	}{
		{"unbounded", 0, 0, "", nil},
		{"limit", 1, 0, " LIMIT $12", []any{1}},
		{"offset", 0, 2, " OFFSET $12", []any{2}},
		{"limit and offset", 1, 2, " LIMIT $12 OFFSET $13", []any{1, 2}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, args := BuildSelectSQLStartingAt(12, "jobs", []string{"id"}, nil, nil, tt.limit, tt.offset)
			if got != prefix+tt.suffix || !slices.Equal(args, tt.args) || (args == nil) != (tt.args == nil) {
				t.Fatalf("select = %s %#v, want %s %#v", got, args, prefix+tt.suffix, tt.args)
			}
		})
	}

	var b strings.Builder
	b.WriteString("SELECT $1")
	args := make([]any, 1, 3)
	args[0] = "outer"
	got := AppendSelectFrom(&b, args, "jobs", nil, nil, 1, 2)
	if b.String() != "SELECT $1 FROM jobs LIMIT $2 OFFSET $3" || !slices.Equal(got, []any{"outer", 1, 2}) || &got[0] != &args[0] {
		t.Fatalf("composed window = %s %#v", b.String(), got)
	}
}

func TestBuildSelectSimple(t *testing.T) {
	sql, args := BuildSelectSQL("users", nil, nil, nil, 0, 0)
	if sql != "SELECT * FROM users" {
		t.Errorf("SQL = %q", sql)
	}
	if len(args) != 0 {
		t.Errorf("args = %v, want empty", args)
	}
}

func TestBuildSelectWithConditions(t *testing.T) {
	conds := []Condition{
		NewIntField("id").Eq(1),
		NewStringField("name").Eq("lin"),
	}
	sql, args := BuildSelectSQL("users", nil, conds, nil, 0, 0)
	want := "SELECT * FROM users WHERE id = $1 AND name = $2"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 2 {
		t.Errorf("args len = %d, want 2", len(args))
	}
}

func TestBuildSelectWithOrderBy(t *testing.T) {
	sql, _ := BuildSelectSQL("users", nil, nil, []string{"name ASC", "id DESC"}, 0, 0)
	want := "SELECT * FROM users ORDER BY name ASC, id DESC"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
}

func TestBuildSelectWithLimitOffset(t *testing.T) {
	sql, args := BuildSelectSQL("users", nil, nil, nil, 10, 20)
	want := "SELECT * FROM users LIMIT $1 OFFSET $2"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 2 || args[0] != 10 || args[1] != 20 {
		t.Errorf("args = %v", args)
	}
}

func TestBuildSelectFull(t *testing.T) {
	conds := []Condition{NewStringField("role").Eq("ADMIN")}
	sql, args := BuildSelectSQL("users", nil, conds, []string{"created_at DESC"}, 5, 10)
	want := "SELECT * FROM users WHERE role = $1 ORDER BY created_at DESC LIMIT $2 OFFSET $3"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 3 {
		t.Fatalf("args len = %d, want 3", len(args))
	}
}

func TestBuildSelectWithFields(t *testing.T) {
	sql, _ := BuildSelectSQL("users", []string{"id", "name", "email"}, nil, nil, 0, 0)
	want := "SELECT id, name, email FROM users"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
}

func TestBuildSelectWithFieldsAndConditions(t *testing.T) {
	conds := []Condition{NewIntField("id").Gt(10)}
	sql, args := BuildSelectSQL("users", []string{"id", "name"}, conds, nil, 5, 0)
	want := "SELECT id, name FROM users WHERE id > $1 LIMIT $2"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 2 {
		t.Errorf("args len = %d, want 2", len(args))
	}
}

func TestBuildCount(t *testing.T) {
	sql, args := BuildCountSQL("users", nil)
	if sql != "SELECT COUNT(*) FROM users" {
		t.Errorf("SQL = %q", sql)
	}
	if len(args) != 0 {
		t.Errorf("args = %v", args)
	}
}

func TestBuildCountWithCondition(t *testing.T) {
	conds := []Condition{NewBoolField("active").IsTrue()}
	sql, args := BuildCountSQL("users", conds)
	want := "SELECT COUNT(*) FROM users WHERE active = $1"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 1 {
		t.Errorf("args len = %d", len(args))
	}
}

func TestBuildCountWithMixedConditionsKeepsArgumentOrder(t *testing.T) {
	conds := []Condition{
		NewBoolField("active").IsTrue(),
		NewStringField("status").In("new", "pending"),
		NewIntField("account_identifier_with_a_long_name").Eq(42),
	}
	sql, args := BuildCountSQL("users", conds)
	want := "SELECT COUNT(*) FROM users WHERE active = $1 AND status IN ($2, $3) AND account_identifier_with_a_long_name = $4"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 4 || args[0] != true || args[1] != "new" || args[2] != "pending" || args[3] != int64(42) {
		t.Errorf("args = %v", args)
	}
}

func TestBuildDelete(t *testing.T) {
	conds := []Condition{NewIntField("id").Eq(42)}
	sql, args := BuildDeleteSQL("users", conds)
	want := "DELETE FROM users WHERE id = $1"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 1 {
		t.Errorf("args len = %d", len(args))
	}
}

func TestBuildDeleteNoConds(t *testing.T) {
	sql, _ := BuildDeleteSQL("users", nil)
	if sql != "DELETE FROM users" {
		t.Errorf("SQL = %q", sql)
	}
}

func TestBuildDeleteWindowSharesPredicateParameters(t *testing.T) {
	condition := &deleteWindowTestCondition{}
	sql, args := BuildDeleteWindowConditionSQL(4, `"queue"`, `"job key"`, []Condition{condition},
		[]string{`"job key" DESC`}, 1, 2)
	want := `"job key" IN (SELECT "job key" FROM "queue" WHERE (state = $4 OR team = $5) ORDER BY "job key" DESC LIMIT $6 OFFSET $7) AND ((state = $4 OR team = $5))`
	if sql != want || !slices.Equal(args, []any{"queued", int64(3), 1, 2}) || !slices.Equal(condition.offsets, []int{4}) {
		t.Fatalf("query %q, arguments %v, condition calls %v", sql, args, condition.offsets)
	}
}

func TestBuildDeleteWindowWithoutPredicate(t *testing.T) {
	sql, args := BuildDeleteWindowConditionSQL(1, "queue", "id", nil, nil, 0, 2)
	if sql != "id IN (SELECT id FROM queue OFFSET $1)" || !slices.Equal(args, []any{2}) {
		t.Fatalf("query %q, arguments %v", sql, args)
	}
}

type deleteWindowTestCondition struct{ offsets []int }

func (c *deleteWindowTestCondition) ToSQL(offset int) (string, []any) {
	c.offsets = append(c.offsets, offset)
	return RawCondition("state = $1 OR team = $2", "queued", int64(3)).ToSQL(offset)
}

func TestBuildUpdate(t *testing.T) {
	conds := []Condition{NewIntField("id").Eq(1)}
	sets := []SetField{
		{Col: "name", Val: "alice"},
		{Col: "email", Val: "alice@example.com"},
	}
	sql, args := BuildUpdateSQL("users", sets, conds)
	want := "UPDATE users SET name = $1, email = $2 WHERE id = $3"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 3 {
		t.Fatalf("args len = %d, want 3", len(args))
	}
}

func TestBuildSoftDeleteSQL(t *testing.T) {
	stamp := time.Unix(1234, 0)
	sql, args := BuildSoftDeleteSQL("items", stamp, nil)
	if sql != "UPDATE items SET deleted_at = $1 WHERE deleted_at IS NULL" || !slices.Equal(args, []any{stamp}) {
		t.Fatalf("unfiltered soft delete SQL = %q, %v", sql, args)
	}
	sql, args = BuildSoftDeleteSQL("items", stamp, []Condition{NewIntField("id").In(1, 2)})
	if sql != "UPDATE items SET deleted_at = $1 WHERE id IN ($2, $3) AND deleted_at IS NULL" ||
		!slices.Equal(args, []any{stamp, int64(1), int64(2)}) {
		t.Fatalf("filtered soft delete SQL = %q, %v", sql, args)
	}
}

func TestBuildSelectWithInCondition(t *testing.T) {
	conds := []Condition{NewIntField("id").In(1, 2, 3)}
	sql, args := BuildSelectSQL("users", nil, conds, nil, 0, 0)
	want := "SELECT * FROM users WHERE id IN ($1, $2, $3)"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 3 {
		t.Errorf("args len = %d, want 3", len(args))
	}
}

func TestBuildSelectMultipleConditionsArgOffset(t *testing.T) {
	conds := []Condition{
		NewStringField("role").In("USER", "ADMIN"),
		NewIntField("age").Gt(18),
	}
	sql, args := BuildSelectSQL("users", nil, conds, nil, 0, 0)
	want := "SELECT * FROM users WHERE role IN ($1, $2) AND age > $3"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 3 {
		t.Errorf("args len = %d, want 3", len(args))
	}
}

func TestBuildSelectLimitOnly(t *testing.T) {
	sql, args := BuildSelectSQL("users", nil, nil, nil, 5, 0)
	want := "SELECT * FROM users LIMIT $1"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 1 {
		t.Errorf("args len = %d", len(args))
	}
}

func TestBuildSelectOffsetOnly(t *testing.T) {
	sql, args := BuildSelectSQL("users", nil, nil, nil, 0, 10)
	want := "SELECT * FROM users OFFSET $1"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 1 {
		t.Errorf("args len = %d", len(args))
	}
}

// ===== BuildExistsSQL =====

func TestBuildExistsSQLNoConditions(t *testing.T) {
	sql, args := BuildExistsSQL("users", nil)
	want := "SELECT EXISTS(SELECT 1 FROM users LIMIT 1)"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 0 {
		t.Errorf("args = %v, want empty", args)
	}
}

func TestBuildExistsSQLWithCondition(t *testing.T) {
	conds := []Condition{NewIntField("id").Eq(42)}
	sql, args := BuildExistsSQL("users", conds)
	want := "SELECT EXISTS(SELECT 1 FROM users WHERE id = $1 LIMIT 1)"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 1 || args[0] != int64(42) {
		t.Errorf("args = %v, want [42]", args)
	}
}

func TestBuildExistsSQLWithMultipleConditions(t *testing.T) {
	conds := []Condition{
		NewStringField("role").Eq("ADMIN"),
		NewBoolField("active").IsTrue(),
	}
	sql, args := BuildExistsSQL("users", conds)
	want := "SELECT EXISTS(SELECT 1 FROM users WHERE role = $1 AND active = $2 LIMIT 1)"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 2 {
		t.Errorf("args len = %d, want 2", len(args))
	}
}

// ===== BuildUpdateSQL — verify strconv.AppendInt path =====

func TestBuildUpdateSQLNoConditions(t *testing.T) {
	sets := []SetField{{Col: "name", Val: "bob"}}
	sql, args := BuildUpdateSQL("users", sets, nil)
	want := "UPDATE users SET name = $1"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 1 || args[0] != "bob" {
		t.Errorf("args = %v", args)
	}
}

func TestBuildUpdateSQLManyFields(t *testing.T) {
	sets := []SetField{
		{Col: "a", Val: 1},
		{Col: "b", Val: 2},
		{Col: "c", Val: 3},
	}
	conds := []Condition{NewIntField("id").Eq(99)}
	sql, args := BuildUpdateSQL("posts", sets, conds)
	want := "UPDATE posts SET a = $1, b = $2, c = $3 WHERE id = $4"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 4 {
		t.Errorf("args len = %d, want 4", len(args))
	}
}

func TestBuildAggregateSQLSimple(t *testing.T) {
	const want = "SELECT COALESCE(SUM(amount), 0) FROM orders"
	for _, tc := range []struct {
		name  string
		conds []Condition
	}{
		{name: "nil"},
		{name: "empty_slice", conds: []Condition{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql, args := BuildAggregateSQL("orders", "SUM", "amount", tc.conds)
			if sql != want || args != nil {
				t.Fatalf("aggregate = %q %#v, want %q with nil args", sql, args, want)
			}
		})
	}
}

func TestBuildAggregateSQLWithConditions(t *testing.T) {
	conds := []Condition{NewStringField("status").Eq("paid")}
	sql, args := BuildAggregateSQL("orders", "AVG", "total", conds)
	want := "SELECT COALESCE(AVG(total), 0) FROM orders WHERE status = $1"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 1 || args[0] != "paid" {
		t.Errorf("args = %v", args)
	}
}

func TestBuildAggregateSQLWithMixedConditions(t *testing.T) {
	const prefix = "SELECT COALESCE(AVG(total), 0) FROM orders WHERE "
	for _, tc := range []struct {
		name  string
		conds []Condition
		where string
		args  []any
	}{
		{
			name:  "empty_in",
			conds: []Condition{NewIntField("region_id").In()},
			where: "FALSE",
		},
		{
			name: "mixed_bindings",
			conds: []Condition{
				NewStringField("status").Eq("paid"),
				RawCondition("total BETWEEN $1 AND $2", int64(10), int64(25)),
				NewIntField("region_id").In(),
				NewIntField("priority").Gt(5),
			},
			where: "status = $1 AND (total BETWEEN $2 AND $3) AND FALSE AND priority > $4",
			args:  []any{"paid", int64(10), int64(25), int64(5)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql, args := BuildAggregateSQL("orders", "AVG", "total", tc.conds)
			want := prefix + tc.where
			if sql != want || !slices.Equal(args, tc.args) || (args == nil) != (tc.args == nil) {
				t.Fatalf("aggregate = %q %#v, want %q %#v", sql, args, want, tc.args)
			}
		})
	}
}

func TestBuildAggregateSQLKeepsExpressions(t *testing.T) {
	for _, operation := range []string{"SUM", "AVG", "MIN", "MAX", "COUNT"} {
		query, args := BuildAggregateSQL(`"orders"`, operation, `"amount" + "tax"`, []Condition{NewIntField(`"owner_id"`).Eq(9007199254740993)})
		want := `SELECT COALESCE(` + operation + `("amount" + "tax"), 0) FROM "orders" WHERE "owner_id" = $1`
		if query != want || len(args) != 1 || args[0] != int64(9007199254740993) {
			t.Fatal("aggregate changed SQL fragments or typed arguments", query, args)
		}
	}
}

func TestBuildGroupBySQL(t *testing.T) {
	sql, args := BuildGroupBySQL("orders", []string{"status"}, []GroupAgg{
		{Col: "status"},
		{Fn: "COUNT", Alias: "cnt"},
		{Fn: "SUM", Col: "total", Alias: "total_sum"},
	}, nil, nil, 0, 0)
	want := "SELECT status, COUNT(*) AS cnt, COALESCE(SUM(total), 0) AS total_sum FROM orders GROUP BY status"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 0 {
		t.Errorf("args = %v, want empty", args)
	}
}

func TestBuildGroupBySQLHaving(t *testing.T) {
	query, args := BuildGroupBySQL("orders", []string{"status"}, []GroupAgg{{Fn: "COUNT", Alias: "count"}},
		[]Condition{NewIntField("owner_id").Eq(7)}, []string{"count DESC"}, 10, 2,
		AnyOf(NewIntField("COUNT(*)").Gt(1), NewStringField("status").Eq("OPEN")),
		NewIntField("COALESCE(SUM(points), 0)").Gte(4))
	want := "SELECT COUNT(*) AS count FROM orders WHERE owner_id = $1 GROUP BY status HAVING ((COUNT(*) > $2 OR status = $3) AND COALESCE(SUM(points), 0) >= $4) ORDER BY count DESC LIMIT $5 OFFSET $6"
	if query != want {
		t.Fatalf("query=%q want=%q", query, want)
	}
	wantArgs := []any{int64(7), int64(1), "OPEN", int64(4), 10, 2}
	if len(args) != len(wantArgs) {
		t.Fatal(args)
	}
	for index := range args {
		if args[index] != wantArgs[index] {
			t.Fatalf("argument %d = %v want %v", index, args[index], wantArgs[index])
		}
	}
}

func TestGroupExpressionOnlyAllocatesDestination(t *testing.T) {
	for _, aggregate := range []GroupAgg{{Fn: "COUNT"}, {Fn: "SUM", Col: "points"}, {Fn: "MIN", Col: "points"}} {
		allocations := testing.AllocsPerRun(100, func() {
			var destination strings.Builder
			destination.Grow(64)
			appendGroupExpression(&destination, aggregate)
			if destination.Len() == 0 {
				t.Fatal("empty expression")
			}
		})
		if allocations != 1 {
			t.Fatalf("%s: got %g allocations, want only the destination allocation", aggregate.Fn, allocations)
		}
	}
}

func TestGroupAggSQLExpression(t *testing.T) {
	for _, test := range []struct {
		column GroupAgg
		want   string
	}{
		{GroupAgg{Col: "status", Alias: "ignored"}, "status"},
		{GroupAgg{Fn: "COUNT"}, "COUNT(*)"},
		{GroupAgg{Fn: "SUM", Col: "points"}, "COALESCE(SUM(points), 0)"},
		{GroupAgg{Fn: "AVG", Col: "points"}, "COALESCE(AVG(points), 0)"},
		{GroupAgg{Fn: "MIN", Col: "points"}, "MIN(points)"},
	} {
		if got := test.column.SQLExpression(); got != test.want {
			t.Fatalf("got %q want %q", got, test.want)
		}
	}
}

func TestBuildGroupBySQLNilHaving(t *testing.T) {
	query, args := BuildGroupBySQL("orders", []string{"status"}, []GroupAgg{{Col: "status"}}, nil, nil, 0, 0, nil)
	if query != "SELECT status FROM orders GROUP BY status HAVING TRUE" || len(args) != 0 {
		t.Fatal(query, args)
	}
}

func TestBuildGroupBySQLExplicitProjection(t *testing.T) {
	sql, args := BuildGroupBySQL("orders", []string{"status", "owner_id"}, []GroupAgg{
		{Fn: "COUNT", Alias: "total"},
		{Col: "owner_id", Alias: "owner"},
		{Fn: "MIN", Col: "amount", Alias: "minimum"},
	}, nil, nil, 0, 0)
	want := "SELECT COUNT(*) AS total, owner_id AS owner, MIN(amount) AS minimum FROM orders GROUP BY status, owner_id"
	if sql != want || len(args) != 0 {
		t.Fatalf("projection changed: sql=%q args=%v", sql, args)
	}
}

func TestBuildGroupBySQLWithConditions(t *testing.T) {
	conds := []Condition{NewIntField("project_id").Eq(1)}
	sql, args := BuildGroupBySQL("traces", []string{"api_name", "status_code"}, []GroupAgg{
		{Col: "api_name"},
		{Col: "status_code"},
		{Fn: "COUNT", Alias: "cnt"},
		{Fn: "MAX", Col: "timestamp", Alias: "last_seen"},
	}, conds, []string{"cnt DESC"}, 10, 5)
	if !strings.Contains(sql, "GROUP BY api_name, status_code") {
		t.Errorf("missing GROUP BY: %s", sql)
	}
	if !strings.Contains(sql, "WHERE project_id = $1") {
		t.Errorf("missing WHERE: %s", sql)
	}
	if !strings.Contains(sql, "ORDER BY cnt DESC") {
		t.Errorf("missing ORDER BY: %s", sql)
	}
	if !strings.Contains(sql, "LIMIT $2") {
		t.Errorf("missing LIMIT: %s", sql)
	}
	if !strings.Contains(sql, "OFFSET $3") {
		t.Errorf("missing OFFSET: %s", sql)
	}
	if len(args) != 3 || args[0] != int64(1) || args[1] != 10 || args[2] != 5 {
		t.Errorf("args = %v", args)
	}
}

func TestIntRangeNormal(t *testing.T) {
	got, err := IntRange(1, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got[0] != 1 || got[4] != 5 {
		t.Errorf("IntRange(1,5) = %v", got)
	}
}

func TestIntRangeInverted(t *testing.T) {
	got, err := IntRange(5, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Errorf("IntRange(5,1) should return nil, got %v", got)
	}
}

func TestIntRangeSingle(t *testing.T) {
	got, err := IntRange(3, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != 3 {
		t.Errorf("IntRange(3,3) = %v", got)
	}
}

func TestBuildUpdateSQLAtomic(t *testing.T) {
	sets := []SetField{
		{Col: "counter", Val: 1, Atomic: "+"},
		{Col: "name", Val: "alice"},
	}
	conds := []Condition{NewIntField("id").Eq(1)}
	sql, args := BuildUpdateSQL("users", sets, conds)
	want := "UPDATE users SET counter = counter + $1, name = $2 WHERE id = $3"
	if sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
	if len(args) != 3 {
		t.Errorf("args len = %d, want 3", len(args))
	}
}

func TestSelectWindowOnlyAllocatesSQLAndBindings(t *testing.T) {
	for _, window := range []struct{ limit, offset int }{{1, 0}, {0, 1}, {1, 2}} {
		n := testing.AllocsPerRun(100, func() {
			sql, args := BuildSelectSQL("jobs", nil, nil, nil, window.limit, window.offset)
			if len(sql) == 0 || len(args) == 0 {
				t.Fatalf("missing SQL or bindings for %+v", window)
			}
		})
		if n > 2 {
			t.Errorf("window %+v allocated %g times, want only SQL and bindings", window, n)
		}
	}
}
