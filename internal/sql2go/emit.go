package sql2go

import (
	"fmt"
	"go/format"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/noobmaisfier/qlx/internal/codegen"
)

// Options controls the emitted code.
type Options struct {
	Q   string // identifier the qlx package is imported as (default "q")
	Pkg string // qualifier of the generated package; "" when it is dot-imported
	SQL string // original text, used to turn parse-tree offsets into line:col
}

// Result is the emitted code for one input.
type Result struct {
	Code     string   // Go statements: alias declarations then `stmt := ...`
	Imports  []string // import paths the code needs besides the generated package
	Warnings []string
}

// Convert emits QLX code for every statement of a parse tree. names comes
// from codegen.Names so symbols match the generated package.
func Convert(treeJSON string, names []codegen.TableName, o Options) (*Result, error) {
	stmts, err := parseTree(treeJSON)
	if err != nil {
		return nil, err
	}
	if o.Q == "" {
		o.Q = "q"
	}
	res := &Result{}
	imports := map[string]bool{"github.com/noobmaisfier/qlx": true}
	used := map[string]bool{o.Q: true}
	if o.Pkg != "" {
		used[o.Pkg] = true
	}
	for i := range stmts {
		name := "stmt"
		if len(stmts) > 1 {
			name = "stmt" + strconv.Itoa(i+1)
		}
		used[name] = true
	}
	var parts []string
	for i, st := range stmts {
		c := &conv{o: o, names: names, imports: imports, used: used}
		name := "stmt"
		if len(stmts) > 1 {
			name = "stmt" + strconv.Itoa(i+1)
		}
		code, err := c.statement(st)
		if err != nil {
			if len(stmts) > 1 {
				return nil, fmt.Errorf("statement %d: %w", i+1, err)
			}
			return nil, err
		}
		var b strings.Builder
		for _, d := range c.decls {
			b.WriteString(d + "\n")
		}
		b.WriteString(name + " := " + code)
		parts = append(parts, b.String())
		res.Warnings = append(res.Warnings, c.warns...)
	}
	code, err := tidy(strings.Join(parts, "\n\n"))
	if err != nil {
		return nil, err
	}
	res.Code = code
	for p := range imports {
		res.Imports = append(res.Imports, p)
	}
	sort.Strings(res.Imports)
	return res, nil
}

// tidy runs gofmt over the snippet by wrapping it in a function body. A
// snippet gofmt cannot parse is an error, never a pass-through: returning
// unparseable code as success would hide an emitter bug.
func tidy(code string) (string, error) {
	src := "package p\nfunc _() {\n" + code + "\n}\n"
	out, err := format.Source([]byte(src))
	if err != nil {
		return "", fmt.Errorf("sql2go: generated code is not valid Go: %v:\n%s", err, code)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) < 4 {
		return "", fmt.Errorf("sql2go: generated code is not valid Go:\n%s", code)
	}
	var b []string
	for _, l := range lines[3 : len(lines)-1] {
		b = append(b, strings.TrimPrefix(l, "\t"))
	}
	return strings.Join(b, "\n"), nil
}

// binding is a relation visible in a scope.
type binding struct {
	qual     string // alias, or the relation name
	code     string // Go expression for the table value: "Users" or "u"
	tbl      codegen.TableName
	excluded bool // the EXCLUDED pseudo-table of ON CONFLICT
	only     bool // the RangeVar carried ONLY
}

// relCode is the table expression, with ONLY when the SQL had it.
func (b binding) relCode() string {
	if b.only {
		return b.code + ".Only()"
	}
	return b.code
}

type scope struct {
	b      []binding
	cols   []scopeCol
	parent *scope
}

type scopeCol struct {
	name          string
	qual          string
	val           val
	fullCoalesced bool
}

type litv struct {
	kind string // int, float, str, bool, null
	text string
}

// val is an emitted expression with what is known about its Go type and
// about the Go wrapper the emitted code yields. The wrapper decides which
// chained calls compile: a family column or family expression (NumCol,
// TextExpr, ...) carries Gt/Add/Lower/...; AggExpr carries only the literal
// Eq..Lte comparisons (AggPred, HAVING only); a bare Expr[T] (Excluded(),
// Coalesce(...)) carries only Eq/Ne/EqX/NeX/IsNull/IsNotNull/In.
type val struct {
	code string
	col  *codegen.ColumnName
	lit  *litv
	goT  string // Go type of the value, "" when unknown
	fam  string // num, text, time, bool, ... or ""
	pred bool
	agg  bool // AggExpr[T]
	bare bool // Expr[T] with no family wrapper: Excluded(), Coalesce results
	// aggPred marks an AggPred: an AggExpr literal comparison. It is a
	// HavingCond, not a Pred, so asPred accepts it only at the top level
	// of a HAVING clause (never under Not/And/Or, never in WHERE/ON).
	aggPred bool
}

// bareAggOrPred reports whether v has no family wrapper at all: a bare
// Expr[T], an AggExpr or a Pred carries none of the family methods
// (Lower, Add, Gt, Concat, ...), so chaining one on it would not compile.
func (v val) bareAggOrPred() bool { return v.bare || v.agg || v.pred }

// aggOrPred reports whether v is an AggExpr or a Pred: neither is an
// Operand, so neither can be handed to an X-form method or a function
// wrapper that takes an Operand (a bare Expr[T] can).
func (v val) aggOrPred() bool { return v.agg || v.pred }

type conv struct {
	o       Options
	names   []codegen.TableName
	imports map[string]bool
	used    map[string]bool
	decls   []string
	warns   []string
	sc      *scope
	exists  bool           // the SELECT being converted is the body of EXISTS(...)
	having  bool           // converting a HAVING clause: top-level AggPreds are accepted
	aliases map[string]val // select-list aliases, for ORDER BY
	items   []val          // select-list values in order, for ordinals
}

func (c *conv) warn(f string, a ...any) { c.warns = append(c.warns, fmt.Sprintf(f, a...)) }

func (c *conv) unsupported(n map[string]any, what, hint string) error {
	e := &Unsupported{What: what, Hint: hint}
	if n != nil {
		if loc, ok := n["location"].(float64); ok && c.o.SQL != "" {
			e.Line, e.Col = lineCol(c.o.SQL, int(loc))
		}
	}
	return e
}

func lineCol(sql string, off int) (int, int) {
	// pg_query reports -1 for a node with no position, and offsets past the
	// end for nodes it synthesised.
	if off < 0 {
		off = 0
	}
	if off > len(sql) {
		off = len(sql)
	}
	line, col := 1, 1
	for _, r := range sql[:off] {
		if r == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

func (c *conv) qual(sym string) string {
	if c.o.Pkg == "" {
		return sym
	}
	return c.o.Pkg + "." + sym
}

func (c *conv) need(path string) { c.imports[path] = true }

var goKeywords = map[string]bool{"break": true, "case": true, "chan": true, "const": true, "continue": true,
	"default": true, "defer": true, "else": true, "fallthrough": true, "for": true, "func": true, "go": true,
	"goto": true, "if": true, "import": true, "interface": true, "map": true, "package": true, "range": true,
	"return": true, "select": true, "struct": true, "switch": true, "type": true, "var": true, "stmt": true,
	"nil": true, "true": true, "false": true, "qt": true}

func (c *conv) varName(alias string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(alias) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	n := b.String()
	// Test the first rune, not the first byte: an alias starting with a
	// multi-byte digit (e.g. Arabic-Indic U+0660) is no more a Go identifier
	// start than an ASCII digit is.
	first, _ := utf8.DecodeRuneInString(n)
	if n == "" || unicode.IsDigit(first) {
		n = "t" + n
	}
	// A table alias may not shadow an import qualifier the emitted code
	// can name (uuid, time, netip, json, qt, the generated package):
	// `AS uuid` would make every later uuid.UUID reference uncompilable.
	for goKeywords[n] || c.used[n] || qualImports[n] != "" {
		n += "_"
	}
	c.used[n] = true
	return n
}

func (c *conv) table(schema, name string, n map[string]any) (codegen.TableName, error) {
	var hit []codegen.TableName
	for _, t := range c.names {
		if t.SQL == name && (schema == "" || t.Schema == schema) {
			hit = append(hit, t)
		}
	}
	switch len(hit) {
	case 0:
		return codegen.TableName{}, c.unsupported(n, "relation "+strings.Trim(schema+"."+name, "."), "not in schema.lock (or excluded in qlx.json)")
	case 1:
		return hit[0], nil
	}
	return codegen.TableName{}, c.unsupported(n, "relation "+name+" exists in several schemas", "qualify it with a schema")
}

// rangeOnly reports whether a RangeVar carries ONLY. libpg_query's
// protobuf JSON omits false fields, so ONLY appears as an absent "inh"
// (verified against the real parser: plain table references print
// "inh":true, ONLY prints nothing); older C-shaped JSON prints false
// explicitly.
func rangeOnly(f map[string]any) bool {
	v, ok := f["inh"]
	if !ok {
		return true
	}
	b, _ := v.(bool)
	return !b
}

// bindRange adds a RangeVar to the scope and returns its Go expression.
func (c *conv) bindRange(f map[string]any) (binding, error) {
	t, err := c.table(str(f, "schemaname"), str(f, "relname"), f)
	if err != nil {
		return binding{}, err
	}
	b := binding{qual: t.SQL, code: c.qual(t.Symbol), tbl: t, only: rangeOnly(f)}
	if af, ok := f["alias"].(map[string]any); ok { // flat struct in libpg_query's JSON
		alias := str(af, "aliasname")
		if alias != "" {
			if len(list(af, "colnames")) > 0 {
				return binding{}, c.unsupported(f, "column aliases in FROM", "")
			}
			v := c.varName(alias)
			c.decls = append(c.decls, fmt.Sprintf("%s := %s.As(%q)", v, b.code, alias))
			b.qual, b.code = alias, v
		}
	}
	if c.sc == nil {
		c.sc = &scope{}
	}
	c.sc.b = append(c.sc.b, b)
	for _, col := range b.tbl.Columns {
		c.sc.cols = append(c.sc.cols, scopeCol{name: col.SQL, qual: b.qual, val: colVal(b, col)})
	}
	return b, nil
}

func (c *conv) statement(st node) (string, error) {
	k, f := kindOf(st)
	switch k {
	case "SelectStmt":
		return c.selectStmt(f)
	case "InsertStmt":
		return c.insertStmt(f)
	case "UpdateStmt":
		return c.updateStmt(f)
	case "DeleteStmt":
		return c.deleteStmt(f)
	}
	return "", c.unsupported(nil, k, "sql2go converts SELECT, INSERT, UPDATE and DELETE")
}

// ---- column and literal rendering ----

func inner(goT string) (string, bool) {
	if strings.HasPrefix(goT, "qt.Null[") && strings.HasSuffix(goT, "]") {
		return goT[len("qt.Null[") : len(goT)-1], true
	}
	return goT, false
}

func colVal(b binding, col codegen.ColumnName) val {
	code := b.code + "." + col.Field
	bare := false
	if b.excluded {
		// Excluded() returns a bare Expr[T]: Eq/Ne/EqX/NeX/IsNull/In
		// compile on it, the family methods (Gt, Add, Lower, ...) do not.
		code += ".Excluded()"
		bare = true
	}
	cc := col
	return val{code: code, col: &cc, goT: col.GoType, fam: col.Family, bare: bare}
}

// arrayElemType reports whether col is a subscriptable array column and,
// if so, its element Go type. Family, not the Go type alone: bytea is
// []byte but is not an array (its generated column has no At/Slice).
func arrayElemType(col codegen.ColumnName) (string, bool) {
	if col.Family != "array" || !strings.HasPrefix(col.GoType, "[]") {
		return "", false
	}
	return col.GoType[2:], true
}

func (c *conv) resolve(sc *scope, fields []string, n map[string]any) (val, error) {
	var schema, qual, col string
	switch len(fields) {
	case 1:
		col = fields[0]
	case 2:
		qual, col = fields[0], fields[1]
	case 3:
		// schema.table.column: the schema disambiguates same-named tables
		// in different schemas, which PostgreSQL accepts.
		schema, qual, col = fields[0], fields[1], fields[2]
	default:
		return val{}, c.unsupported(n, "column reference "+strings.Join(fields, "."), "")
	}
	for s := sc; s != nil; s = s.parent {
		if qual == "" && schema == "" {
			var found []scopeCol
			for _, scCol := range s.cols {
				if scCol.name == col {
					found = append(found, scCol)
				}
			}
			if len(found) == 1 {
				if found[0].fullCoalesced {
					return val{}, c.unsupported(n, "unqualified merged column "+col+" in FULL JOIN USING/NATURAL", "PG coalesces FULL JOIN merged columns with COALESCE(l."+col+", r."+col+"); qualify a side (t."+col+") or use INNER/LEFT/RIGHT JOIN")
				}
				if s != sc {
					for in := sc; in != s; in = in.parent {
						for _, ib := range in.b {
							if ib.qual == found[0].qual {
								return val{}, c.unsupported(n, "column "+strings.Join(fields, ".")+" resolved in an outer scope, shadowed by "+ib.qual+" in an inner one", "alias the inner table differently")
							}
						}
					}
				}
				return found[0].val, nil
			}
			if len(found) > 1 {
				return val{}, c.unsupported(n, "ambiguous column "+col, "PostgreSQL rejects it too")
			}
			continue
		}
		var found []val
		var foundB []binding
		for _, b := range s.b {
			if (qual == "" || schema != "") && b.excluded {
				continue // an unqualified or schema-qualified name never resolves to EXCLUDED
			}
			if schema != "" && b.tbl.Schema != schema {
				continue
			}
			if qual != "" && b.qual != qual {
				continue
			}
			if cc, ok := b.tbl.Column(col); ok {
				found = append(found, colVal(b, cc))
				foundB = append(foundB, b)
			}
		}
		if len(found) == 1 {
			if s != sc {
				// The column resolved to an outer scope. The emitted Go
				// value names it through the symbol, but the SQL text only
				// carries its alias or table name (T.ID renders t.id): a
				// binding of the same name in a more inner scope would
				// capture that name, so the rendered query would read the
				// inner table instead of the outer one.
				for in := sc; in != s; in = in.parent {
					for _, ib := range in.b {
						if ib.qual == foundB[0].qual {
							return val{}, c.unsupported(n, "column "+strings.Join(fields, ".")+" resolved in an outer scope, shadowed by "+ib.qual+" in an inner one", "alias the inner table differently")
						}
					}
				}
			}
			return found[0], nil
		}
		if len(found) > 1 {
			return val{}, c.unsupported(n, "ambiguous column "+col, "PostgreSQL rejects it too")
		}
	}
	return val{}, c.unsupported(n, "unknown column "+strings.Join(fields, "."), "not in schema.lock")
}

func (c *conv) constant(f map[string]any) (*litv, error) {
	if b, _ := f["isnull"].(bool); b {
		return &litv{kind: "null"}, nil
	}
	// PostgreSQL 16+ trees: {"ival":{"ival":5}}; older: {"val":{"Integer":{...}}}.
	if v, ok := f["ival"].(map[string]any); ok {
		x, _ := v["ival"].(float64)
		return &litv{kind: "int", text: strconv.FormatInt(int64(x), 10)}, nil
	}
	if v, ok := f["fval"].(map[string]any); ok {
		t := str(v, "fval")
		// pg_query spells integers beyond int32 (no ival) as an fval, but
		// the token is still an integer: "2147483648" is not fractional.
		if isIntegerToken(t) {
			if n, err := strconv.ParseInt(t, 10, 64); err == nil {
				// Canonicalise: "010" verbatim would be Go octal, and
				// "02147483648" is a decimal on the PostgreSQL side.
				return &litv{kind: "int", text: strconv.FormatInt(n, 10)}, nil
			}
			// Beyond int64 PostgreSQL makes it numeric; keep the float
			// path, but canonicalise the integer text: verbatim
			// leading zeros would be a Go octal literal, not the
			// PostgreSQL decimal.
			t = canonicalIntText(t)
		}
		return &litv{kind: "float", text: t}, nil
	}
	if v, ok := f["sval"].(map[string]any); ok {
		return &litv{kind: "str", text: str(v, "sval")}, nil
	}
	if v, ok := f["boolval"].(map[string]any); ok {
		b, _ := v["boolval"].(bool)
		return &litv{kind: "bool", text: strconv.FormatBool(b)}, nil
	}
	if k, v := kindOf(f["val"]); k != "" {
		switch k {
		case "Integer":
			x, _ := v["ival"].(float64)
			return &litv{kind: "int", text: strconv.FormatInt(int64(x), 10)}, nil
		case "Float":
			t := str(v, "fval")
			if isIntegerToken(t) {
				if n, err := strconv.ParseInt(t, 10, 64); err == nil {
					return &litv{kind: "int", text: strconv.FormatInt(n, 10)}, nil
				}
				t = canonicalIntText(t)
			}
			return &litv{kind: "float", text: t}, nil
		case "String":
			return &litv{kind: "str", text: str(v, "sval")}, nil
		case "Null":
			return &litv{kind: "null"}, nil
		}
	}
	return nil, c.unsupported(f, "constant", "")
}

// canonicalIntText strips leading zeros from a plain integer token so
// it can be emitted as a Go literal: "000777" verbatim is octal in Go
// but decimal in PostgreSQL.
func canonicalIntText(s string) string {
	neg := strings.HasPrefix(s, "-")
	digits := strings.TrimPrefix(s, "-")
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		digits = "0"
	}
	if neg {
		return "-" + digits
	}
	return digits
}

// isIntegerToken reports whether s is a plain integer token: an optional
// minus followed by one or more ASCII digits.
func isIntegerToken(s string) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '-' {
		i++
	}
	if i == len(s) {
		return false
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// famIsNonString reports whether a column family can never take a Go
// string literal, whatever its named Go type's underlying kind.
func famIsNonString(fam string) bool {
	switch fam {
	case "num", "time", "date", "bool", "json", "array":
		return true
	}
	return false
}

var nonStringGo = func(t string) bool {
	return strings.HasPrefix(t, "time.") || strings.HasPrefix(t, "qt.") || strings.HasPrefix(t, "[]") ||
		strings.HasPrefix(t, "int") || strings.HasPrefix(t, "uint") || strings.HasPrefix(t, "float") ||
		t == "bool" || strings.HasPrefix(t, "uuid.") || strings.HasPrefix(t, "netip.") || t == "[16]byte" ||
		strings.HasPrefix(t, "map[") || strings.HasPrefix(t, "struct") || strings.HasPrefix(t, "*") ||
		strings.HasPrefix(t, "[") || strings.HasPrefix(t, "chan ") || strings.HasPrefix(t, "<-chan ") ||
		strings.HasPrefix(t, "func") || strings.HasPrefix(t, "interface")
}

// litCode renders a literal for a slot of Go type goT ("" = unknown). A
// nullable slot takes qt.Some[T](lit) because the generated column types are
// qt.Null[T]; that is the honest spelling of "this value is present".
func (c *conv) litCode(l *litv, goT string, at map[string]any) (string, error) {
	return c.litCodeFam(l, goT, "", at)
}

// litCodeFam is litCode with the slot's column family when known: a
// string literal is only honest for a text-family slot (or a slot whose
// Go type is string-shaped by name); a num/time/date/bool/json/array
// family refuses it even behind a named Go type whose underlying kind
// sql2go cannot see.
func (c *conv) litCodeFam(l *litv, goT, fam string, at map[string]any) (string, error) {
	if in, nullable := inner(goT); nullable {
		if l.kind == "null" {
			return "", c.unsupported(at, "NULL as a value", "use IS NULL, or qt.None[T]() in an assignment")
		}
		innerCode, err := c.litCodeFam(l, in, fam, at)
		if err != nil {
			return "", err
		}
		c.useQt()
		et, err := c.emitType(in)
		if err != nil {
			return "", c.unsupported(at, err.Error(), "write the typed value by hand")
		}
		return fmt.Sprintf("qt.Some[%s](%s)", et, innerCode), nil
	}
	in := goT
	var code string
	switch l.kind {
	case "int", "float":
		if in != "" && !strings.HasPrefix(in, "int") && !strings.HasPrefix(in, "float") {
			if in == "qt.Numeric" {
				return "", c.unsupported(at, "literal for a qt.Numeric slot", "build it with qt.ParseNumeric")
			}
			return "", c.unsupported(at, "number compared with a "+in+" column", "")
		}
		code = l.text
		if isIntegerToken(code) {
			code = canonicalIntText(code)
		}
		if l.kind == "float" && strings.HasPrefix(in, "int") {
			return "", c.unsupported(at, "fractional literal for an "+in+" column", "")
		}
		if l.kind == "int" && (in == "int16" || in == "int32" || in == "int64") {
			bits := map[string]int{"int16": 16, "int32": 32, "int64": 64}[in]
			if _, err := strconv.ParseInt(code, 10, bits); err != nil {
				return "", c.unsupported(at, "integer literal out of range for "+in, "")
			}
		}
		if l.kind == "float" || strings.HasPrefix(in, "float") {
			// An out-of-range float literal (1e400, or 1e39 for a
			// float32 slot) emits a Go constant that does not
			// compile; refuse it here instead.
			bits := 64
			if in == "float32" {
				bits = 32
			}
			if _, err := strconv.ParseFloat(code, bits); err != nil {
				return "", c.unsupported(at, "float literal out of range", "")
			}
		}
	case "str":
		if goT != "" && (nonStringGo(in) || famIsNonString(fam)) {
			return "", c.unsupported(at, "string literal for a "+in+" column", "write the typed value by hand (time.Date, uuid.MustParse, ...)")
		}
		code = strconv.Quote(l.text)
	case "bool":
		if in != "" && in != "bool" {
			return "", c.unsupported(at, "boolean for a "+in+" column", "")
		}
		code = l.text
	case "null":
		return "", c.unsupported(at, "NULL as a value", "use IS NULL, or qt.None[T]() in an assignment")
	}
	return code, nil
}

// builtinTypes are predeclared Go types: they need no qualifier and no
// import, whatever Options.Pkg says.
var builtinTypes = map[string]bool{
	"string": true, "bool": true, "byte": true, "rune": true, "any": true, "error": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true, "uintptr": true,
	"float32": true, "float64": true, "complex64": true, "complex128": true,
	"map": true, "chan": true, "struct": true, "interface": true, "func": true,
}

// qualImports maps an emitted type qualifier to the import path that
// provides it. qt is this module's own type package. A qualifier absent
// here has no knowable path from the schema alone: emitType refuses
// instead of guessing an import that will not resolve.
var qualImports = map[string]string{
	"time":  "time",
	"uuid":  "uuid", // the standard library's uuid (Go 1.27), as codegen emits
	"netip": "net/netip",
	"json":  "encoding/json",
	"qt":    "github.com/noobmaisfier/qlx/qt",
	"qlx":   "github.com/noobmaisfier/qlx",
}

// emitType renders a Go type taken from a column's GoType for emission:
// bare identifiers are types of the generated package, so they take
// Options.Pkg like table symbols do (c.qual); builtin types stay bare;
// qualified types keep their qualifier and register the import it needs
// (the segment before the first "." of each qualified leaf). Every type
// actually emitted passes through here — qt.Some[...]/qt.None[...]
// operands, CASE type arguments and their NULL-branch operands — so the
// imports registered here cover exactly the types the output names.
func (c *conv) emitType(t string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(t); {
		ch := t[i]
		if ch == '_' || ('a' <= ch && ch <= 'z') || ('A' <= ch && ch <= 'Z') || ch >= 0x80 {
			j := i + 1
			for j < len(t) {
				d := t[j]
				if d == '_' || ('a' <= d && d <= 'z') || ('A' <= d && d <= 'Z') || ('0' <= d && d <= '9') || d >= 0x80 {
					j++
				} else {
					break
				}
			}
			id := t[i:j]
			switch {
			case i > 0 && t[i-1] == '.':
				// The type name of an already-qualified leaf.
				b.WriteString(id)
			case j < len(t) && t[j] == '.':
				// A qualifier: register its import path. An unknown
				// qualifier's path cannot be derived from the schema
				// (model.Settings may live anywhere), so refuse rather
				// than guess an import that will not resolve.
				path, ok := qualImports[id]
				if !ok {
					return "", fmt.Errorf("unknown import path for type qualifier %q in type %s", id, t)
				}
				c.need(path)
				b.WriteString(id)
			case builtinTypes[id]:
				b.WriteString(id)
			default:
				b.WriteString(c.qual(id))
			}
			i = j
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String(), nil
}

func (c *conv) useQt() { c.need("github.com/noobmaisfier/qlx/qt") }

// FromSQL parses SQL text and emits QLX code for it.
func FromSQL(sql string, names []codegen.TableName, o Options) (*Result, error) {
	js, err := ParseToJSON(sql)
	if err != nil {
		return nil, err
	}
	o.SQL = sql
	return Convert(js, names, o)
}
