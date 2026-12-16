package view

import (
	"bytes"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

type evalContext struct {
	engine *Engine
	scopes []map[string]any
}

func (ec *evalContext) push(scope map[string]any) {
	ec.scopes = append(ec.scopes, scope)
}

func (ec *evalContext) pop() {
	if len(ec.scopes) > 0 {
		ec.scopes = ec.scopes[:len(ec.scopes)-1]
	}
}

func (ec *evalContext) lookupRoot(name string) (any, bool) {
	for i := len(ec.scopes) - 1; i >= 0; i-- {
		if v, ok := ec.scopes[i][name]; ok {
			return v, true
		}
	}
	return nil, false
}

func (ec *evalContext) eval(expr string) (any, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, nil
	}
	return ec.evalNullCoalesce(expr)
}

// evalNullCoalesce handles `a ?? b ?? c`.
func (ec *evalContext) evalNullCoalesce(expr string) (any, error) {
	parts := splitTopLevelOp(expr, "??")
	if len(parts) == 1 {
		return ec.evalOr(parts[0])
	}
	for i, part := range parts {
		val, err := ec.evalOr(part)
		if err != nil && i < len(parts)-1 {
			continue
		}
		if err != nil {
			return nil, err
		}
		if val != nil {
			return val, nil
		}
	}
	return nil, nil
}

func (ec *evalContext) evalOr(expr string) (any, error) {
	parts := splitTopLevelOp(expr, "||")
	if len(parts) == 1 {
		return ec.evalAnd(parts[0])
	}
	for _, part := range parts {
		val, err := ec.evalAnd(part)
		if err != nil {
			return nil, err
		}
		if isTruthy(val) {
			return true, nil
		}
	}
	return false, nil
}

func (ec *evalContext) evalAnd(expr string) (any, error) {
	parts := splitTopLevelOp(expr, "&&")
	if len(parts) == 1 {
		return ec.evalComparison(parts[0])
	}
	for _, part := range parts {
		val, err := ec.evalComparison(part)
		if err != nil {
			return nil, err
		}
		if !isTruthy(val) {
			return false, nil
		}
	}
	return true, nil
}

func (ec *evalContext) evalComparison(expr string) (any, error) {
	ops := []string{"==", "!=", ">=", "<=", ">", "<"}
	for _, op := range ops {
		if lhs, rhs, ok := splitTopLevelBinary(expr, op); ok {
			lv, err := ec.evalUnary(lhs)
			if err != nil {
				return nil, err
			}
			rv, err := ec.evalUnary(rhs)
			if err != nil {
				return nil, err
			}
			return compareValues(lv, rv, op), nil
		}
	}
	return ec.evalUnary(expr)
}

func (ec *evalContext) evalUnary(expr string) (any, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "!") {
		v, err := ec.evalUnary(expr[1:])
		if err != nil {
			return nil, err
		}
		return !isTruthy(v), nil
	}
	return ec.evalPrimary(expr)
}

func (ec *evalContext) evalPrimary(expr string) (any, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, nil
	}

	// Parenthesized expression
	if expr[0] == '(' && findMatchingParen(expr, 0) == len(expr)-1 {
		return ec.eval(expr[1 : len(expr)-1])
	}

	// String literal
	if (expr[0] == '"' || expr[0] == '\'') && findMatchingQuote(expr, 0) == len(expr)-1 {
		return unquoteString(expr), nil
	}

	// Boolean / nil literals
	switch expr {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "nil", "null":
		return nil, nil
	}

	// Numeric literal
	if isNumericLiteral(expr) {
		if strings.ContainsRune(expr, '.') {
			if f, err := strconv.ParseFloat(expr, 64); err == nil {
				return f, nil
			}
		} else {
			if n, err := strconv.ParseInt(expr, 10, 64); err == nil {
				return n, nil
			}
		}
	}

	// Function call: ident(...)
	if lp := strings.IndexByte(expr, '('); lp > 0 && findMatchingParen(expr, lp) == len(expr)-1 {
		fnName := strings.TrimSpace(expr[:lp])
		if isSimpleIdent(fnName) {
			argStr := expr[lp+1 : len(expr)-1]
			return ec.evalCall(fnName, argStr)
		}
	}

	// Dot-path lookup: a.b.c
	return ec.evalPath(expr)
}

func (ec *evalContext) evalPath(path string) (any, error) {
	segs := strings.Split(path, ".")
	cur, ok := ec.lookupRoot(segs[0])
	if !ok {
		return nil, nil
	}
	for _, seg := range segs[1:] {
		if cur == nil {
			return nil, nil
		}
		cur = accessMember(cur, seg)
	}
	return cur, nil
}

func accessMember(obj any, key string) any {
	if obj == nil {
		return nil
	}
	switch m := obj.(type) {
	case map[string]any:
		return m[key]
	case map[string]string:
		if v, ok := m[key]; ok {
			return v
		}
		return nil
	}

	rv := reflect.ValueOf(obj)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}

	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() == reflect.String {
			val := rv.MapIndex(reflect.ValueOf(key))
			if val.IsValid() {
				return val.Interface()
			}
		}
		return nil
	case reflect.Struct:
		rt := rv.Type()
		// Direct exported field match
		if f, ok := rt.FieldByName(key); ok && f.IsExported() {
			return rv.FieldByIndex(f.Index).Interface()
		}
		// Case-insensitive or json tag match
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			if !f.IsExported() {
				continue
			}
			if tag := f.Tag.Get("json"); tag != "" {
				name := strings.Split(tag, ",")[0]
				if name == key {
					return rv.Field(i).Interface()
				}
			}
			if strings.EqualFold(f.Name, key) {
				return rv.Field(i).Interface()
			}
		}
		return nil
	case reflect.Slice, reflect.Array:
		idx, err := strconv.Atoi(key)
		if err == nil && idx >= 0 && idx < rv.Len() {
			return rv.Index(idx).Interface()
		}
		return nil
	default:
		return nil
	}
}

func (ec *evalContext) evalCall(name, rawArgs string) (any, error) {
	posArgs, kwArgs, err := ec.parseCallArgs(rawArgs)
	if err != nil {
		return nil, err
	}

	switch name {
	case "route":
		if len(posArgs) == 0 {
			return nil, fmt.Errorf("view: route() requires a route name")
		}
		if ec.engine.urlFunc == nil {
			return nil, fmt.Errorf("view: route() helper not configured")
		}
		rName := fmt.Sprint(posArgs[0])
		return ec.engine.urlFunc(rName, kwArgs)

	case "signed_route":
		if len(posArgs) == 0 {
			return nil, fmt.Errorf("view: signed_route() requires a route name")
		}
		if ec.engine.signedURLFunc == nil {
			return nil, fmt.Errorf("view: signed_route() helper not configured")
		}
		rName := fmt.Sprint(posArgs[0])
		var ttl time.Duration
		if rawTTL, ok := kwArgs["ttl"]; ok {
			delete(kwArgs, "ttl")
			if sec, ok := toFloat(rawTTL); ok {
				ttl = time.Duration(sec) * time.Second
			}
		}
		var secret []string
		if rawSec, ok := kwArgs["secret"]; ok {
			delete(kwArgs, "secret")
			secret = []string{fmt.Sprint(rawSec)}
		}
		return ec.engine.signedURLFunc(rName, kwArgs, ttl, secret...)

	case "csrf_field":
		tok := ""
		if ec.engine.csrfFunc != nil {
			tok = ec.engine.csrfFunc()
		} else if v, ok := ec.lookupRoot("_csrf"); ok && v != nil {
			tok = fmt.Sprint(v)
		} else if v, ok := ec.lookupRoot("csrf_token"); ok && v != nil {
			tok = fmt.Sprint(v)
		}
		var buf bytes.Buffer
		buf.WriteString(`<input type="hidden" name="_token" value="`)
		escapeHTMLInto(&buf, tok)
		buf.WriteString(`">`)
		return buf.String(), nil

	case "method_field":
		method := "POST"
		if len(posArgs) > 0 && posArgs[0] != nil {
			method = strings.ToUpper(fmt.Sprint(posArgs[0]))
		}
		var buf bytes.Buffer
		buf.WriteString(`<input type="hidden" name="_method" value="`)
		escapeHTMLInto(&buf, method)
		buf.WriteString(`">`)
		return buf.String(), nil
	}

	if fn, ok := ec.engine.funcs[name]; ok {
		return fn(posArgs, kwArgs)
	}
	return nil, fmt.Errorf("view: unknown helper function %q", name)
}

func (ec *evalContext) parseCallArgs(raw string) ([]any, map[string]any, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, map[string]any{}, nil
	}
	parts := splitTopLevelCommaAll(raw)
	var posArgs []any
	kwArgs := make(map[string]any)
	for _, part := range parts {
		if eq := findTopLevelAssign(part); eq > 0 {
			k := strings.TrimSpace(part[:eq])
			vExpr := strings.TrimSpace(part[eq+1:])
			val, err := ec.eval(vExpr)
			if err != nil {
				return nil, nil, err
			}
			kwArgs[k] = val
		} else {
			val, err := ec.eval(part)
			if err != nil {
				return nil, nil, err
			}
			posArgs = append(posArgs, val)
		}
	}
	return posArgs, kwArgs, nil
}

// --- Lexing/Splitting helpers for expressions ---

func splitTopLevelOp(expr, op string) []string {
	var parts []string
	depth := 0
	var quote byte
	start := 0
	n := len(expr)
	opLen := len(op)

	for i := 0; i < n; i++ {
		c := expr[i]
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
		if c == '(' {
			depth++
			continue
		}
		if c == ')' {
			depth--
			continue
		}
		if depth == 0 && i+opLen <= n && expr[i:i+opLen] == op {
			parts = append(parts, strings.TrimSpace(expr[start:i]))
			i += opLen - 1
			start = i + 1
		}
	}
	parts = append(parts, strings.TrimSpace(expr[start:]))
	return parts
}

func splitTopLevelBinary(expr, op string) (string, string, bool) {
	depth := 0
	var quote byte
	n := len(expr)
	opLen := len(op)

	for i := 0; i < n; i++ {
		c := expr[i]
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
		if c == '(' {
			depth++
			continue
		}
		if c == ')' {
			depth--
			continue
		}
		if depth == 0 && i+opLen <= n && expr[i:i+opLen] == op {
			// Avoid matching '=' inside '==', '!=', '>=', '<='
			if op == ">" && i+1 < n && expr[i+1] == '=' {
				continue
			}
			if op == "<" && i+1 < n && expr[i+1] == '=' {
				continue
			}
			return strings.TrimSpace(expr[:i]), strings.TrimSpace(expr[i+opLen:]), true
		}
	}
	return "", "", false
}

func splitTopLevelCommaAll(s string) []string {
	var parts []string
	depth := 0
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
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
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
		} else if c == ',' && depth == 0 {
			parts = append(parts, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	parts = append(parts, strings.TrimSpace(s[start:]))
	return parts
}

func findTopLevelAssign(s string) int {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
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
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
		} else if c == '=' && depth == 0 {
			if i+1 < len(s) && s[i+1] == '=' {
				i++
				continue
			}
			if i > 0 && (s[i-1] == '!' || s[i-1] == '>' || s[i-1] == '<') {
				continue
			}
			return i
		}
	}
	return -1
}

func findMatchingParen(s string, openIdx int) int {
	depth := 0
	var quote byte
	for i := openIdx; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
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
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func findMatchingQuote(s string, openIdx int) int {
	q := s[openIdx]
	for i := openIdx + 1; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == q {
			return i
		}
	}
	return -1
}

func unquoteString(s string) string {
	inner := s[1 : len(s)-1]
	if !strings.ContainsRune(inner, '\\') {
		return inner
	}
	var b strings.Builder
	b.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			i++
			switch inner[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(inner[i])
			}
		} else {
			b.WriteByte(inner[i])
		}
	}
	return b.String()
}

func isNumericLiteral(s string) bool {
	if s == "" {
		return false
	}
	start := 0
	if s[0] == '-' || s[0] == '+' {
		if len(s) == 1 {
			return false
		}
		start = 1
	}
	dots := 0
	for i := start; i < len(s); i++ {
		if s[i] == '.' {
			dots++
			if dots > 1 {
				return false
			}
		} else if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSimpleIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isIdentChar(s[i]) {
			return false
		}
	}
	return true
}

// --- Value truthiness, comparison, and XSS escaping ---

func isTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch val := v.(type) {
	case bool:
		return val
	case string:
		return val != ""
	case int:
		return val != 0
	case int64:
		return val != 0
	case int32:
		return val != 0
	case uint:
		return val != 0
	case uint64:
		return val != 0
	case float64:
		return val != 0
	case float32:
		return val != 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.String:
		return rv.Len() > 0
	case reflect.Pointer, reflect.Interface:
		return !rv.IsNil()
	default:
		return true
	}
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	default:
		return 0, false
	}
}

func compareValues(a, b any, op string) bool {
	if fa, okA := toFloat(a); okA {
		if fb, okB := toFloat(b); okB {
			switch op {
			case "==":
				return fa == fb
			case "!=":
				return fa != fb
			case ">":
				return fa > fb
			case "<":
				return fa < fb
			case ">=":
				return fa >= fb
			case "<=":
				return fa <= fb
			}
		}
	}

	if a == nil || b == nil {
		switch op {
		case "==":
			return a == nil && b == nil
		case "!=":
			return !(a == nil && b == nil)
		default:
			return false
		}
	}

	sa := fmt.Sprint(a)
	sb := fmt.Sprint(b)
	switch op {
	case "==":
		return sa == sb
	case "!=":
		return sa != sb
	case ">":
		return sa > sb
	case "<":
		return sa < sb
	case ">=":
		return sa >= sb
	case "<=":
		return sa <= sb
	default:
		return false
	}
}

func escapeHTMLInto(buf *bytes.Buffer, s string) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			buf.WriteString("&amp;")
		case '<':
			buf.WriteString("&lt;")
		case '>':
			buf.WriteString("&gt;")
		case '"':
			buf.WriteString("&#34;")
		case '\'':
			buf.WriteString("&#39;")
		default:
			buf.WriteByte(s[i])
		}
	}
}
