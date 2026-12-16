package view

import (
	"fmt"
	"strings"
	"unicode"
)

type tokenKind uint8

const (
	tokText tokenKind = iota
	tokComment
	tokEscaped
	tokRaw
	tokDirective
)

type token struct {
	kind tokenKind
	val  string // text, expression, or directive name
	arg  string // directive parenthesized argument (if any)
	line int
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func lex(src string) ([]token, error) {
	var tokens []token
	n := len(src)
	i := 0
	line := 1
	textStart := 0

	flushText := func(end int) {
		if end > textStart {
			tokens = append(tokens, token{
				kind: tokText,
				val:  src[textStart:end],
				line: line,
			})
		}
	}

	for i < n {
		// Check {{-- comment --}}
		if strings.HasPrefix(src[i:], "{{--") {
			flushText(i)
			startLine := line
			end := strings.Index(src[i+4:], "--}}")
			if end < 0 {
				return nil, fmt.Errorf("view: unclosed comment {{-- at line %d", startLine)
			}
			commentBody := src[i+4 : i+4+end]
			line += strings.Count(commentBody, "\n")
			tokens = append(tokens, token{kind: tokComment, val: commentBody, line: startLine})
			i = i + 4 + end + 4
			textStart = i
			continue
		}

		// Check {{ expr }}
		if strings.HasPrefix(src[i:], "{{") {
			flushText(i)
			startLine := line
			end := findClosingDelimiter(src, i+2, "}}")
			if end < 0 {
				return nil, fmt.Errorf("view: unclosed {{ tag at line %d", startLine)
			}
			expr := strings.TrimSpace(src[i+2 : end])
			line += strings.Count(src[i+2:end], "\n")
			tokens = append(tokens, token{kind: tokEscaped, val: expr, line: startLine})
			i = end + 2
			textStart = i
			continue
		}

		// Check {!! expr !!}
		if strings.HasPrefix(src[i:], "{!!") {
			flushText(i)
			startLine := line
			end := findClosingDelimiter(src, i+3, "!!}")
			if end < 0 {
				return nil, fmt.Errorf("view: unclosed {!! tag at line %d", startLine)
			}
			expr := strings.TrimSpace(src[i+3 : end])
			line += strings.Count(src[i+3:end], "\n")
			tokens = append(tokens, token{kind: tokRaw, val: expr, line: startLine})
			i = end + 3
			textStart = i
			continue
		}

		// Check @directive
		if src[i] == '@' {
			if name, arg, nextIdx, ok, err := tryLexDirective(src, i, line); err != nil {
				return nil, err
			} else if ok {
				flushText(i)
				tokens = append(tokens, token{
					kind: tokDirective,
					val:  name,
					arg:  arg,
					line: line,
				})
				line += strings.Count(src[i:nextIdx], "\n")
				i = nextIdx
				textStart = i
				continue
			}
		}

		if src[i] == '\n' {
			line++
		}
		i++
	}

	flushText(n)
	return tokens, nil
}

// findClosingDelimiter finds delim outside of quoted string literals.
func findClosingDelimiter(src string, start int, delim string) int {
	n := len(src)
	var quote byte
	for i := start; i < n; i++ {
		c := src[i]
		if quote != 0 {
			if c == '\\' && i+1 < n {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if strings.HasPrefix(src[i:], delim) {
			return i
		}
	}
	return -1
}

var parenDirectives = map[string]bool{
	"if":      true,
	"elseif":  true,
	"for":     true,
	"extends": true,
	"section": true,
	"yield":   true,
	"include": true,
}

var bareDirectives = map[string]bool{
	"else":       true,
	"endif":      true,
	"empty":      true,
	"endfor":     true,
	"endsection": true,
}

func tryLexDirective(src string, atIdx int, startLine int) (name, arg string, nextIdx int, ok bool, err error) {
	n := len(src)
	j := atIdx + 1
	for j < n && isIdentChar(src[j]) {
		j++
	}
	if j == atIdx+1 {
		return "", "", 0, false, nil
	}
	word := src[atIdx+1 : j]

	if bareDirectives[word] {
		return word, "", j, true, nil
	}
	if !parenDirectives[word] {
		return "", "", 0, false, nil
	}

	// Skip horizontal whitespace before '('
	k := j
	for k < n && (src[k] == ' ' || src[k] == '\t') {
		k++
	}
	if k >= n || src[k] != '(' {
		return "", "", 0, false, fmt.Errorf("view: directive @%s requires (...) at line %d", word, startLine)
	}

	// Match balanced parentheses, respecting string literals
	depth := 0
	var quote byte
	argStart := k + 1
	for p := k; p < n; p++ {
		c := src[p]
		if quote != 0 {
			if c == '\\' && p+1 < n {
				p++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				rawArg := strings.TrimFunc(src[argStart:p], unicode.IsSpace)
				return word, rawArg, p + 1, true, nil
			}
		}
	}
	return "", "", 0, false, fmt.Errorf("view: unclosed @%s( at line %d", word, startLine)
}
