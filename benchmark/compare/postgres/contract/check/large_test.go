package check

import (
	"encoding/json"
	"testing"
)

func TestLargeCorpus(t *testing.T) {
	cases := largeCases(t)
	if len(cases) != 3 {
		t.Fatal(len(cases))
	}
	for _, tc := range cases {
		var body struct {
			Data struct {
				Items                 []map[string]json.RawMessage
				Total, Page, PageSize int
			}
		}
		if err := json.Unmarshal([]byte(tc.response), &body); err != nil {
			t.Fatal(err)
		}
		count, first, last, page := 100, "1", "100", 1
		if tc.name == "last page" {
			count, first, last, page = 28, "101", "128", 2
		}
		if len(body.Data.Items) != count || body.Data.Total != 128 || body.Data.Page != page || body.Data.PageSize != 100 {
			t.Fatal(body.Data.Total, len(body.Data.Items), body.Data.Page)
		}
		if string(body.Data.Items[0]["id"]) != first || string(body.Data.Items[count-1]["id"]) != last {
			t.Fatal("unexpected IDs")
		}
		_, wide := body.Data.Items[0]["content"]
		if wide != (tc.name == "wide list") {
			t.Fatal("wrong projection")
		}
	}
}
