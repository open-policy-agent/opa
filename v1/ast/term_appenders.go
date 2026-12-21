package ast

import (
	"encoding"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/open-policy-agent/opa/v1/util"
)

// AppendText appends the text representation of term (i.e. as printed in policy) to
// buf and returns the extended buffer.
func (term *Term) AppendText(buf []byte) ([]byte, error) {
	if app, ok := term.Value.(encoding.TextAppender); ok {
		return app.AppendText(buf)
	}

	return append(buf, term.Value.String()...), nil
}

func (v Var) AppendText(buf []byte) ([]byte, error) {
	if v.IsWildcard() {
		return append(buf, WildcardString...), nil
	}
	return append(buf, v...), nil
}

func (bol Boolean) AppendText(buf []byte) ([]byte, error) {
	if bol {
		return append(buf, "true"...), nil
	}
	return append(buf, "false"...), nil
}

func (Null) AppendText(buf []byte) ([]byte, error) {
	return append(buf, "null"...), nil
}

func (str String) AppendText(buf []byte) ([]byte, error) {
	return appendQuotedString(buf, string(str)), nil
}

func (str String) appendNoQuote(buf []byte) []byte {
	return appendEscapedString(buf, string(str))
}

// appendQuotedString appends s to buf as a double-quoted Rego string literal.
func appendQuotedString(buf []byte, s string) []byte {
	buf = append(buf, '"')
	buf = appendEscapedString(buf, s)
	return append(buf, '"')
}

// asciiEscapedLen holds the length appendEscapedString writes for each ASCII
// byte: 1 for a byte written as-is, 2 for \" \\ \b \f \n \r \t, and 6 for
// other control characters, written as \u00XX.
var asciiEscapedLen = func() (t [utf8.RuneSelf]uint8) {
	for c := range t {
		switch {
		case c == '"', c == '\\', c == '\b', c == '\f', c == '\n', c == '\r', c == '\t':
			t[c] = 2
		case c < 0x20 || c == 0x7f:
			t[c] = 6
		default:
			t[c] = 1
		}
	}
	return t
}()

// needsEscaping reports whether appendEscapedString would write s differently
// from its raw bytes.
func needsEscaping(s string) bool {
	for i := 0; i < len(s); {
		if c := s[i]; c < utf8.RuneSelf {
			if asciiEscapedLen[c] != 1 {
				return true
			}
			i++
			continue
		}
		r, width := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && width == 1 || !strconv.IsPrint(r) {
			return true
		}
		i += width
	}
	return false
}

// appendEscapedString appends s to buf escaped for use inside a double-quoted
// Rego string, without the surrounding quotes. The output matches
// strconv.Quote, except that escapes Rego (like JSON) does not accept, such
// as \a, \v, \x7f and \UNNNNNNNN, are written as \uNNNN escapes instead.
//
// Bytes that are not valid UTF-8 can't be represented in a Rego string. They
// are written as \xNN, like strconv.Quote does, rather than replaced with
// U+FFFD, so the output never parses to a different value. Callers that need
// valid Rego, like the formatter, must reject such strings themselves.
func appendEscapedString(buf []byte, s string) []byte {
	const hex = "0123456789abcdef"
	appendU := func(buf []byte, r rune) []byte {
		return append(buf, '\\', 'u', hex[r>>12&0xf], hex[r>>8&0xf], hex[r>>4&0xf], hex[r&0xf])
	}

	for i := 0; i < len(s); {
		// Copy a run of plain ASCII, which needs no escaping, in one go.
		start := i
		for i < len(s) && s[i] < utf8.RuneSelf && asciiEscapedLen[s[i]] == 1 {
			i++
		}
		buf = append(buf, s[start:i]...)
		if i == len(s) {
			break
		}

		r, width := rune(s[i]), 1
		if r >= utf8.RuneSelf {
			r, width = utf8.DecodeRuneInString(s[i:])
		}
		i += width

		switch {
		case width == 1 && r == utf8.RuneError:
			buf = append(buf, '\\', 'x', hex[s[i-1]>>4], hex[s[i-1]&0xf])
		case r == '"' || r == '\\':
			buf = append(buf, '\\', byte(r))
		case strconv.IsPrint(r):
			buf = utf8.AppendRune(buf, r)
		case r == '\b':
			buf = append(buf, '\\', 'b')
		case r == '\f':
			buf = append(buf, '\\', 'f')
		case r == '\n':
			buf = append(buf, '\\', 'n')
		case r == '\r':
			buf = append(buf, '\\', 'r')
		case r == '\t':
			buf = append(buf, '\\', 't')
		case r < 0x10000:
			buf = appendU(buf, r)
		default:
			r1, r2 := utf16.EncodeRune(r)
			buf = appendU(appendU(buf, r1), r2)
		}
	}

	return buf
}

func (num Number) AppendText(buf []byte) ([]byte, error) {
	return append(buf, num...), nil
}

func (arr *Array) AppendText(buf []byte) ([]byte, error) {
	buf, err := AppendDelimeted(append(buf, '['), arr.elems, ", ")
	if err != nil {
		return nil, err
	}
	return append(buf, ']'), nil
}

func (obj *object) AppendText(buf []byte) ([]byte, error) {
	olen := obj.Len()
	if olen == 0 {
		return append(buf, "{}"...), nil
	}

	buf = append(buf, '{')

	var err error

	// first key-value pair
	keys := obj.sortedKeys()
	for i := range keys {
		if buf, err = keys[i].key.AppendText(buf); err != nil {
			return nil, err
		}
		buf = append(buf, ": "...)
		if buf, err = keys[i].value.AppendText(buf); err != nil {
			return nil, err
		}
		if i < olen-1 {
			buf = append(buf, ", "...)
		}
	}

	return append(buf, '}'), nil
}

func (lob *lazyObj) AppendText(buf []byte) ([]byte, error) {
	return append(buf, lob.force().String()...), nil
}

func (s *set) AppendText(buf []byte) ([]byte, error) {
	slen := s.Len()
	if slen == 0 {
		return append(buf, "set()"...), nil
	}

	var err error

	buf = append(buf, '{')
	if buf, err = AppendDelimeted(buf, s.sortedKeys(), ", "); err != nil {
		return nil, err
	}

	return append(buf, '}'), nil
}

func (c Call) AppendText(buf []byte) ([]byte, error) {
	if len(c) == 0 {
		return buf, nil
	}

	var err error

	if buf, err = c[0].AppendText(buf); err != nil {
		return nil, err
	}

	if buf, err = AppendDelimeted(append(buf, '('), c[1:], ", "); err != nil {
		return nil, err
	}
	return append(buf, ')'), nil
}

func (ts *TemplateString) AppendText(buf []byte) ([]byte, error) {
	buf = append(buf, "$\""...)
	for _, p := range ts.Parts {
		switch x := p.(type) {
		case *Expr:
			buf = append(buf, '{')
			var err error
			if buf, err = x.AppendText(buf); err != nil {
				return nil, err
			}
			buf = append(buf, '}')
		case *Term:
			if str, ok := x.Value.(String); ok {
				// TODO(anders): escaping left curly braces is still a separate pass, as explained by the
				// comment on [EscapeTemplateStringStringPart].
				s := string(str)
				lc := strings.Count(s, "{")
				sl := str.StringLength() + lc - 2 // no surrounding quotes

				if sl == len(s) { // no escaping needed
					buf = append(buf, s...)
				} else { // some escaping needed
					if sl == len(s)+lc { // only {
						buf = AppendEscapedTemplateStringStringPart(buf, string(str))
					} else { // full escaping needed. this is expensive but luckily rare
						tmp := str.appendNoQuote(make([]byte, 0, sl))
						ets := EscapeTemplateStringStringPart(util.ByteSliceToString(tmp))
						buf = append(buf, ets...)
					}
				}
			} else {
				var err error
				if buf, err = x.AppendText(buf); err != nil {
					return nil, err
				}
			}
		default:
			buf = append(buf, "<invalid>"...)
		}
	}
	return append(buf, '"'), nil
}

func (ref Ref) AppendText(buf []byte) ([]byte, error) {
	reflen := len(ref)
	if reflen == 0 {
		return buf, nil
	}
	if reflen == 1 {
		if s, ok := ref[0].Value.(String); ok {
			// While a ref head is typically a Var, a lone String term should not be quoted
			return append(buf, s...), nil
		}
		return ref[0].AppendText(buf)
	}
	if name, ok := BuiltinNameFromRef(ref); ok {
		return append(buf, name...), nil
	}

	var err error
	if s, ok := ref[0].Value.(String); ok {
		buf = append(buf, s...)
	} else if buf, err = ref[0].AppendText(buf); err != nil {
		return nil, err
	}

	for _, p := range ref[1:] {
		switch v := p.Value.(type) {
		case String:
			str := string(v)
			if IsVarCompatibleString(str) && !IsKeyword(str) {
				buf = append(append(buf, '.'), str...)
			} else {
				buf = append(buf, '[')
				// Determine whether we need the full escaped form
				if needsEscaping(str) {
					if buf, err = v.AppendText(buf); err != nil {
						return nil, err
					}
				} else {
					buf = append(append(append(buf, '"'), str...), '"')
				}
				buf = append(buf, ']')
			}
		default:
			buf = append(buf, '[')
			if buf, err = p.AppendText(buf); err != nil {
				return nil, err
			}
			buf = append(buf, ']')
		}
	}

	return buf, nil
}

func (sc *SetComprehension) AppendText(buf []byte) ([]byte, error) {
	buf = append(buf, '{')
	var err error
	if buf, err = appendComprehensionTerm(buf, sc.Term); err != nil {
		return nil, err
	}
	if buf, err = sc.Body.AppendText(append(buf, " | "...)); err != nil {
		return nil, err
	}
	return append(buf, '}'), nil
}

func (ac *ArrayComprehension) AppendText(buf []byte) ([]byte, error) {
	buf = append(buf, '[')
	var err error
	if buf, err = appendComprehensionTerm(buf, ac.Term); err != nil {
		return nil, err
	}
	if buf, err = ac.Body.AppendText(append(buf, " | "...)); err != nil {
		return nil, err
	}
	return append(buf, ']'), nil
}

func (oc *ObjectComprehension) AppendText(buf []byte) ([]byte, error) {
	buf = append(buf, '{')
	var err error
	if buf, err = appendComprehensionTerm(buf, oc.Key); err != nil {
		return nil, err
	}
	buf = append(buf, ": "...)
	if buf, err = appendComprehensionTerm(buf, oc.Value); err != nil {
		return nil, err
	}
	if buf, err = oc.Body.AppendText(append(buf, " | "...)); err != nil {
		return nil, err
	}
	return append(buf, '}'), nil
}

// appendComprehensionTerm writes a term, rendering infix operator calls
// in infix notation wrapped in parens. This prevents ambiguity with the
// comprehension "|" separator and produces more readable output.
func appendComprehensionTerm(buf []byte, term *Term) ([]byte, error) {
	if call, ok := term.Value.(Call); ok && len(call) == 3 {
		if bi, found := BuiltinMap[call[0].String()]; found && bi.Infix != "" && bi.Infix != "in" {
			buf = append(buf, '(')
			var err error
			if buf, err = appendComprehensionTerm(buf, call[1]); err != nil {
				return nil, err
			}
			buf = fmt.Appendf(buf, " %s ", bi.Infix)
			if buf, err = appendComprehensionTerm(buf, call[2]); err != nil {
				return nil, err
			}
			return append(buf, ')'), nil
		}
	}
	return term.AppendText(buf)
}

func (n *Not) AppendText(buf []byte) ([]byte, error) {
	if !n.ExplicitBody && len(n.Body) == 1 {
		if notBodyNeedsParens(n.Body) {
			buf = append(buf, "not ("...)
			var err error
			if buf, err = n.Body.AppendText(buf); err != nil {
				return nil, err
			}
			return append(buf, ')'), nil
		}
		buf = append(buf, "not "...)
		return n.Body.AppendText(buf)
	}

	buf = append(buf, "not {"...)
	var err error
	if buf, err = n.Body.AppendText(buf); err != nil {
		return nil, err
	}
	return append(buf, '}'), nil
}
