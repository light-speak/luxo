package api

import (
	"github.com/light-speak/luxo/pkg/lux/auth"
	"github.com/light-speak/luxo/pkg/lux/errors"
	"testing"
	"time"
)

func TestIdentityReaderPreservesValidityAndShortCircuit(t *testing.T) {
	cfg := &auth.Config{Secret: "identity-reader-test", Expires: time.Hour}
	token, err := auth.Sign(cfg, func(dst []byte) ([]byte, error) {
		return append(dst, `{"id":0,"role":"","enabled":false,"score":0.5}`...), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := auth.Verify(cfg, token)
	if err != nil {
		t.Fatal(err)
	}
	for name, check := range map[string]func(*IdentityReader) bool{
		"float":    func(r *IdentityReader) bool { return r.Float("score") == 0.5 },
		"zero":     func(r *IdentityReader) bool { return r.Int("id") == 0 },
		"empty":    func(r *IdentityReader) bool { return r.String("role") == "" },
		"false":    func(r *IdentityReader) bool { return !r.Bool("enabled") },
		"short-or": func(r *IdentityReader) bool { return r.Int("id") == 0 || r.String("missing") == "" },
	} {
		t.Run(name, func(t *testing.T) {
			r := NewIdentityReader(claims)
			if !r.Allowed(check(&r)) {
				t.Fatal("valid value rejected")
			}
		})
	}
	for name, check := range map[string]func(*IdentityReader) bool{
		"missing":         func(r *IdentityReader) bool { return r.String("missing") != "blocked" },
		"negated":         func(r *IdentityReader) bool { return !(r.String("missing") == "blocked") },
		"wrong-kind":      func(r *IdentityReader) bool { return r.Int("role") == 0 },
		"invalid-or-true": func(r *IdentityReader) bool { return r.String("missing") == "" || true },
	} {
		t.Run(name, func(t *testing.T) {
			r := NewIdentityReader(claims)
			if r.Allowed(check(&r)) {
				t.Fatal("invalid read accepted")
			}
		})
	}
	var nilClaims *auth.Claims
	for _, identity := range []any{nil, nilClaims, "wrong"} {
		r := NewIdentityReader(identity)
		if !r.Allowed(true) {
			t.Fatal("constant predicate must not read identity")
		}
		if r.Allowed(r.Int("id") == 0) {
			t.Fatal("missing identity became zero")
		}
	}
	r := NewIdentityReader(&claims)
	if !r.Allowed(r.String("role") == "") {
		t.Fatal("pointer identity rejected")
	}
}

func TestIdentityReaderValidatedString(t *testing.T) {
	r := NewIdentityReader(nil)
	if got := r.ValidatedString("MEMBER", true); got != "MEMBER" || !r.Allowed(true) {
		t.Fatal("valid member rejected")
	}
	if got := r.ValidatedString("UNKNOWN", false); got != "UNKNOWN" || r.Allowed(true) {
		t.Fatal("invalid member allowed")
	}
	r.ValidatedString("MEMBER", true)
	if r.Allowed(true) {
		t.Fatal("later valid member erased failure")
	}
}

func TestIdentityReaderSubjectBoundary(t *testing.T) {
	cfg := &auth.Config{Secret: "reader-subject", Expires: time.Hour}
	token, err := auth.SignForSubject(cfg, "User", func(dst []byte) ([]byte, error) { return append(dst, `{"id":42,"role":"member"}`...), nil })
	if err != nil {
		t.Fatal(err)
	}
	claims, err := auth.Verify(cfg, token)
	if err != nil {
		t.Fatal(err)
	}
	for _, identity := range []any{claims, &claims} {
		reader := NewIdentityReaderForSubject(identity, "User")
		if !reader.Allowed(reader.Int("id") == 42) {
			t.Fatal("own subject rejected")
		}
		reader = NewIdentityReaderForSubject(identity, "Admin")
		if reader.Allowed(reader.String("role") != "blocked") {
			t.Fatal("other subject granted by negation")
		}
		reader = NewIdentityReaderForSubject(identity, "Admin")
		if !reader.Allowed(true || reader.Int("id") == 42) {
			t.Fatal("unread identity changed short circuit")
		}
	}
	for _, identity := range []any{nil, (*auth.Claims)(nil), "wrong"} {
		reader := NewIdentityReaderForSubject(identity, "User")
		if reader.Allowed(reader.Int("id") == 0) {
			t.Fatal("missing subject granted access")
		}
	}
}

func TestReadConditionValueChecksEachRead(t *testing.T) {
	cfg := &auth.Config{Secret: "typed-condition", Expires: time.Hour}
	token, err := auth.SignForSubject(cfg, "User", func(dst []byte) ([]byte, error) {
		return append(dst, `{"active":false,"due":null}`...), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := auth.Verify(cfg, token)
	if err != nil {
		t.Fatal(err)
	}
	read := func(identity auth.Claims) (bool, error) {
		value, valid := identity.Get("active").Bool()
		if !valid {
			return false, errors.Unauthorized
		}
		return value, nil
	}
	reader := NewIdentityReaderForSubject(claims, "User")
	if !reader.Allowed(!ReadConditionValue(&reader, read)) {
		t.Fatal("a stored false was treated as an invalid read")
	}
	foreign := NewIdentityReaderForSubject(claims, "Admin")
	if foreign.Allowed(!ReadConditionValue(&foreign, read)) {
		t.Fatal("a failed read was accepted under negation")
	}
	ReadConditionValue(&reader, func(identity auth.Claims) (time.Time, error) {
		return ReadIdentityDateTime(identity.Get("active"))
	})
	if reader.Allowed(!ReadConditionValue(&reader, read)) {
		t.Fatal("a second valid value cleared a failed typed read")
	}
}

func TestIdentityReaderDateTime(t *testing.T) {
	cfg := &auth.Config{Secret: "reader-datetime", Expires: time.Hour}
	token, err := auth.SignForSubject(cfg, "Account", func(dst []byte) ([]byte, error) {
		return append(dst, `{"time":"2026-01-02T04:04:05.123456789+01:00","bad":42}`...), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := auth.Verify(cfg, token)
	if err != nil {
		t.Fatal(err)
	}
	reader := NewIdentityReaderForSubject(claims, "Account")
	want := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	if got := reader.DateTime("time"); !got.Equal(want) || !reader.Allowed(true) {
		t.Fatalf("valid DateTime rejected: %v", got)
	}
	if !reader.DateTime("bad").IsZero() || reader.Allowed(true) {
		t.Fatal("wrong JSON type accepted")
	}
	if !reader.DateTime("time").Equal(want) || reader.Allowed(true) {
		t.Fatal("later valid read erased the prior failure")
	}
	reader = NewIdentityReaderForSubject(claims, "Guest")
	if reader.Allowed(!reader.DateTime("time").Equal(want)) {
		t.Fatal("wrong subject became valid through negation")
	}
}
