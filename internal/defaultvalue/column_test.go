package defaultvalue

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/parser"
)

func TestColumnNormalizesDefaults(t *testing.T) {
	const day = int64(24 * time.Hour)
	for _, tc := range []struct {
		declaration string
		want        lux.ColumnDefault
	}{
		{`String = "null"`, lux.ColumnDefault{Kind: lux.DefaultString, Text: "null"}},
		{"String? = null", lux.ColumnDefault{Kind: lux.DefaultNull}},
		{"JSON = null", lux.ColumnDefault{Kind: lux.DefaultJSONNull}},
		{"JSON? = null", lux.ColumnDefault{Kind: lux.DefaultNull}},
		{"[JSON]? = null", lux.ColumnDefault{Kind: lux.DefaultNull}},
		{"Boolean = true", lux.ColumnDefault{Kind: lux.DefaultBoolean, Bool: true}},
		{"Boolean = false", lux.ColumnDefault{Kind: lux.DefaultBoolean, Bool: false}},
		{"Int = 010", lux.ColumnDefault{Kind: lux.DefaultInt, Int: 10}},
		{"Int = -9223372036854775808", lux.ColumnDefault{Kind: lux.DefaultInt, Int: math.MinInt64}},
		{"Float = 1.25", lux.ColumnDefault{Kind: lux.DefaultFloat, Float: 1.25}},
		{"Float = -0.0", lux.ColumnDefault{Kind: lux.DefaultFloat, Float: math.Copysign(0, -1)}},
		{"Duration = 1d", lux.ColumnDefault{Kind: lux.DefaultDuration, Int: day}},
		{"Duration = 24h", lux.ColumnDefault{Kind: lux.DefaultDuration, Int: day}},
		{"Duration = 0d", lux.ColumnDefault{Kind: lux.DefaultDuration}},
		{"Duration = 106751d", lux.ColumnDefault{Kind: lux.DefaultDuration, Int: 106751 * day}},
		{"Duration = -106751d", lux.ColumnDefault{Kind: lux.DefaultDuration, Int: -106751 * day}},
		{"Duration = 9223372036854ms", lux.ColumnDefault{Kind: lux.DefaultDuration, Int: 9223372036854000000}},
		{"Duration = -9223372036854ms", lux.ColumnDefault{Kind: lux.DefaultDuration, Int: -9223372036854000000}},
		{"State = OPEN", lux.ColumnDefault{Kind: lux.DefaultString, Text: "OPEN"}},
		{"State = State.CLOSED", lux.ColumnDefault{Kind: lux.DefaultString, Text: "CLOSED"}},
	} {
		t.Run(tc.declaration, func(t *testing.T) {
			got, err := Column(parseColumnField(t, tc.declaration))
			if err != nil || got != tc.want || math.Float64bits(got.Float) != math.Float64bits(tc.want.Float) {
				t.Fatalf("Column() = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestColumnRejectsInvalidDefaults(t *testing.T) {
	for _, tc := range []struct {
		declaration string
		message     string
		cause       error
	}{
		{"Int = null", "null default requires a nullable field or JSON", nil},
		{"[JSON] = null", "null default requires a nullable field or JSON", nil},
		{"Duration = 106752d", "Duration day default exceeds Int64 nanoseconds", nil},
		{"Duration = -106752d", "Duration day default exceeds Int64 nanoseconds", nil},
		{"Duration = 9223372036854775808d", "", strconv.ErrRange},
		{"Duration = 9223372036855ms", "time: invalid duration", nil},
		{"Int = 9223372036854775808", "", strconv.ErrRange},
		{"Float = " + strings.Repeat("9", 309) + ".0", "", strconv.ErrRange},
		{"Boolean = !true", "unsupported column default", nil},
		{"Int = -other", "unsupported column default", nil},
		{`String = -"text"`, "unsupported literal default", nil},
		{"DateTime = now()", "unsupported column default", nil},
		{"Int", "unsupported column default", nil},
	} {
		t.Run(tc.declaration, func(t *testing.T) {
			_, err := Column(parseColumnField(t, tc.declaration))
			if err == nil {
				t.Fatal("invalid default was accepted")
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("error %v does not preserve %v", err, tc.cause)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Errorf("error %v does not contain %q", err, tc.message)
			}
		})
	}
}

func parseColumnField(t *testing.T, declaration string) *ast.FieldDecl {
	t.Helper()
	const filename = "defaults.luxo"
	source := "enum State { OPEN CLOSED }\nmodel Probe @noTime { value: " + declaration + " }"
	tokens, lexErrors := lexer.New(source, filename).Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, parseErrors := parser.New(tokens).Parse(filename)
	if len(parseErrors) != 0 || len(file.Models) != 1 || len(file.Models[0].Fields) != 1 {
		t.Fatalf("expected one parsed field, got %v (errors: %v)", file.Models, parseErrors)
	}
	return file.Models[0].Fields[0]
}
