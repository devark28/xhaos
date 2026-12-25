package workflow

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// The expression language of section 4.10: `.` access, == != < <= > >=, && || !,
// string, number and boolean literals, and len, startsWith, endsWith, contains.
// Nothing else: no assignment, no loops, no other calls. A name that is not
// there reads as null, so a condition on a field an event does not have is
// false rather than an error.

// Eval evaluates one expression against roots (event, incoming, actions, vars, run).
func Eval(src string, roots map[string]any) (any, error) {
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, roots: roots}
	v, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.i < len(p.toks) {
		return nil, fmt.Errorf("unexpected %q in %q", p.toks[p.i].text, src)
	}
	return v, nil
}

// Truthy is how a condition is read: null, false, 0 and "" are false.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	}
	if n, ok := number(v); ok {
		return n != 0
	}
	return true
}

// Condition evaluates a `where` or an `if`. An empty one is true.
func Condition(src string, roots map[string]any) (bool, error) {
	if strings.TrimSpace(src) == "" {
		return true, nil
	}
	v, err := Eval(src, roots)
	return Truthy(v), err
}

// Expand fills the ${…} parts of a text. When one ${…} is the whole text the
// value keeps its type (an agent number stays a number); inside a text it is
// written out.
func Expand(text string, roots map[string]any) (any, error) {
	if !strings.Contains(text, "${") {
		return text, nil
	}
	if strings.HasPrefix(text, "${") && strings.HasSuffix(text, "}") && strings.Count(text, "${") == 1 && !strings.Contains(text[2:len(text)-1], "}") {
		return Eval(text[2:len(text)-1], roots)
	}
	var b strings.Builder
	for {
		i := strings.Index(text, "${")
		if i < 0 {
			b.WriteString(text)
			return b.String(), nil
		}
		j := strings.Index(text[i:], "}")
		if j < 0 {
			return nil, fmt.Errorf("unterminated ${ in %q", text)
		}
		b.WriteString(text[:i])
		v, err := Eval(text[i+2:i+j], roots)
		if err != nil {
			return nil, err
		}
		b.WriteString(show(v))
		text = text[i+j+1:]
	}
}

// ExpandText is Expand for a text field: always a string.
func ExpandText(text string, roots map[string]any) (string, error) {
	v, err := Expand(text, roots)
	if err != nil {
		return "", err
	}
	return show(v), nil
}

// ExpandAll fills every string inside a value (a map or a list too).
func ExpandAll(v any, roots map[string]any) (any, error) {
	switch x := v.(type) {
	case string:
		return Expand(x, roots)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			r, err := ExpandAll(e, roots)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			r, err := ExpandAll(e, roots)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	}
	return v, nil
}

// show writes a value into a text.
func show(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case map[string]any, []any:
		return fmt.Sprint(x)
	}
	return fmt.Sprint(v)
}

type token struct {
	kind string // ident, num, str, op
	text string
}

func lex(src string) ([]token, error) {
	var toks []token
	rs := []rune(src)
	for i := 0; i < len(rs); {
		r := rs[i]
		switch {
		case unicode.IsSpace(r):
			i++
		case r == '\'' || r == '"':
			j := i + 1
			for j < len(rs) && rs[j] != r {
				j++
			}
			if j >= len(rs) {
				return nil, fmt.Errorf("a quote is not closed in %q", src)
			}
			toks = append(toks, token{"str", string(rs[i+1 : j])})
			i = j + 1
		case unicode.IsDigit(r):
			j := i
			for j < len(rs) && (unicode.IsDigit(rs[j]) || rs[j] == '.' && j+1 < len(rs) && unicode.IsDigit(rs[j+1])) {
				j++
			}
			toks = append(toks, token{"num", string(rs[i:j])})
			i = j
		case r == '_' || unicode.IsLetter(r):
			j := i
			for j < len(rs) && (rs[j] == '_' || unicode.IsLetter(rs[j]) || unicode.IsDigit(rs[j])) {
				j++
			}
			toks = append(toks, token{"ident", string(rs[i:j])})
			i = j
		default:
			two := ""
			if i+1 < len(rs) {
				two = string(rs[i : i+2])
			}
			switch two {
			case "==", "!=", "<=", ">=", "&&", "||":
				toks = append(toks, token{"op", two})
				i += 2
				continue
			}
			if strings.ContainsRune("<>!().,", r) {
				toks = append(toks, token{"op", string(r)})
				i++
				continue
			}
			return nil, fmt.Errorf("unexpected %q in %q", string(r), src)
		}
	}
	return toks, nil
}

type parser struct {
	toks  []token
	i     int
	roots map[string]any
}

func (p *parser) peek(ops ...string) (string, bool) {
	if p.i < len(p.toks) && p.toks[p.i].kind == "op" {
		for _, o := range ops {
			if p.toks[p.i].text == o {
				return o, true
			}
		}
	}
	return "", false
}

func (p *parser) or() (any, error) {
	l, err := p.and()
	for err == nil {
		if _, ok := p.peek("||"); !ok {
			break
		}
		p.i++
		var r any
		if r, err = p.and(); err == nil {
			l = Truthy(l) || Truthy(r)
		}
	}
	return l, err
}

func (p *parser) and() (any, error) {
	l, err := p.equality()
	for err == nil {
		if _, ok := p.peek("&&"); !ok {
			break
		}
		p.i++
		var r any
		if r, err = p.equality(); err == nil {
			l = Truthy(l) && Truthy(r)
		}
	}
	return l, err
}

func (p *parser) equality() (any, error) {
	l, err := p.compare()
	for err == nil {
		op, ok := p.peek("==", "!=")
		if !ok {
			break
		}
		p.i++
		var r any
		if r, err = p.compare(); err == nil {
			eq := equal(l, r)
			l = eq == (op == "==")
		}
	}
	return l, err
}

func (p *parser) compare() (any, error) {
	l, err := p.unary()
	for err == nil {
		op, ok := p.peek("<", "<=", ">", ">=")
		if !ok {
			break
		}
		p.i++
		var r any
		if r, err = p.unary(); err != nil {
			break
		}
		a, aok := number(l)
		b, bok := number(r)
		sa, saok := l.(string)
		sb, sbok := r.(string)
		switch {
		case aok && bok:
			l = cmp(op, a < b, a == b)
		case saok && sbok:
			l = cmp(op, sa < sb, sa == sb)
		case l == nil || r == nil:
			l = false
		default:
			return nil, fmt.Errorf("can not compare %s with %s", describe(l), describe(r))
		}
	}
	return l, err
}

func cmp(op string, less, eq bool) bool {
	switch op {
	case "<":
		return less
	case "<=":
		return less || eq
	case ">":
		return !less && !eq
	}
	return !less
}

func (p *parser) unary() (any, error) {
	if _, ok := p.peek("!"); ok {
		p.i++
		v, err := p.unary()
		return !Truthy(v), err
	}
	return p.primary()
}

func (p *parser) primary() (any, error) {
	if p.i >= len(p.toks) {
		return nil, fmt.Errorf("the expression ends too soon")
	}
	t := p.toks[p.i]
	p.i++
	switch t.kind {
	case "str":
		return t.text, nil
	case "num":
		n, err := strconv.ParseFloat(t.text, 64)
		return n, err
	case "op":
		if t.text == "(" {
			v, err := p.or()
			if err != nil {
				return nil, err
			}
			if _, ok := p.peek(")"); !ok {
				return nil, fmt.Errorf("a ( is not closed")
			}
			p.i++
			return v, nil
		}
		return nil, fmt.Errorf("unexpected %q", t.text)
	}
	switch t.text {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	}
	if _, ok := p.peek("("); ok {
		return p.call(t.text)
	}
	var v any = p.roots[t.text]
	if _, known := p.roots[t.text]; !known && !contains(ExpressionRoots, t.text) {
		return nil, fmt.Errorf("unknown name %q", t.text)
	}
	for {
		if _, ok := p.peek("."); !ok {
			return v, nil
		}
		p.i++
		if p.i >= len(p.toks) || p.toks[p.i].kind != "ident" {
			return nil, fmt.Errorf("a name must follow the .")
		}
		name := p.toks[p.i].text
		p.i++
		m, _ := v.(map[string]any)
		v = m[name]
	}
}

func (p *parser) call(name string) (any, error) {
	if !contains(Functions, name) {
		return nil, fmt.Errorf("unknown function %q", name)
	}
	p.i++ // (
	var args []any
	if _, ok := p.peek(")"); !ok {
		for {
			a, err := p.or()
			if err != nil {
				return nil, err
			}
			args = append(args, a)
			if _, ok := p.peek(","); !ok {
				break
			}
			p.i++
		}
	}
	if _, ok := p.peek(")"); !ok {
		return nil, fmt.Errorf("a ( is not closed after %s", name)
	}
	p.i++
	want := 2
	if name == "len" {
		want = 1
	}
	if len(args) != want {
		return nil, fmt.Errorf("%s takes %d argument(s)", name, want)
	}
	switch name {
	case "len":
		switch x := args[0].(type) {
		case nil:
			return float64(0), nil
		case string:
			return float64(len([]rune(x))), nil
		case []any:
			return float64(len(x)), nil
		case map[string]any:
			return float64(len(x)), nil
		}
		return nil, fmt.Errorf("len needs text, a list or a map")
	}
	s, sok := args[0].(string)
	if args[0] == nil {
		return false, nil
	}
	if name == "contains" {
		if list, ok := args[0].([]any); ok {
			for _, e := range list {
				if equal(e, args[1]) {
					return true, nil
				}
			}
			return false, nil
		}
	}
	t, tok := args[1].(string)
	if !sok || !tok {
		return nil, fmt.Errorf("%s needs text", name)
	}
	switch name {
	case "startsWith":
		return strings.HasPrefix(s, t), nil
	case "endsWith":
		return strings.HasSuffix(s, t), nil
	}
	return strings.Contains(s, t), nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func equal(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if x, ok := number(a); ok {
		y, ok := number(b)
		return ok && x == y
	}
	switch x := a.(type) {
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func describe(v any) string {
	switch v.(type) {
	case nil:
		return "nothing"
	case string:
		return "text"
	case bool:
		return "true/false"
	case map[string]any, []any:
		return "a list or map"
	}
	return "a number"
}
