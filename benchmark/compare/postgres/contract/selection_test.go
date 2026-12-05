package contract

import (
	"reflect"
	"testing"
)

func TestSelectionContract(t *testing.T) {
	for _, tc := range []struct {
		input   string
		columns []string
	}{
		{"id,title,views,user{name,id}", []string{"id", "title", "views", "user_id"}},
		{"userId,user{name}", []string{"user_id"}},
		{"user{id}", []string{"user_id"}},
	} {
		selection, err := ParseSelection(tc.input)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(selection.Columns(), tc.columns) {
			t.Fatalf("%s: columns=%v", tc.input, selection.Columns())
		}
	}
	for _, input := range []string{"", "id,", ",id", "id title", "id,id", "password", "id;DROP TABLE posts", "user", "user{}", "user{name,email}", "user{name", "user{name}}", "user{user{id}}", "userId{name}", "user{name,name}", "user{name},user{id}"} {
		if _, err := ParseSelection(input); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
}
