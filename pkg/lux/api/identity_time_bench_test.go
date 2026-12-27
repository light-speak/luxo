package api

import (
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/auth"
)

var dateConditionSink bool

// Use an independent fixture so these benchmarks also run in the API
// profile that omits the original identity test file.
func dateConditionClaims(b *testing.B, raw string) auth.Claims {
	b.Helper()
	cfg := &auth.Config{Secret: "date-claim-benchmark", Expires: time.Hour}
	token, err := auth.SignForSubject(cfg, "Account", func(dst []byte) ([]byte, error) { return append(dst, raw...), nil })
	if err != nil {
		b.Fatal(err)
	}
	claims, err := auth.Verify(cfg, token)
	if err != nil {
		b.Fatal(err)
	}
	return claims
}

func BenchmarkOptionalConditionValue(b *testing.B) {
	for _, sample := range []struct{ name, raw string }{
		{"value", `{"stamp":"2026-01-02T03:04:05Z"}`},
		{"null", `{"stamp":null}`},
		{"missing", `{}`},
	} {
		claims := dateConditionClaims(b, sample.raw)
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				reader := NewIdentityReader(claims)
				value := ReadConditionValue(&reader, func(identity auth.Claims) (*time.Time, error) {
					claim := identity.Get("stamp")
					if claim.Raw() == "null" {
						return nil, nil
					}
					date, err := ReadIdentityDateTime(claim)
					if err != nil {
						return nil, err
					}
					return &date, nil
				})
				dateConditionSink = reader.Allowed(value != nil && value.Year() >= 2026)
			}
		})
	}
}

func BenchmarkIdentityDateTimeCondition(b *testing.B) {
	claims := dateConditionClaims(b, `{"expiresAt":"2026-01-02T03:04:05.123456789Z"}`)
	cutoff := time.Date(2026, 1, 2, 3, 4, 5, 123456788, time.UTC)
	b.Run("parse", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			value, err := ReadIdentityDateTime(claims.Get("expiresAt"))
			dateConditionSink = err == nil && value.After(cutoff)
		}
	})
	b.Run("checked-condition", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			reader := NewIdentityReader(claims)
			dateConditionSink = reader.Allowed(reader.DateTime("expiresAt").After(cutoff))
		}
	})
}
