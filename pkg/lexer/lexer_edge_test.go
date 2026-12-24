package lexer

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/token"
)

// ========== Unicode Edge Cases ==========

func TestUnicodeEmoji(t *testing.T) {
	// emoji is not unicode.IsLetter, so it's ILLEGAL — expected behavior
	l := New("val 🔥 = 1", "test.luxo")
	_, errs := l.Tokenize()
	if len(errs) == 0 {
		t.Error("expected error for emoji (not a valid identifier char)")
	}
}

func TestUnicodeCJK(t *testing.T) {
	inputs := []string{"用户名", "ユーザー", "사용자"}
	for _, input := range inputs {
		l := New(input, "test.luxo")
		tokens, errs := l.Tokenize()
		if len(errs) > 0 {
			t.Errorf("unexpected errors for %q: %v", input, errs)
		}
		if tokens[0].Type != token.Ident {
			t.Errorf("expected IDENT for %q, got %s", input, tokens[0].Type)
		}
		if tokens[0].Val != input {
			t.Errorf("expected val %q, got %q", input, tokens[0].Val)
		}
	}
}

func TestUnicodePositionTracking(t *testing.T) {
	// multi-byte chars should still track positions correctly
	l := New("用户 名前", "test.luxo")
	tokens, _ := l.Tokenize()
	if len(tokens) < 2 {
		t.Fatal("expected at least 2 tokens")
	}
	// second token should be on same line
	if tokens[1].Pos.Line != 1 {
		t.Errorf("expected line 1 for second token, got %d", tokens[1].Pos.Line)
	}
}

// ========== Large Input Tests ==========

func TestLargeFile(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 1000; i++ {
		b.WriteString("model Model")
		b.WriteString(strings.Repeat("A", 5))
		b.WriteString(" { name: String }\n")
	}
	input := b.String()

	l := New(input, "test.luxo")
	tokens, _ := l.Tokenize()

	if len(tokens) < 1000 {
		t.Errorf("expected many tokens for large file, got %d", len(tokens))
	}
}

func TestVeryLongIdentifier(t *testing.T) {
	ident := strings.Repeat("a", 10000)
	l := New(ident, "test.luxo")
	tokens, errs := l.Tokenize()
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
	if tokens[0].Type != token.Ident {
		t.Errorf("expected IDENT, got %s", tokens[0].Type)
	}
	if len(tokens[0].Val) != 10000 {
		t.Errorf("expected 10000 char ident, got %d", len(tokens[0].Val))
	}
}

func TestVeryLongString(t *testing.T) {
	content := strings.Repeat("x", 10000)
	input := `"` + content + `"`
	l := New(input, "test.luxo")
	tokens, errs := l.Tokenize()
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
	if tokens[0].Type != token.String {
		t.Errorf("expected STRING, got %s", tokens[0].Type)
	}
}

func TestVeryLargeNumber(t *testing.T) {
	num := strings.Repeat("9", 100)
	l := New(num, "test.luxo")
	tokens, errs := l.Tokenize()
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
	if tokens[0].Type != token.Int {
		t.Errorf("expected INT, got %s", tokens[0].Type)
	}
}

// ========== String Edge Cases ==========

func TestEmptyString(t *testing.T) {
	l := New(`""`, "test.luxo")
	tokens, _ := l.Tokenize()
	if tokens[0].Type != token.String {
		t.Errorf("expected STRING, got %s", tokens[0].Type)
	}
	if tokens[0].Val != "" {
		t.Errorf("expected empty string val, got %q", tokens[0].Val)
	}
}

func TestStringWithAllEscapes(t *testing.T) {
	l := New(`"\\\"\n\r\t"`, "test.luxo")
	tokens, errs := l.Tokenize()
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
	if tokens[0].Type != token.String {
		t.Errorf("expected STRING, got %s", tokens[0].Type)
	}
}

func TestStringWithNewline(t *testing.T) {
	// unterminated string at end of line
	input := "\"hello\nworld\""
	l := New(input, "test.luxo")
	tokens, _ := l.Tokenize()
	// behavior depends on implementation: might be unterminated or span lines
	_ = tokens
}

// ========== Comment Edge Cases ==========

func TestEmptyComment(t *testing.T) {
	const file = "test.luxo"
	tests := []struct {
		name, source, value string
		kind, next          token.Type
		line, col, offset   int
	}{
		{"line", "//\n42", "", token.Comment, token.Int, 2, 1, 3},
		{"doc", "///\nmodel User {}", "", token.DocComment, token.Model, 2, 1, 4},
		{"line CRLF", "// \t\r\n  用户", "", token.Comment, token.Ident, 2, 3, 8},
		{"doc CRLF", "///\r\n42", "", token.DocComment, token.Int, 2, 1, 5},
		{"nonempty CRLF", "// \ttarget\r\n42", "target\r", token.Comment, token.Int, 2, 1, 12},
		{"line at EOF", "//", "", token.Comment, token.EOF, 1, 3, 2},
		{"doc at EOF", "///", "", token.DocComment, token.EOF, 1, 4, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens, errs := New(tt.source, file).Tokenize()
			if len(errs) > 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			comment := token.Token{
				Type: tt.kind,
				Val:  tt.value,
				Pos:  token.Position{File: file, Line: 1, Col: 1, Offset: 0},
			}
			if len(tokens) < 2 || tokens[0] != comment {
				t.Fatalf("got %v, want comment %v", tokens, comment)
			}
			want := token.Position{File: file, Line: tt.line, Col: tt.col, Offset: tt.offset}
			if tokens[1].Type != tt.next || tokens[1].Pos != want {
				t.Fatalf("got %v, want %v at %#v", tokens[1], tt.next, want)
			}
		})
	}
}

func TestEmptyBlockComment(t *testing.T) {
	l := New("/**/42", "test.luxo")
	tokens, _ := l.Tokenize()
	hasInt := false
	for _, tok := range tokens {
		if tok.Type == token.Int && tok.Val == "42" {
			hasInt = true
		}
	}
	if !hasInt {
		t.Error("expected int after empty block comment")
	}
}

// ========== Number Edge Cases ==========

func TestZero(t *testing.T) {
	l := New("0", "test.luxo")
	tokens, _ := l.Tokenize()
	if tokens[0].Type != token.Int || tokens[0].Val != "0" {
		t.Errorf("expected INT 0, got %s %q", tokens[0].Type, tokens[0].Val)
	}
}

func TestFloatZero(t *testing.T) {
	l := New("0.0", "test.luxo")
	tokens, _ := l.Tokenize()
	if tokens[0].Type != token.Float || tokens[0].Val != "0.0" {
		t.Errorf("expected FLOAT 0.0, got %s %q", tokens[0].Type, tokens[0].Val)
	}
}

func TestDurationAllUnits(t *testing.T) {
	units := []string{"1d", "2h", "3m", "4s", "500ms"}
	for _, u := range units {
		l := New(u, "test.luxo")
		tokens, _ := l.Tokenize()
		if tokens[0].Type != token.Duration {
			t.Errorf("expected DURATION for %q, got %s", u, tokens[0].Type)
		}
		if tokens[0].Val != u {
			t.Errorf("expected val %q, got %q", u, tokens[0].Val)
		}
	}
}

// ========== Whitespace Edge Cases ==========

func TestTabsAndSpaces(t *testing.T) {
	l := New("\t  \t  model\t  User  \t{}", "test.luxo")
	tokens, _ := l.Tokenize()
	hasModel := false
	hasUser := false
	for _, tok := range tokens {
		if tok.Type == token.Model {
			hasModel = true
		}
		if tok.Val == "User" {
			hasUser = true
		}
	}
	if !hasModel || !hasUser {
		t.Error("expected model and User tokens")
	}
}

func TestWindowsLineEndings(t *testing.T) {
	l := New("model User {\r\n  name: String\r\n}", "test.luxo")
	tokens, _ := l.Tokenize()
	// "name" should be on line 2
	for _, tok := range tokens {
		if tok.Val == "name" {
			if tok.Pos.Line != 2 {
				t.Errorf("expected name on line 2, got %d", tok.Pos.Line)
			}
		}
	}
}

// ========== Token Position Accuracy ==========

func TestPositionAccuracyMultiLine(t *testing.T) {
	input := "model User {\n  name: String\n  email: String\n}"
	l := New(input, "test.luxo")
	tokens, _ := l.Tokenize()

	expected := map[string]struct{ line, col int }{
		"model": {1, 1},
		"User":  {1, 7},
		"name":  {2, 3},
		"email": {3, 3},
	}

	for _, tok := range tokens {
		if exp, ok := expected[tok.Val]; ok {
			if tok.Pos.Line != exp.line || tok.Pos.Col != exp.col {
				t.Errorf("token %q: expected %d:%d, got %d:%d",
					tok.Val, exp.line, exp.col, tok.Pos.Line, tok.Pos.Col)
			}
		}
	}
}
