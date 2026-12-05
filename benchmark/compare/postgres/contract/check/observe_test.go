package check

import "testing"

func TestObservation(t *testing.T) {
	r := new(Observation)
	r.Query("SELECT id FROM posts")
	r.Body(7, 11)
	got := r.Snapshot(100, 200)
	if len(got.SQL) != 1 || got.RequestBytes != 7 || got.ResponseBytes != 11 {
		t.Fatal(got)
	}
	r.Reset()
	got = r.Snapshot(100, 200)
	if len(got.SQL) != 0 || got.RequestBytes != 100 || got.ResponseBytes != 200 {
		t.Fatal(got)
	}
	r.Body(0, 0)
	if got := r.Snapshot(100, 200); got.ResponseBytes != 0 {
		t.Fatal(got)
	}
}
