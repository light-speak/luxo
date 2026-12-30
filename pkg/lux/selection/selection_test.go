package selection

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/str"
)

func TestWithoutLoadedRelation(t *testing.T) {
	for _, tc := range []struct {
		name, requested, loaded, want string
		absent                        bool
	}{
		{name: "fully loaded", requested: "parent{name}", loaded: "parent{name,id}"},
		{name: "nested covered", requested: "parent{parent{name}}", loaded: "parent{id,parent{name}}"},
		{name: "missing column", requested: "parent{name}", loaded: "parent{id}", want: "parent{name}"},
		{name: "missing child", requested: "parent{parent{name}}", loaded: "parent{parent}", want: "parent{parent{name}}"},
		{name: "missing relation", requested: "parent{name}", loaded: "author{name}", want: "parent{name}"},
		{name: "partial grandchild cannot cover all", requested: "parent{parent}", loaded: "parent{parent{id}}", want: "parent{parent}"},
		{name: "same child at different levels", requested: "parent{parent{id,name}}", loaded: "parent{name,parent{id}}", want: "parent{parent{id,name}}"},
		{name: "known absent", requested: "parent{name},author{name}", absent: true, want: "author{name}"},
		{name: "keep other fields", requested: "id,parent{name},author{name}", loaded: "parent{name}", want: "id,author{name}"},
		{name: "relation not requested", requested: "id,parent", loaded: "parent{name}", want: "id,parent"},
		{name: "keep preceding fields", requested: "id,parent{name}", loaded: "parent{name}", want: "id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := Parse(tc.requested)
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := Parse(tc.loaded)
			if err != nil {
				t.Fatal(err)
			}
			if got := Format(WithoutLoadedRelation(request, loaded, "parent", tc.absent)); got != tc.want {
				t.Fatalf("unloaded selection = %q, want %q", got, tc.want)
			}
			if got := Format(request); got != tc.requested {
				t.Fatalf("request selection changed: %q", got)
			}
		})
	}
}

func TestReadProjectionDefersOnlyResponseAggregates(t *testing.T) {
	ledger := ReadProjection{
		Stored: []*Field{{Name: "id"}, {Name: "ref"}},
		Keys:   map[string]*Field{"amount": {Name: "ref"}, "count": {Name: "ref"}},
	}
	box := ReadProjection{Stored: []*Field{{Name: "name"}, {Name: "ledger"}}, Children: map[string]ReadProjection{"ledger": ledger}}
	for _, tc := range []struct {
		fields []*Field
		want   string
	}{
		{nil, "name,ledger{id,ref}"},
		{[]*Field{}, ""},
		{[]*Field{{Name: "ledger"}}, "ledger{id,ref}"},
		{[]*Field{{Name: "ledger", Children: []*Field{}}}, "ledger"},
		{[]*Field{{Name: "ledger", Children: []*Field{{Name: "amount"}, {Name: "count"}, {Name: "id"}}}}, "ledger{ref,id}"},
		{[]*Field{{Name: "ledger", Children: []*Field{{Name: "ref"}, {Name: "count"}}}}, "ledger{ref}"},
		{[]*Field{{Name: "ledger", Children: []*Field{{Name: "amount"}, {Name: "ref"}}}}, "ledger{ref}"},
	} {
		initial := Format(tc.fields)
		got := box.Select(tc.fields)
		if got == nil || Format(got) != tc.want || Format(tc.fields) != initial {
			t.Fatalf("select %q got %q, want %q", initial, Format(got), tc.want)
		}
	}
	unchanged := []*Field{nil, {Name: "name"}, {Name: "ledger", Children: []*Field{{Name: "id"}}}}
	if n := testing.AllocsPerRun(100, func() {
		if &box.Select(unchanged)[0] != &unchanged[0] {
			t.Fatal("changed storage-only selection")
		}
	}); n != 0 {
		t.Fatalf("unexpected allocations on storage-only selection %v", n)
	}
}

func TestAtBorrowsSubtreesAndPreservesAllVersusEmpty(t *testing.T) {
	leaves := []*Field{{Name: "café"}, {Name: "id"}}
	empty := []*Field{}
	fields := []*Field{nil, {Name: "box", Children: []*Field{{Name: "value", Children: leaves}}}, {Name: "all"}, {Name: "tag", Children: empty}}
	if got := At(fields, "box", "value"); !slices.Equal(got, leaves) || &got[0] != &leaves[0] {
		t.Fatal("selected subtree was copied or changed", got)
	}
	if At(nil, "box", "value") != nil || At(fields, "all", "value") != nil {
		t.Fatal("nil all-fields contract was lost")
	}
	for _, path := range [][]string{{"missing"}, {"box", "missing"}, {"tag"}, {"tag", "value"}} {
		if got := At(fields, path...); got == nil || len(got) != 0 {
			t.Fatal("missing/tag-only path became all fields", path, got)
		}
	}
	if got := At(fields); !slices.Equal(got, fields) {
		t.Fatal("empty path changed the selection")
	}
	if allocations := testing.AllocsPerRun(100, func() { _ = At(fields, "box", "value") }); allocations != 0 {
		t.Fatal("subtree lookup allocated", allocations)
	}
}

func TestIncludesAny(t *testing.T) {
	if !IncludesAny(nil, "total") || IncludesAny(nil) || IncludesAny([]*Field{}, "total") {
		t.Fatal("all-fields and empty selection semantics differ")
	}
	fields := []*Field{nil, {Name: "id"}, {Name: "total"}}
	if !IncludesAny(fields, "count", "total") || IncludesAny(fields, "count", "ref") {
		t.Fatal("wrong fields matched")
	}
}

func TestParseEmpty(t *testing.T) {
	fields, err := Parse("")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 0 {
		t.Errorf("expected 0 fields, got %d", len(fields))
	}
}

func TestFormatCanonicalSelection(t *testing.T) {
	fields, err := Parse(" id , project { id , owner { name } } ")
	if err != nil {
		t.Fatal(err)
	}
	if got := Format(fields); got != "id,project{id,owner{name}}" {
		t.Fatalf("Format() = %q", got)
	}
	if got := Format(nil); got != "" {
		t.Fatalf("Format(nil) = %q", got)
	}
}

func TestParseOnlySpaces(t *testing.T) {
	fields, err := Parse("   ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 0 {
		t.Error("spaces-only should return empty")
	}
}

func TestParseSingleField(t *testing.T) {
	fields, err := Parse("name")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 1 || fields[0].Name != "name" {
		t.Errorf("expected [name], got %v", fields)
	}
	if fields[0].Children != nil {
		t.Error("leaf field should have nil children")
	}
}

func TestParseMultipleFields(t *testing.T) {
	fields, err := Parse("name,email,age")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"name", "email", "age"}
	if len(fields) != len(want) {
		t.Fatalf("expected %d fields, got %d", len(want), len(fields))
	}
	for i, f := range fields {
		if f.Name != want[i] {
			t.Errorf("field %d: expected '%s', got '%s'", i, want[i], f.Name)
		}
	}
}

func TestParseWithSpaces(t *testing.T) {
	fields, err := Parse(" name , email , age ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 3 {
		t.Fatalf("expected 3 fields, got %d", len(fields))
	}
	if fields[0].Name != "name" || fields[1].Name != "email" || fields[2].Name != "age" {
		t.Error("fields with spaces parsed incorrectly")
	}
}

func TestParseUnderscore(t *testing.T) {
	fields, err := Parse("_id,first_name,__internal")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 3 {
		t.Fatalf("expected 3 fields, got %d", len(fields))
	}
	if fields[0].Name != "_id" || fields[1].Name != "first_name" || fields[2].Name != "__internal" {
		t.Error("underscore fields not parsed correctly")
	}
}

func TestParseCamelCase(t *testing.T) {
	fields, err := Parse("firstName,lastName,createdAt")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 3 {
		t.Fatalf("expected 3 fields, got %d", len(fields))
	}
	if fields[0].Name != "firstName" || fields[2].Name != "createdAt" {
		t.Error("camelCase fields not parsed correctly")
	}
}

func TestParseNestedOneLevel(t *testing.T) {
	fields, err := Parse("name,posts{title,content}")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(fields))
	}
	if fields[0].Name != "name" || fields[0].Children != nil {
		t.Error("first field should be leaf 'name'")
	}
	posts := fields[1]
	if posts.Name != "posts" || len(posts.Children) != 2 {
		t.Fatalf("posts should have 2 children, got %d", len(posts.Children))
	}
	if posts.Children[0].Name != "title" || posts.Children[1].Name != "content" {
		t.Error("posts children should be title, content")
	}
}

func TestMergePreservesNestedSelections(t *testing.T) {
	left := []*Field{{Name: "id"}, {Name: "project", Children: []*Field{{Name: "id"}, {Name: "owner", Children: []*Field{{Name: "id"}}}}}}
	right := []*Field{{Name: "title"}, {Name: "project", Children: []*Field{{Name: "name"}, {Name: "owner", Children: []*Field{{Name: "username"}}}}}}

	merged := Merge(left, right)
	if got := Format(merged); got != "id,project{id,owner{id,username},name},title" {
		t.Fatalf("Merge() = %q", got)
	}
	if got := Format(left); got != "id,project{id,owner{id}}" {
		t.Fatalf("Merge() mutated left input: %q", got)
	}
	if merged[0].Children != nil {
		t.Fatalf("Merge() changed scalar leaf into an object selection: %#v", merged[0])
	}
}

func TestMergeAllSelectionDominatesAndEnsureFieldCopies(t *testing.T) {
	partial := []*Field{{Name: "name"}}
	if merged := Merge(nil, partial); merged != nil {
		t.Fatalf("Merge(nil, partial) = %#v", merged)
	}
	ensured := EnsureField(partial, "id")
	if got := Format(ensured); got != "name,id" {
		t.Fatalf("EnsureField() = %q", got)
	}
	if got := Format(partial); got != "name" {
		t.Fatalf("EnsureField() mutated input: %q", got)
	}
	if EnsureField(nil, "id") != nil {
		t.Fatal("EnsureField(nil) must preserve select-all")
	}
	existing := EnsureField(partial, "name")
	if len(existing) != 1 || existing[0] != partial[0] {
		t.Fatalf("EnsureField(existing) = %#v", existing)
	}
}

func TestMergeLeafSelectionDominatesNestedSelection(t *testing.T) {
	left := []*Field{{Name: "project"}}
	right := []*Field{{Name: "project", Children: []*Field{{Name: "name"}}}}
	merged := Merge(left, right)
	if got := Format(merged); got != "project" {
		t.Fatalf("Merge() = %q, want leaf selection", got)
	}
	if cloneField(nil) != nil {
		t.Fatal("cloneField(nil) must return nil")
	}
}

func TestMergeReadOnlySelectionSemantics(t *testing.T) {
	empty := []*Field{}
	partial := []*Field{{Name: "id"}}
	if MergeReadOnly(nil, partial) != nil || MergeReadOnly(partial, nil) != nil {
		t.Fatal("select-all must dominate in both orders")
	}
	if got := MergeReadOnly(empty, empty); got == nil || len(got) != 0 {
		t.Fatalf("explicit empty selections merged to %#v", got)
	}

	left := []*Field{
		{Name: "first"},
		{Name: "project", Children: []*Field{{Name: "earlier"}}},
		{Name: "project", Children: []*Field{{Name: "later"}}},
		{Name: "whole"},
		{Name: "cleared", Children: []*Field{{Name: "before"}}},
		{Name: "explicit", Children: []*Field{}},
		{Name: "unaffected", Children: []*Field{{Name: "child"}}},
	}
	right := []*Field{
		{Name: "new", Children: []*Field{{Name: "one"}}},
		{Name: "project", Children: []*Field{{Name: "added"}}},
		{Name: "project", Children: []*Field{{Name: "again"}}},
		{Name: "whole", Children: []*Field{{Name: "ignored"}}},
		{Name: "cleared"},
		{Name: "explicit", Children: []*Field{}},
		{Name: "new", Children: []*Field{{Name: "two"}}},
		{Name: "last"},
	}

	leftBefore, rightBefore := Format(left), Format(right)
	merged := MergeReadOnly(left, right)
	if want := Format(Merge(left, right)); Format(merged) != want {
		t.Fatalf("got %q, want %q", Format(merged), want)
	}
	if merged[3].Children != nil || merged[4].Children != nil || merged[5].Children == nil {
		t.Fatal("merged selection changed select-all, leaf or explicit empty semantics")
	}
	if merged[6] != left[6] || merged[8] != right[7] || merged[2] == left[2] {
		t.Fatal("merged selection did not preserve untouched fields or copied a changed field in place")
	}
	if Format(left) != leftBefore || Format(right) != rightBefore {
		t.Fatal("merging modified an input")
	}
	if got, want := Format(MergeReadOnly(empty, right)), Format(Merge(empty, right)); got != want {
		t.Fatalf("an empty left selection lost the right-side duplicate rules: %q, want %q", got, want)
	}
	if got, want := Format(MergeReadOnly(left, empty)), leftBefore; got != want {
		t.Fatalf("an empty right selection rewrote left-side siblings: %q, want %q", got, want)
	}
	if got, want := Format(MergeReadOnly(left, left)), Format(Merge(left, left)); got != want {
		t.Fatalf("identical inputs skipped duplicate handling: %q, want %q", got, want)
	}

	writable := Merge(left, right)
	writable[6].Children[0].Name = "changed"
	if left[6].Children[0].Name != "child" {
		t.Fatal("Merge returned a borrowed subtree")
	}
}

func TestMergeReadOnlyDistinguishesSharedSliceLengths(t *testing.T) {
	left := []*Field{{Name: "l1"}, {Name: "l2"}}
	right := []*Field{{Name: "r1"}, {Name: "r2"}}
	merged := MergeReadOnly([]*Field{
		{Name: "short", Children: left[:1]},
		{Name: "longLeft", Children: left},
		{Name: "longRight", Children: left[:1]},
		{Name: "longBoth", Children: left},
		{Name: "swapped", Children: right[:1]},
	}, []*Field{
		{Name: "short", Children: right[:1]},
		{Name: "longLeft", Children: right[:1]},
		{Name: "longRight", Children: right},
		{Name: "longBoth", Children: right},
		{Name: "swapped", Children: left[:1]},
	})
	want := "short{l1,r1},longLeft{l1,l2,r1},longRight{l1,r1,r2},longBoth{l1,l2,r1,r2},swapped{r1,l1}"
	if got := Format(merged); got != want {
		t.Fatalf("merged selection = %q, want %q", got, want)
	}
}

func TestMergeReadOnlySharesOverlappingSubtrees(t *testing.T) {
	const depth = 12
	for _, leaf := range []string{"id", "title"} {
		t.Run(leaf, func(t *testing.T) {
			left := sharedBinarySelection(depth, "id")
			right := sharedBinarySelection(depth, leaf)
			merged := MergeReadOnly(left, right)
			for range depth {
				if len(merged) != 2 || merged[0].Name != "left" || merged[1].Name != "right" {
					t.Fatal("merged selection lost a branch")
				}
				if len(merged[0].Children) == 0 || len(merged[1].Children) == 0 || &merged[0].Children[0] != &merged[1].Children[0] {
					t.Fatal("merged selection expanded a shared pair a second time")
				}
				merged = merged[0].Children
			}
			want := "id"
			if leaf != "id" {
				want += "," + leaf
			}
			if got := Format(merged); got != want {
				t.Fatalf("leaf selection = %q, want %q", got, want)
			}
		})
	}
}

func TestMergeReadOnlyKeepsUnchangedDuplicateBranches(t *testing.T) {
	left := []*Field{{Name: "id"}}
	right := []*Field{{Name: "id"}}
	for range 6 {
		left = []*Field{{Name: "item", Children: left}, {Name: "item", Children: left}}
		right = []*Field{{Name: "item", Children: right}, {Name: "item", Children: right}}
	}
	if merged := MergeReadOnly(left, right); &merged[0] != &left[0] {
		t.Fatal("an unchanged merge rebuilt the shared duplicate branches")
	}
}

func sharedBinarySelection(depth int, leaf string) []*Field {
	fields := []*Field{{Name: leaf}}
	for range depth {
		fields = []*Field{{Name: "left", Children: fields}, {Name: "right", Children: fields}}
	}
	return fields
}

func TestParseNestedWithSpaces(t *testing.T) {
	fields, err := Parse("name , posts { title , content } ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(fields))
	}
	if fields[1].Name != "posts" || len(fields[1].Children) != 2 {
		t.Error("nested with spaces parsed incorrectly")
	}
}

func TestParseDeepNesting(t *testing.T) {
	input := "name,posts{title,comments{content,user{name,avatar}}}"
	fields, err := Parse(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(fields))
	}

	posts := fields[1]
	if posts.Name != "posts" || len(posts.Children) != 2 {
		t.Fatal("posts should have 2 children")
	}

	comments := posts.Children[1]
	if comments.Name != "comments" || len(comments.Children) != 2 {
		t.Fatal("comments should have 2 children")
	}

	user := comments.Children[1]
	if user.Name != "user" || len(user.Children) != 2 {
		t.Fatal("user should have 2 children")
	}
	if user.Children[0].Name != "name" || user.Children[1].Name != "avatar" {
		t.Error("user children should be name, avatar")
	}
}

func TestParseMultipleNested(t *testing.T) {
	fields, err := Parse("posts{title},comments{content}")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(fields))
	}
	if fields[0].Name != "posts" || len(fields[0].Children) != 1 {
		t.Error("posts wrong")
	}
	if fields[1].Name != "comments" || len(fields[1].Children) != 1 {
		t.Error("comments wrong")
	}
}

// Build a{b{c{...}}} with n levels
func buildDeepInput(depth int) string {
	var b strings.Builder
	for i := range depth {
		if i > 0 {
			b.WriteByte('{')
		}
		b.WriteByte(byte('a' + i%26))
	}
	for range depth - 1 {
		b.WriteByte('}')
	}
	return b.String()
}

func TestParseDeep10Levels(t *testing.T) {
	input := buildDeepInput(10)
	fields, err := Parse(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Walk down 10 levels
	f := fields
	for i := range 10 {
		if len(f) != 1 {
			t.Fatalf("level %d: expected 1 field, got %d", i, len(f))
		}
		expected := string(rune('a' + i%26))
		if f[0].Name != expected {
			t.Fatalf("level %d: expected '%s', got '%s'", i, expected, f[0].Name)
		}
		if i < 9 {
			f = f[0].Children
		}
	}
	if f[0].Children != nil {
		t.Error("deepest field should be leaf")
	}
}

// Error cases

func TestErrorTrailingComma(t *testing.T) {
	_, err := Parse("name,email,")
	if err == nil {
		t.Fatal("expected error for trailing comma")
	}
}

func TestErrorEmptyBraces(t *testing.T) {
	_, err := Parse("posts{}")
	if err == nil {
		t.Fatal("expected error for empty braces")
	}
}

func TestErrorUnclosedBrace(t *testing.T) {
	_, err := Parse("posts{title")
	if err == nil {
		t.Fatal("expected error for unclosed brace")
	}
}

func TestErrorNestedUnclosed(t *testing.T) {
	_, err := Parse("posts{comments{content}")
	if err == nil {
		t.Fatal("expected error for nested unclosed brace")
	}
}

func TestErrorExtraCloseBrace(t *testing.T) {
	_, err := Parse("name}")
	if err == nil {
		t.Fatal("expected error for extra close brace")
	}
}

func TestErrorUnexpectedChar(t *testing.T) {
	_, err := Parse("name;email")
	if err == nil {
		t.Fatal("expected error for unexpected character")
	}
}

func TestErrorStartsWithNumber(t *testing.T) {
	_, err := Parse("123field")
	if err == nil {
		t.Fatal("expected error for field starting with number")
	}
}

func TestErrorCommaOnly(t *testing.T) {
	_, err := Parse(",")
	if err == nil {
		t.Fatal("expected error for comma only")
	}
}

func TestErrorDoubleComma(t *testing.T) {
	_, err := Parse("name,,email")
	if err == nil {
		t.Fatal("expected error for double comma")
	}
}

func TestErrorFirstFieldBadNested(t *testing.T) {
	// Error in first parseField call (line 46)
	_, err := Parse("posts{}")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestErrorSecondFieldBadNested(t *testing.T) {
	// Error in loop parseField call (line 61)
	_, err := Parse("name,posts{}")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestErrorNestedCommaUnclosed(t *testing.T) {
	// Error propagation from nested parseList through loop parseField
	_, err := Parse("name,posts{title,comments{}")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestSQLColumnsNil(t *testing.T) {
	cols := SQLColumns(nil)
	if cols != nil {
		t.Errorf("nil fields should return nil, got %v", cols)
	}
}

func TestSQLColumnsEmpty(t *testing.T) {
	cols := SQLColumns([]*Field{})
	if cols != nil {
		t.Errorf("empty fields should return nil, got %v", cols)
	}
}

func TestSQLColumnsLeafOnly(t *testing.T) {
	fields, _ := Parse("name,email,avatar")
	cols := SQLColumns(fields)
	// Should include id + selected fields
	if len(cols) != 4 {
		t.Fatalf("expected 4 cols (id+3), got %d: %v", len(cols), cols)
	}
	if cols[0] != "id" {
		t.Error("first col should be id")
	}
}

func TestSQLColumnsSkipsRelation(t *testing.T) {
	fields, _ := Parse("name,posts{title}")
	cols := SQLColumns(fields)
	// posts has Children → skipped
	for _, c := range cols {
		if c == "posts" {
			t.Error("relation field should be skipped")
		}
	}
}

func TestSQLColumnsIdAlreadySelected(t *testing.T) {
	fields, _ := Parse("id,name")
	cols := SQLColumns(fields)
	// Should not duplicate id
	count := 0
	for _, c := range cols {
		if c == "id" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("id should appear once, got %d", count)
	}
}

func TestSQLColumnsCamelToSnake(t *testing.T) {
	fields, _ := Parse("userId,createdAt")
	cols := SQLColumns(fields)
	found := map[string]bool{}
	for _, c := range cols {
		found[c] = true
	}
	if !found["user_id"] {
		t.Error("userId should become user_id")
	}
	if !found["created_at"] {
		t.Error("createdAt should become created_at")
	}
}

func TestToSnakeCase(t *testing.T) {
	tests := []struct{ in, want string }{
		{"userId", "user_id"},
		{"createdAt", "created_at"},
		{"name", "name"},
		{"ID", "id"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := str.ToSnakeCase(tt.in); got != tt.want {
			t.Errorf("str.ToSnakeCase(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSQLColumnsOnlyRelations(t *testing.T) {
	// All fields have Children (relations) — only "id" is collected, so should return nil (SELECT *)
	fields := []*Field{
		{Name: "posts", Children: []*Field{{Name: "title"}}},
		{Name: "comments", Children: []*Field{{Name: "content"}}},
	}
	cols := SQLColumns(fields)
	if cols != nil {
		t.Errorf("only-relation fields should return nil (SELECT *), got %v", cols)
	}
}

func TestSQLColumnsOrWithSelect(t *testing.T) {
	fields := []*Field{{Name: "id"}, {Name: "name"}}
	fallback := []string{"id", "name", "email"}
	got := SQLColumnsOr(fields, fallback)
	// Should use SQLColumns result, not fallback
	if len(got) != 2 {
		t.Fatalf("expected 2 cols from SQLColumns, got %d: %v", len(got), got)
	}
}

func TestSQLColumnsOrWithoutSelect(t *testing.T) {
	fallback := []string{"id", "name", "email"}
	got := SQLColumnsOr(nil, fallback)
	if len(got) != 3 || got[2] != "email" {
		t.Fatalf("expected fallback cols, got %v", got)
	}
}

func TestParseUnicodeIdentifiers(t *testing.T) {
	const input = "café,中文2{𐐀_name},_é"
	fields, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	if got := Format(fields); got != input {
		t.Fatalf("Unicode wire names changed: %q", got)
	}
	if got := SQLColumns(fields); strings.Join(got, ",") != "id,café,_é" {
		t.Fatalf("unexpected scalar SQL fields: %v", got)
	}
	for _, invalid := range []string{"2café", "café²", "e\u0301", "😀", "字\u200d", "\xff", "ok,\xff", "𐐀\xff"} {
		t.Run(invalid, func(t *testing.T) {
			if _, err := Parse(invalid); err == nil {
				t.Fatalf("accepted invalid identifier %q", invalid)
			}
		})
	}
}

func TestWithColumnPreservesOrderAndBackingArray(t *testing.T) {
	cols := make([]string, 0, 3)
	cols = WithColumn(cols, "title")
	cols = WithColumn(cols, "author_id")
	cols[:cap(cols)][2] = "untouched"
	got := WithColumn(cols, "author_id")
	if !slices.Equal(got, []string{"title", "author_id"}) || &got[0] != &cols[0] || got[:cap(got)][2] != "untouched" {
		t.Fatalf("duplicate column changed selection: %v", got)
	}
	if got := WithColumn(nil, "id"); !slices.Equal(got, []string{"id"}) {
		t.Fatal(got)
	}
}

func TestForReadCopiesHeaderOnly(t *testing.T) {
	type query struct {
		columns []string
		filters []int
	}
	original := query{columns: []string{"title"}, filters: []int{5}}
	read := ForRead(&original)
	read.columns = []string{"name"}
	if &read.filters[0] != &original.filters[0] || original.columns[0] != "title" {
		t.Fatalf("query header was reused or filters were copied: %+v", read)
	}
}

func TestProjectionChangesIdentifyLocalWork(t *testing.T) {
	keys := ReadProjection{Keys: map[string]*Field{"notes": {Name: "id"}}, Children: make(map[string]ReadProjection)}
	keys.Children["friend"] = keys
	for _, sample := range []struct {
		selection, owner string
		local            bool
	}{
		{"id,friend{id}", "id,friend{id}", false},
		{"notes{id},id", "id", true},
		{"friend{notes{id}},notes{id}", "friend{id},id", true},
		{"notes{id},friend{id},id", "friend{id},id", true},
	} {
		fields, err := Parse(sample.selection)
		if err != nil {
			t.Fatal(err)
		}
		owner, local := keys.SelectWithChanges(fields)
		if local != sample.local || Format(owner) != sample.owner || Format(fields) != sample.selection {
			t.Errorf("%s projected to %s, local=%t, input now %s", sample.selection, Format(owner), local, Format(fields))
		}
		if !local && &owner[0] != &fields[0] {
			t.Fatal("copied owner-only fields")
		}
	}
}
