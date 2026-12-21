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

func TestFormatNonPrintableRunesAndSurrogatePairs(t *testing.T) {
	// Non-printable BMP runes (U+FEFF, U+202E, U+200B) and supplementary-plane
	// non-printable rune U+E0001 (UTF-16 surrogate pair \udb40\udc01).
	raw := "a\ufeff\u202e\u200b\U000e0001b"
	formatted, err := Ast(ast.StringTerm(raw))
	if err != nil {
		t.Fatalf("Ast failed: %v", err)
	}

	want := `"a\ufeff\u202e\u200b\udb40\udc01b"`
	got := strings.TrimSpace(string(formatted))
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Verify the formatted literal re-parses back to the exact original string.
	modSrc := "package p\n\nx := " + got + "\n"
	mod, err := ast.ParseModuleWithOpts("p.rego", modSrc, ast.ParserOptions{RegoVersion: ast.RegoV1})
	if err != nil {
		t.Fatalf("re-parse failed: %v\n%s", err, modSrc)
	}
	parsed := string(mod.Rules[0].Head.Value.Value.(ast.String))
	if parsed != raw {
		t.Fatalf("round-trip mismatch: got %q, want %q", parsed, raw)
	}
}

func TestFormatInvalidUTF8StringReturnsError(t *testing.T) {
	t.Run("standalone string term", func(t *testing.T) {
		out, err := Ast(ast.StringTerm("\xff"))
		if err == nil {
			t.Fatalf("expected error for invalid UTF-8 string, got output %q", string(out))
		}
	})

	t.Run("module with generated invalid UTF-8 string", func(t *testing.T) {
		mod := ast.MustParseModuleWithOpts("package p\n\nallow if input.x == \"placeholder\"\n", ast.ParserOptions{RegoVersion: ast.RegoV1})
		mod.Rules[0].Body[0].Operands()[1] = ast.StringTerm("\xff")
		out, err := Ast(mod)
		if err == nil {
			t.Fatalf("expected error for invalid UTF-8 in module, got:\n%s", string(out))
		}
	})
}

func TestFormatAstStringWithoutLocationInElseBranch(t *testing.T) {
	rule := ast.MustParseRuleWithOpts("r := \"a\" if { input.x } else := y if { y := \"b\" }", ast.ParserOptions{RegoVersion: ast.RegoV1})
	// Replace the string term inside the else branch with a generated term that
	// has no Location, exercising the nil-location path in writeTermParens.
	rule.Else.Body[0].Operands()[1] = ast.StringTerm("fallback\x07")

	formatted, err := Ast(rule)
	if err != nil {
		t.Fatalf("Ast failed on else branch string without location: %v", err)
	}
	got := string(formatted)
	if !strings.Contains(got, `"fallback\u0007"`) {
		t.Fatalf("expected escaped fallback string in output, got:\n%s", got)
	}
}
