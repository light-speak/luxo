package lux

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/internal/sqllex"
	"github.com/shopspring/decimal"
)

// Condition represents a WHERE clause condition.
type Condition interface {
	// ToSQL returns the SQL fragment and bound args.
	// argOffset is the starting $N placeholder index.
	ToSQL(argOffset int) (string, []any)
}

// AppendConditionSQL appends a condition and its bound values using argOffset
// as the index of its first placeholder. The condition must be non-nil.
func AppendConditionSQL(dst []byte, args []any, condition Condition, argOffset int) ([]byte, []any) {
	if comparison, ok := condition.(*cmpCond); ok {
		return comparison.appendSQL(dst, argOffset), append(args, comparison.val)
	}
	fragment, values := condition.ToSQL(argOffset)
	return append(dst, fragment...), append(args, values...)
}

// SetField represents a column=value pair for UPDATE statements.
type SetField struct {
	Col    string
	Val    any
	Atomic string // if set, generates "col = col OP $N" (e.g., "+", "-")
}

// --- Field condition types ---

// IntField provides typed conditions for integer columns.
type IntField struct{ col string }

// NewIntField creates an IntField for the given column.
func NewIntField(col string) IntField { return IntField{col: col} }

func (f IntField) Eq(v int64) Condition  { return &cmpCond{col: f.col, op: "=", val: v} }
func (f IntField) Neq(v int64) Condition { return &cmpCond{col: f.col, op: "!=", val: v} }
func (f IntField) Gt(v int64) Condition  { return &cmpCond{col: f.col, op: ">", val: v} }
func (f IntField) Gte(v int64) Condition { return &cmpCond{col: f.col, op: ">=", val: v} }
func (f IntField) Lt(v int64) Condition  { return &cmpCond{col: f.col, op: "<", val: v} }
func (f IntField) Lte(v int64) Condition { return &cmpCond{col: f.col, op: "<=", val: v} }

// Between returns a condition matching values in [from, to].
func (f IntField) Between(from, to int64) Condition {
	return &betweenCond{col: f.col, from: from, to: to}
}

func (f IntField) IsNull() Condition    { return &nullCond{col: f.col, isNull: true} }
func (f IntField) IsNotNull() Condition { return &nullCond{col: f.col, isNull: false} }

// In returns a condition matching any of the given values.
func (f IntField) In(vs ...int64) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &inCond{col: f.col, vals: vals}
}

// NotIn returns a condition excluding the given values.
func (f IntField) NotIn(vs ...int64) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &notInCond{col: f.col, vals: vals}
}

// FloatField provides typed conditions for float columns.
type FloatField struct{ col string }

// NewFloatField creates a FloatField for the given column.
func NewFloatField(col string) FloatField { return FloatField{col: col} }

func (f FloatField) Eq(v float64) Condition  { return &cmpCond{col: f.col, op: "=", val: v} }
func (f FloatField) Neq(v float64) Condition { return &cmpCond{col: f.col, op: "!=", val: v} }
func (f FloatField) Gt(v float64) Condition  { return &cmpCond{col: f.col, op: ">", val: v} }
func (f FloatField) Gte(v float64) Condition { return &cmpCond{col: f.col, op: ">=", val: v} }
func (f FloatField) Lt(v float64) Condition  { return &cmpCond{col: f.col, op: "<", val: v} }
func (f FloatField) Lte(v float64) Condition { return &cmpCond{col: f.col, op: "<=", val: v} }

// Between returns a condition matching values in [from, to].
func (f FloatField) Between(from, to float64) Condition {
	return &betweenCond{col: f.col, from: from, to: to}
}

func (f FloatField) IsNull() Condition    { return &nullCond{col: f.col, isNull: true} }
func (f FloatField) IsNotNull() Condition { return &nullCond{col: f.col, isNull: false} }

// In returns a condition matching any of the given values.
func (f FloatField) In(vs ...float64) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &inCond{col: f.col, vals: vals}
}

// NotIn returns a condition excluding the given values.
func (f FloatField) NotIn(vs ...float64) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &notInCond{col: f.col, vals: vals}
}

// DurationField provides typed equality conditions for interval columns.
type DurationField struct{ col string }

// NewDurationField creates a DurationField for the given column.
func NewDurationField(col string) DurationField { return DurationField{col: col} }

func (f DurationField) Eq(v time.Duration) Condition  { return &cmpCond{col: f.col, op: "=", val: v} }
func (f DurationField) Neq(v time.Duration) Condition { return &cmpCond{col: f.col, op: "!=", val: v} }

func (f DurationField) IsNull() Condition    { return &nullCond{col: f.col, isNull: true} }
func (f DurationField) IsNotNull() Condition { return &nullCond{col: f.col, isNull: false} }

// StringField provides typed conditions for string columns.
type StringField struct{ col string }

// NewStringField creates a StringField for the given column.
func NewStringField(col string) StringField { return StringField{col: col} }

func (f StringField) Eq(v string) Condition      { return &cmpCond{col: f.col, op: "=", val: v} }
func (f StringField) Neq(v string) Condition     { return &cmpCond{col: f.col, op: "!=", val: v} }
func (f StringField) Gt(v string) Condition      { return &cmpCond{col: f.col, op: ">", val: v} }
func (f StringField) Gte(v string) Condition     { return &cmpCond{col: f.col, op: ">=", val: v} }
func (f StringField) Lt(v string) Condition      { return &cmpCond{col: f.col, op: "<", val: v} }
func (f StringField) Lte(v string) Condition     { return &cmpCond{col: f.col, op: "<=", val: v} }
func (f StringField) Like(v string) Condition    { return &cmpCond{col: f.col, op: "LIKE", val: v} }
func (f StringField) NotLike(v string) Condition { return &cmpCond{col: f.col, op: "NOT LIKE", val: v} }
func (f StringField) ILike(v string) Condition   { return &cmpCond{col: f.col, op: "ILIKE", val: v} }
func (f StringField) IsNull() Condition          { return &nullCond{col: f.col, isNull: true} }
func (f StringField) IsNotNull() Condition       { return &nullCond{col: f.col, isNull: false} }

// Between uses the column's database collation and includes both endpoints.
func (f StringField) Between(from, to string) Condition {
	return &betweenCond{col: f.col, from: from, to: to}
}

// In returns a condition matching any of the given values.
func (f StringField) In(vs ...string) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &inCond{col: f.col, vals: vals}
}

// NotIn returns a condition excluding the given values.
func (f StringField) NotIn(vs ...string) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &notInCond{col: f.col, vals: vals}
}

// BoolField provides typed conditions for boolean columns.
type BoolField struct{ col string }

// NewBoolField creates a BoolField for the given column.
func NewBoolField(col string) BoolField { return BoolField{col: col} }

func (f BoolField) Eq(v bool) Condition  { return &cmpCond{col: f.col, op: "=", val: v} }
func (f BoolField) Neq(v bool) Condition { return f.Eq(!v) }
func (f BoolField) IsTrue() Condition    { return &cmpCond{col: f.col, op: "=", val: true} }
func (f BoolField) IsFalse() Condition   { return &cmpCond{col: f.col, op: "=", val: false} }
func (f BoolField) IsNull() Condition    { return &nullCond{col: f.col, isNull: true} }
func (f BoolField) IsNotNull() Condition { return &nullCond{col: f.col, isNull: false} }

// In returns a condition matching any of the Boolean values.
func (f BoolField) In(vs ...bool) Condition { return scalarInCondition(f.col, vs) }

// NotIn excludes the supplied values. An empty set excludes nothing.
func (f BoolField) NotIn(vs ...bool) Condition {
	return &notInCond{col: f.col, vals: scalarConditionValues(vs)}
}

// TimeField provides typed conditions for timestamp columns.
type TimeField struct{ col string }

// NewTimeField creates a TimeField for the given column.
func NewTimeField(col string) TimeField { return TimeField{col: col} }

func (f TimeField) Eq(v time.Time) Condition     { return &cmpCond{col: f.col, op: "=", val: v} }
func (f TimeField) Neq(v time.Time) Condition    { return &cmpCond{col: f.col, op: "!=", val: v} }
func (f TimeField) Before(v time.Time) Condition { return &cmpCond{col: f.col, op: "<", val: v} }
func (f TimeField) After(v time.Time) Condition  { return &cmpCond{col: f.col, op: ">", val: v} }
func (f TimeField) Lt(v time.Time) Condition     { return f.Before(v) }
func (f TimeField) Gt(v time.Time) Condition     { return f.After(v) }
func (f TimeField) Gte(v time.Time) Condition    { return &cmpCond{col: f.col, op: ">=", val: v} }
func (f TimeField) Lte(v time.Time) Condition    { return &cmpCond{col: f.col, op: "<=", val: v} }
func (f TimeField) IsNull() Condition            { return &nullCond{col: f.col, isNull: true} }
func (f TimeField) IsNotNull() Condition         { return &nullCond{col: f.col, isNull: false} }

// Between returns a condition matching times in [from, to].
func (f TimeField) Between(from, to time.Time) Condition {
	return &betweenCond{col: f.col, from: from, to: to}
}

// In returns a condition matching any of the timestamps.
func (f TimeField) In(vs ...time.Time) Condition { return scalarInCondition(f.col, vs) }

// NotIn returns a condition excluding the supplied timestamps.
func (f TimeField) NotIn(vs ...time.Time) Condition {
	return &notInCond{col: f.col, vals: scalarConditionValues(vs)}
}

// InEnum binds named string values without an intermediate string slice.
func (f StringField) InEnum[E ~string](vs ...E) Condition {
	vals := make([]any, len(vs))
	for i, value := range vs {
		vals[i] = string(value)
	}
	return &inCond{col: f.col, vals: vals}
}

func scalarInCondition[T any](column string, values []T) Condition {
	return &inCond{col: column, vals: scalarConditionValues(values)}
}

func scalarConditionValues[T any](values []T) []any {
	vals := make([]any, len(values))
	for i, value := range values {
		vals[i] = value
	}
	return vals
}

// UUIDField provides typed conditions for UUID columns.
type UUIDField struct{ col string }

// NewUUIDField creates a UUIDField for the given column.
func NewUUIDField(col string) UUIDField { return UUIDField{col: col} }

func (f UUIDField) Eq(v uuid.UUID) Condition  { return &cmpCond{col: f.col, op: "=", val: v} }
func (f UUIDField) Neq(v uuid.UUID) Condition { return &cmpCond{col: f.col, op: "!=", val: v} }
func (f UUIDField) IsNull() Condition         { return &nullCond{col: f.col, isNull: true} }
func (f UUIDField) IsNotNull() Condition      { return &nullCond{col: f.col, isNull: false} }

// In returns a condition matching any of the given UUIDs.
func (f UUIDField) In(vs ...uuid.UUID) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &inCond{col: f.col, vals: vals}
}

// NotIn returns a condition excluding the given UUIDs.
func (f UUIDField) NotIn(vs ...uuid.UUID) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &notInCond{col: f.col, vals: vals}
}

// DecimalField provides typed conditions for decimal columns.
type DecimalField struct{ col string }

// NewDecimalField creates a DecimalField for the given column.
func NewDecimalField(col string) DecimalField { return DecimalField{col: col} }

func (f DecimalField) Eq(v decimal.Decimal) Condition  { return &cmpCond{col: f.col, op: "=", val: v} }
func (f DecimalField) Neq(v decimal.Decimal) Condition { return &cmpCond{col: f.col, op: "!=", val: v} }
func (f DecimalField) Gt(v decimal.Decimal) Condition  { return &cmpCond{col: f.col, op: ">", val: v} }
func (f DecimalField) Gte(v decimal.Decimal) Condition { return &cmpCond{col: f.col, op: ">=", val: v} }
func (f DecimalField) Lt(v decimal.Decimal) Condition  { return &cmpCond{col: f.col, op: "<", val: v} }
func (f DecimalField) Lte(v decimal.Decimal) Condition { return &cmpCond{col: f.col, op: "<=", val: v} }
func (f DecimalField) IsNull() Condition               { return &nullCond{col: f.col, isNull: true} }
func (f DecimalField) IsNotNull() Condition            { return &nullCond{col: f.col, isNull: false} }

// Between returns a condition matching values in [from, to].
func (f DecimalField) Between(from, to decimal.Decimal) Condition {
	return &betweenCond{col: f.col, from: from, to: to}
}

// In returns a condition matching any of the given values.
func (f DecimalField) In(vs ...decimal.Decimal) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &inCond{col: f.col, vals: vals}
}

// NotIn returns a condition excluding the given values.
func (f DecimalField) NotIn(vs ...decimal.Decimal) Condition {
	vals := make([]any, len(vs))
	for i, v := range vs {
		vals[i] = v
	}
	return &notInCond{col: f.col, vals: vals}
}

// BytesField provides equality conditions for byte columns.
type BytesField struct{ col string }

// NewBytesField creates a BytesField for the given column.
func NewBytesField(col string) BytesField { return BytesField{col: col} }

func (f BytesField) Eq(v []byte) Condition  { return f.compare("=", v) }
func (f BytesField) Neq(v []byte) Condition { return f.compare("!=", v) }

func (f BytesField) IsNull() Condition    { return &nullCond{col: f.col, isNull: true} }
func (f BytesField) IsNotNull() Condition { return &nullCond{col: f.col, isNull: false} }

func (f BytesField) compare(operator string, value []byte) Condition {
	// An absent nullable value uses IsNull or IsNotNull. A Bytes value
	// can be represented by a nil Go slice and still means empty bytes.
	if value == nil {
		value = []byte{}
	}
	return &cmpCond{col: f.col, op: operator, val: value}
}

// JSONField provides equality conditions for JSON columns.
type JSONField struct{ col string }

// NewJSONField creates a JSONField for the given column.
func NewJSONField(col string) JSONField { return JSONField{col: col} }

func (f JSONField) Eq(v json.RawMessage) Condition  { return &cmpCond{col: f.col, op: "=", val: v} }
func (f JSONField) Neq(v json.RawMessage) Condition { return &cmpCond{col: f.col, op: "!=", val: v} }

func (f JSONField) IsNull() Condition    { return &nullCond{col: f.col, isNull: true} }
func (f JSONField) IsNotNull() Condition { return &nullCond{col: f.col, isNull: false} }

// likeReplacer escapes SQL LIKE special characters (backslash, %, _).
var likeReplacer = strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_")

// EscapeLike escapes SQL LIKE wildcard characters (%, _) in user input.
func EscapeLike(s string) string {
	return likeReplacer.Replace(s)
}

// --- Internal condition implementations ---

// cmpCond is a comparison condition: col op $N.
type cmpCond struct {
	col string
	op  string
	val any
}

func (c *cmpCond) ToSQL(argOffset int) (string, []any) {
	var buf [32]byte
	return string(c.appendSQL(buf[:0], argOffset)), []any{c.val}
}

func (c *cmpCond) appendSQL(b []byte, argOffset int) []byte {
	b = append(b, c.col...)
	b = append(b, ' ')
	b = append(b, c.op...)
	b = append(b, " $"...)
	return strconv.AppendInt(b, int64(argOffset), 10)
}

// inCond is an IN condition: col IN ($N, $N+1, ...).
type inCond struct {
	col  string
	vals []any
}

func (c *inCond) ToSQL(argOffset int) (string, []any) {
	if len(c.vals) == 0 {
		return "FALSE", nil
	}
	var b strings.Builder
	b.WriteString(c.col)
	b.WriteString(" IN (")
	var tmp [20]byte
	for i := range c.vals {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('$')
		b.Write(strconv.AppendInt(tmp[:0], int64(argOffset+i), 10))
	}
	b.WriteByte(')')
	return b.String(), c.vals
}

// notInCond is a NOT IN condition: col NOT IN ($N, $N+1, ...).
type notInCond struct {
	col  string
	vals []any
}

func (c *notInCond) ToSQL(argOffset int) (string, []any) {
	if len(c.vals) == 0 {
		return "TRUE", nil
	}
	var b strings.Builder
	b.WriteString(c.col)
	b.WriteString(" NOT IN (")
	var tmp [20]byte
	for i := range c.vals {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('$')
		b.Write(strconv.AppendInt(tmp[:0], int64(argOffset+i), 10))
	}
	b.WriteByte(')')
	return b.String(), c.vals
}

// nullCond is a NULL/NOT NULL condition: col IS NULL or col IS NOT NULL.
type nullCond struct {
	col    string
	isNull bool
}

func (c *nullCond) ToSQL(argOffset int) (string, []any) {
	if c.isNull {
		return c.col + " IS NULL", nil
	}
	return c.col + " IS NOT NULL", nil
}

// betweenCond is a BETWEEN condition: col BETWEEN $N AND $N+1.
type betweenCond struct {
	col  string
	from any
	to   any
}

func (c *betweenCond) ToSQL(argOffset int) (string, []any) {
	var b strings.Builder
	var tmp [20]byte
	b.WriteString(c.col)
	b.WriteString(" BETWEEN $")
	b.Write(strconv.AppendInt(tmp[:0], int64(argOffset), 10))
	b.WriteString(" AND $")
	b.Write(strconv.AppendInt(tmp[:0], int64(argOffset+1), 10))
	return b.String(), []any{c.from, c.to}
}

// BoolCondition represents a row-independent Boolean without a SQL parameter.
func BoolCondition(value bool) Condition { return booleanCondition(value) }

type booleanCondition bool

func (c booleanCondition) ToSQL(int) (string, []any) {
	if c {
		return "TRUE", nil
	}
	return "FALSE", nil
}

// Not negates a predicate using SQL three-valued logic. A missing condition is
// unrestricted, like AllOf(nil), so its negation matches no rows.
func Not(condition Condition) Condition {
	switch value := condition.(type) {
	case nil:
		return booleanCondition(false)
	case booleanCondition:
		return !value
	case *negatedCondition:
		return value.condition
	default:
		return &negatedCondition{condition: condition}
	}
}

type negatedCondition struct{ condition Condition }

func (c *negatedCondition) ToSQL(offset int) (string, []any) {
	sql, args := c.condition.ToSQL(offset)
	var b strings.Builder
	b.Grow(len(sql) + 6)
	b.WriteString("NOT (")
	b.WriteString(sql)
	b.WriteByte(')')
	return b.String(), args
}

// AllOf combines conditions with AND while preserving parameter offsets.
// An empty group matches every row.
func AllOf(conditions ...Condition) Condition {
	return &conditionGroup{operator: " AND ", emptySQL: "TRUE", conditions: conditions}
}

// AnyOf combines conditions with OR while preserving parameter offsets.
// An empty group matches no rows.
func AnyOf(conditions ...Condition) Condition {
	return &conditionGroup{operator: " OR ", emptySQL: "FALSE", conditions: conditions}
}

type conditionGroup struct {
	operator   string
	emptySQL   string
	conditions []Condition
}

func (g *conditionGroup) ToSQL(argOffset int) (string, []any) {
	var b strings.Builder
	var args []any
	written := 0
	for _, condition := range g.conditions {
		if condition == nil {
			continue
		}
		sql, conditionArgs := condition.ToSQL(argOffset + len(args))
		if written > 0 {
			b.WriteString(g.operator)
		}
		b.WriteString(sql)
		args = append(args, conditionArgs...)
		written++
	}
	if written == 0 {
		return g.emptySQL, nil
	}
	return "(" + b.String() + ")", args
}

// rawCond is a pre-built SQL condition with embedded args.
type rawCond struct {
	sql  string
	args []any
}

// RawCondition creates a condition from trusted SQL with bound args.
// PostgreSQL positional parameters use standard-conforming strings. Use E
// string literals for backslash escapes.
func RawCondition(sql string, args ...any) Condition {
	return &rawCond{sql: sql, args: args}
}

func (c *rawCond) ToSQL(argOffset int) (string, []any) {
	if (argOffset <= 1 || strings.IndexByte(c.sql, '$') < 0) && !strings.Contains(c.sql, "--") {
		return "(" + c.sql + ")", c.args
	}
	var b strings.Builder
	b.Grow(len(c.sql) + 2)
	b.WriteByte('(')
	appendRebasedSQL(&b, c.sql, argOffset)
	b.WriteByte(')')
	return b.String(), c.args
}

func appendRebasedSQL(b *strings.Builder, statement string, offset int) {
	start := 0
	for i := 0; i < len(statement); {
		switch statement[i] {
		case '"':
			i = sqllex.SkipQuoted(statement, i+1, '"', false)
			continue
		case '$':
			if end, parameter := rebasedParameter(statement, i, offset); end > i {
				b.WriteString(statement[start : i+1])
				var digits [20]byte
				b.Write(strconv.AppendInt(digits[:0], parameter, 10))
				start, i = end, end
				continue
			}
			fallthrough
		case '\'':
			if end, literal := sqllex.SkipLiteral(statement, i); literal {
				i = end
				continue
			}
		case '-', '/':
			if end, comment := sqllex.SkipComment(statement, i); comment {
				if statement[i] == '-' && end == len(statement) && statement[end-1] != '\n' && statement[end-1] != '\r' {
					b.WriteString(statement[start:])
					b.WriteByte('\n')
					return
				}
				i = end
				continue
			}
		default:
			if sqllex.IsIdentifierStart(statement[i]) {
				i++
				for i < len(statement) && sqllex.IsIdentifierByte(statement[i]) {
					i++
				}
				continue
			}
		}
		i++
	}
	b.WriteString(statement[start:])
}

func rebasedParameter(statement string, start, offset int) (int, int64) {
	if offset <= 1 {
		return start, 0
	}
	end := start + 1
	var parameter int64
	for end < len(statement) {
		char := statement[end]
		if char < '0' || char > '9' {
			break
		}
		digit := int64(char - '0')
		if parameter > math.MaxInt64/10 || parameter == math.MaxInt64/10 && digit > math.MaxInt64%10 {
			return start, 0
		}
		parameter = parameter*10 + digit
		end++
	}
	shift := int64(offset - 1)
	if parameter == 0 || parameter > math.MaxInt64-shift {
		return start, 0
	}
	return end, parameter + shift
}

// SearchBuilder generates search SQL for a specific database backend.
// Default: PostgreSQL tsvector/tsquery. Override for MySQL FULLTEXT, ES, etc.
type SearchBuilder func(col string, argOffset int) string

// DefaultSearchBuilder generates PostgreSQL full-text search SQL.
var DefaultSearchBuilder SearchBuilder = func(col string, argOffset int) string {
	return "pg_catalog.to_tsvector('pg_catalog.simple', " + col +
		") OPERATOR(pg_catalog.@@) pg_catalog.plainto_tsquery('pg_catalog.simple', $" + strconv.Itoa(argOffset) + ")"
}

// SearchField provides both ordinary string filters and full-text search for
// columns carrying @filterable and @search together.
// Pluggable: set DefaultSearchBuilder to change backend (PG/MySQL/ES).
type SearchField struct{ StringField }

// NewSearchField creates a SearchField for the given column.
func NewSearchField(col string) SearchField {
	return SearchField{StringField: NewStringField(col)}
}

// Match generates a full-text search condition using the configured backend.
func (f SearchField) Match(query string) Condition {
	return &searchCond{col: f.col, query: query}
}

type searchCond struct {
	col   string
	query string
}

func (c *searchCond) ToSQL(offset int) (string, []any) {
	return DefaultSearchBuilder(c.col, offset), []any{c.query}
}
