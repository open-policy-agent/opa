package format

import (
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
)

func TestFormatControlCharactersInStrings(t *testing.T) {
	input := `package p

r := x if {
	x := input["k\u0007k"]
}

A["a\u0002b"] := 1

t := $"a\u0007b{input.x}\u000b"
`

	formatted, err := Source("p.rego", []byte(input))
	if err != nil {
		t.Fatalf("Source failed to format policy with control characters: %v", err)
	}

	out := string(formatted)
	for _, illegal := range []string{`\a`, `\v`, `\x02`} {
		if strings.Contains(out, illegal) {
			t.Fatalf("formatted output contains illegal Rego escape %q:\n%s", illegal, out)
		}
	}
	for _, expected := range []string{`"k\u0007k"`, `"a\u0002b"`, `$"a\u0007b{input.x}\u000b"`} {
		if !strings.Contains(out, expected) {
			t.Fatalf("formatted output missing expected valid Rego escape %q:\n%s", expected, out)
		}
	}

	if _, err := ast.ParseModuleWithOpts("p.rego", out, ast.ParserOptions{RegoVersion: ast.RegoV1}); err != nil {
		t.Fatalf("formatted policy failed to re-parse: %v\n%s", err, out)
	}
}

func TestFormatGeneratedStringTermWithControlChars(t *testing.T) {
	term := ast.StringTerm("a\x02\x07\x0bb")
	formatted, err := Ast(term)
	if err != nil {
		t.Fatalf("Ast failed to format generated string term: %v", err)
	}

	want := `"a\u0002\u0007\u000bb"`
	got := strings.TrimSpace(string(formatted))
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
