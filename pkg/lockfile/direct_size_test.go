package lockfile

import (
	"math"
	"strings"
	"testing"
)

func TestLockJSONReservationSaturates(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial lockJSONReservation
		bytes   int
		texts   []string
		want    lockJSONReservation
	}{
		{"empty", 0, 0, nil, 0},
		{"fixed bytes and strings", 12, 7, []string{"ab", "λ"}, 23},
		{"escape ASCII and JavaScript separators", 0, 0, []string{"<\x00\n", "\U00020000\u2028\u2029"}, 30},
		{"exact limit", maxLockJSONReservation - 4, 2, []string{"ab"}, maxLockJSONReservation},
		{"bytes would overflow int", 12, math.MaxInt, []string{"ab"}, maxLockJSONReservation},
		{"strings exceed the limit", maxLockJSONReservation - 3, 0, []string{"λ", "λ"}, maxLockJSONReservation},
		{"escaped text exceeds the limit", maxLockJSONReservation - 4, 0, []string{"<"}, maxLockJSONReservation},
		{"stays saturated", maxLockJSONReservation, math.MaxInt, []string{"ab"}, maxLockJSONReservation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			size := tc.initial
			size.add(tc.bytes, tc.texts...)
			if size != tc.want {
				t.Fatalf("size hint = %d, want %d", size, tc.want)
			}
		})
	}
}

func TestLockJSONReservationDoesNotLimitEncodedBytes(t *testing.T) {
	lf := snapshotFixture()
	o := lf.Models["M"]
	initial := assertLockEncodingReference(t, lf)
	prefix := len(initial) - len(o.Service)
	count := maxLockJSONReservation/6 + 1
	o.Service = strings.Repeat("<", count)
	if got := lockJSONSizeHint(lf); got != maxLockJSONReservation {
		t.Fatalf("size hint = %d, want %d", got, maxLockJSONReservation)
	}
	data, err := lf.Encode()
	if err != nil || len(data) != prefix+6*count {
		t.Fatalf("encoded %d bytes for a %d-byte document: %v", len(data), prefix+6*count, err)
	}
}

func TestLockJSONReservationAccountsForSealedKind(t *testing.T) {
	lf := New()
	payload := &ModelLock{Service: "s", NextID: 1, Fields: map[string]Field{}}
	lf.Types = map[string]*ModelLock{"Choice": payload}
	ordinary := lockJSONSizeHint(lf)
	payload.Kind = "sealed"
	sealed := lockJSONSizeHint(lf)
	if sealed <= ordinary+len(payload.Kind) {
		t.Fatalf("size hint for sealed type did not reserve space for the kind member: %d → %d", ordinary, sealed)
	}
	assertLockEncodingReference(t, lf)
}
