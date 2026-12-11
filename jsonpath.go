package qlx

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// JSONPath is a typed SQL/JSON path expression. It is built from steps, never
// parsed from text, so a path can neither be malformed nor carry anything but
// path syntax. Values that vary at run time travel as PASSING variables, not
// inside the path.
//
//	qlx.Root().Key("items").AllElements().Filter(qlx.At().Key("price").Gt(10)).Key("sku")
//	=> $.items[*] ? (@.price > 10).sku
type JSONPath struct {
	root  string // "$" or "@"
	steps []string
	mode  string // "", "lax", "strict"
	err   error
}

// Root is the context item: $.
func Root() JSONPath { return JSONPath{root: "$"} }

// At is the current item inside a filter: @.
func At() JSONPath { return JSONPath{root: "@"} }

func validPathVar(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

// Var is a PASSING variable: $name. The name must be declared with Passing.
func Var(name string) JSONPath {
	if !validPathVar(name) {
		return JSONPath{err: fmt.Errorf("%w: invalid JSON path variable %q", ErrInvalidIdent, name)}
	}
	return JSONPath{root: "$" + name}
}

func (p JSONPath) add(s string) JSONPath {
	p.steps = append(p.steps[:len(p.steps):len(p.steps)], s)
	return p
}

// Lax and Strict set the path mode (the default is lax).
func (p JSONPath) Lax() JSONPath    { p.mode = "lax"; return p }
func (p JSONPath) Strict() JSONPath { p.mode = "strict"; return p }

// Key selects an object member: .key. The name is JSON-quoted.
func (p JSONPath) Key(name string) JSONPath { return p.add("." + jsonQuote(name)) }

// Index selects an array element: [n].
func (p JSONPath) Index(n int) JSONPath { return p.add("[" + strconv.Itoa(n) + "]") }

// Slice selects elements from through to inclusive: [from to to].
func (p JSONPath) Slice(from, to int) JSONPath {
	return p.add("[" + strconv.Itoa(from) + " to " + strconv.Itoa(to) + "]")
}

// Last selects the last element: [last].
func (p JSONPath) Last() JSONPath { return p.add("[last]") }

// AllElements is [*].
func (p JSONPath) AllElements() JSONPath { return p.add("[*]") }

// AllMembers is .*.
func (p JSONPath) AllMembers() JSONPath { return p.add(".*") }

// Descendants is .** (all levels).
func (p JSONPath) Descendants() JSONPath { return p.add(".**") }

// Item methods.
func (p JSONPath) Size() JSONPath     { return p.add(".size()") }
func (p JSONPath) Type() JSONPath     { return p.add(".type()") }
func (p JSONPath) Abs() JSONPath      { return p.add(".abs()") }
func (p JSONPath) Floor() JSONPath    { return p.add(".floor()") }
func (p JSONPath) Ceiling() JSONPath  { return p.add(".ceiling()") }
func (p JSONPath) Double() JSONPath   { return p.add(".double()") }
func (p JSONPath) Number() JSONPath   { return p.add(".number()") }
func (p JSONPath) String() JSONPath   { return p.add(".string()") }
func (p JSONPath) Boolean() JSONPath  { return p.add(".boolean()") }
func (p JSONPath) Integer() JSONPath  { return p.add(".integer()") }
func (p JSONPath) Datetime() JSONPath { return p.add(".datetime()") }

// Filter keeps the items for which the condition holds: ? (cond).
func (p JSONPath) Filter(c PathCond) JSONPath {
	if p.err == nil {
		if c.err != nil {
			p.err = c.err
		} else if c.s == "" {
			p.err = fmt.Errorf("%w: empty JSON path filter condition", ErrShape)
		}
	}
	return p.add(" ? (" + c.s + ")")
}

func (p JSONPath) text() string {
	var b strings.Builder
	if p.mode != "" {
		b.WriteString(p.mode + " ")
	}
	b.WriteString(p.root)
	for _, s := range p.steps {
		b.WriteString(s)
	}
	return b.String()
}

// PathCond is a filter condition.
type PathCond struct {
	s   string
	err error
}

func pathLit(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "null", nil
	case JSONPath:
		if x.err != nil {
			return "", x.err
		}
		if x.root == "" {
			return "", fmt.Errorf("%w: empty JSON path", ErrShape)
		}
		return x.text(), nil
	}
	// Use reflection so that every named type with a supported underlying
	// kind works too (type S string, type N int8, ...). Anything else is a
	// caller error and must not panic.
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool()), nil
	case reflect.String:
		return jsonQuote(rv.String()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(rv.Uint(), 10), nil
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "", fmt.Errorf("%w: %v is not a valid JSON path number", ErrParams, f)
		}
		bits := 64
		if rv.Kind() == reflect.Float32 {
			bits = 32
		}
		return strconv.FormatFloat(f, 'g', -1, bits), nil
	}
	return "", fmt.Errorf("%w: unsupported JSON path literal %T", ErrParams, v)
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s) // never fails for a string
	return string(b)
}

func (p JSONPath) pathErr() error {
	if p.err != nil {
		return p.err
	}
	if p.root == "" {
		return fmt.Errorf("%w: empty JSON path", ErrShape)
	}
	return nil
}

func (p JSONPath) cmp(op string, v any) PathCond {
	if err := p.pathErr(); err != nil {
		return PathCond{err: err}
	}
	lit, err := pathLit(v)
	if err != nil {
		return PathCond{err: err}
	}
	return PathCond{s: "(" + p.text() + " " + op + " " + lit + ")"}
}

// Comparisons against a literal (number, string, bool, nil) or another path.
func (p JSONPath) Eq(v any) PathCond  { return p.cmp("==", v) }
func (p JSONPath) Ne(v any) PathCond  { return p.cmp("!=", v) }
func (p JSONPath) Gt(v any) PathCond  { return p.cmp(">", v) }
func (p JSONPath) Gte(v any) PathCond { return p.cmp(">=", v) }
func (p JSONPath) Lt(v any) PathCond  { return p.cmp("<", v) }
func (p JSONPath) Lte(v any) PathCond { return p.cmp("<=", v) }

// Exists is exists(path).
func (p JSONPath) Exists() PathCond {
	if err := p.pathErr(); err != nil {
		return PathCond{err: err}
	}
	return PathCond{s: "exists(" + p.text() + ")"}
}

// StartsWith is path starts with "prefix".
func (p JSONPath) StartsWith(prefix string) PathCond {
	if err := p.pathErr(); err != nil {
		return PathCond{err: err}
	}
	return PathCond{s: "(" + p.text() + " starts with " + jsonQuote(prefix) + ")"}
}

func combinePathErr(a, b PathCond) error {
	for _, c := range []PathCond{a, b} {
		if c.err != nil {
			return c.err
		}
		if c.s == "" {
			return fmt.Errorf("%w: empty JSON path filter condition", ErrShape)
		}
	}
	return nil
}

// PathAnd, PathOr and PathNot combine conditions.
func PathAnd(a, b PathCond) PathCond {
	if err := combinePathErr(a, b); err != nil {
		return PathCond{err: err}
	}
	return PathCond{s: "(" + a.s + " && " + b.s + ")"}
}
func PathOr(a, b PathCond) PathCond {
	if err := combinePathErr(a, b); err != nil {
		return PathCond{err: err}
	}
	return PathCond{s: "(" + a.s + " || " + b.s + ")"}
}
func PathNot(a PathCond) PathCond {
	if a.err != nil {
		return PathCond{err: a.err}
	}
	if a.s == "" {
		return PathCond{err: fmt.Errorf("%w: empty JSON path filter condition", ErrShape)}
	}
	return PathCond{s: "!(" + a.s + ")"}
}

// pathNode renders the path as a string literal. E” form is used so the
// result does not depend on standard_conforming_strings: backslashes are
// doubled and quotes doubled. The text can only contain what the builder
// emits, but the escaping is done anyway.
type pathNode struct{ p JSONPath }

func (n pathNode) render(b *builder) {
	if err := n.p.pathErr(); err != nil {
		b.fail(err)
		return
	}
	s := n.p.text()
	if strings.ContainsRune(s, 0) {
		b.fail(fmt.Errorf("%w: NUL in JSON path", ErrShape))
		return
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `''`)
	b.write("E'" + s + "'")
}
