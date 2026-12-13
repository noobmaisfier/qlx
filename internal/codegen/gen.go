// Package codegen turns a catalog.Schema into Go source: one typed symbol per
// table, enum, function and procedure. Output is deterministic (same lock,
// same bytes), which is what makes `qlx check` a byte comparison.
package codegen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path"
	"sort"
	"strings"

	"github.com/noobmaisfier/qlx/internal/fpkey"

	"github.com/noobmaisfier/qlx/internal/catalog"
)

// Config drives generation. It is the content of qlx.json.
type Config struct {
	Package   string    `json:"package"`
	Schemas   []string  `json:"schemas"`
	Out       string    `json:"out"`
	Exclude   []string  `json:"exclude,omitempty"` // "schema.table" or "table"
	Overrides Overrides `json:"overrides,omitempty"`
	// UUID chooses the Go type of uuid columns: "std" (default) is the
	// standard library's uuid.UUID (Go 1.27); "bytes" is [16]byte, for code
	// that must still build on an older toolchain.
	UUID string `json:"uuid,omitempty"`
	// JSONTypes sets the document type of a json or jsonb column: the key is
	// "table.column" (or "schema.table.column"), the value a Go type such as
	// "example.com/app/model.Settings". The column becomes qt.JSONB[Settings]
	// and reads and writes that type directly. Columns not listed stay
	// qt.JSONB[json.RawMessage].
	JSONTypes map[string]string `json:"json_types,omitempty"`
	// IDs chooses how integer keys appear in Go: "int" (default) keeps the
	// column's integer type; "string" types every single-column integer
	// primary key, and every foreign key that points at one, as the table's
	// qt.ID, whose text form is an opaque 11-character string (see qt.ID).
	// The database columns do not change.
	IDs string `json:"ids,omitempty"`
	// Date chooses the Go type of date columns: "qt" (default) is qt.Date, a
	// calendar date with no time zone; "stdlib" is time.Time at midnight UTC.
	Date string `json:"date,omitempty"`
	// Timestamptz chooses the Go type of timestamptz columns: "qt"
	// (default) is qt.Timestamptz, which can hold 'infinity' and '-infinity';
	// "stdlib" is time.Time, which cannot hold 'infinity' (reading such a row
	// fails).
	Timestamptz string `json:"timestamptz,omitempty"`
	// ArrayNulls types the elements of every array column as qt.Null[T], so a
	// NULL element can be read. PostgreSQL never says whether an array may hold
	// NULLs, so the default ([]T) fails, on the row that holds one, when it
	// does. Costs a wrapper per element.
	ArrayNulls bool `json:"array_nulls,omitempty"`
	// Targets lists the PostgreSQL majors the generated code must run on
	// (default 18 and 19). It is written into the generated package, where
	// the runtime and the analyzer read it: a construct newer than the oldest
	// target is rejected at build time.
	Targets []int `json:"targets,omitempty"`
	// Extensions names the extension packs to generate typed support for.
	Extensions []string `json:"extensions,omitempty"`
	// NotNull lists view and materialized-view columns that never hold NULL:
	// "view.column" or "schema.view.column". PostgreSQL does not record
	// nullability for a view; the catalog loader proves the simple cases from
	// the view's stored query (see catalog.applyViewNullability), and a column
	// it cannot prove is qt.Null[T]. A listed column is typed like a NOT NULL
	// table column; the claim is the caller's, and a NULL in it fails the scan
	// with an error instead of being read silently. An entry that names no view
	// column, or a column of a table, is an error.
	NotNull []string `json:"not_null,omitempty"`
	// Nullable is the Go representation of nullable columns: "null" (the
	// default, qt.Null[T]). Pointer mode is not offered: a *T cannot tell
	// "NULL" from "not loaded", which is what Null[T] exists to prevent.
	Nullable string `json:"nullable,omitempty"`
	// ResolvePackage, when set, resolves an import path quoted in an
	// override or json_types type reference to its actual package name
	// and the set of type names it declares. It is the caller's (the
	// qlx command's) way to let the generator ask the real toolchain
	// instead of guessing the package/type split from the string; see
	// cmd/qlx's resolver for a `go list`-based implementation. Nil
	// keeps the historical heuristic. It is never serialized.
	//
	// Config is not used as a map key or compared anywhere (it already
	// holds slices and maps), so a func field does not change its
	// comparability.
	ResolvePackage func(importPath string) (pkgName string, typeNames map[string]bool, ok bool) `json:"-"`
}

// Result is the generated files plus anything the user should know about.
type Result struct {
	Files    map[string][]byte
	Warnings []string
	Skipped  []string // functions that have no typed wrapper, with the reason
}

type file struct {
	imports map[string]bool
	// quals maps an import path to the package qualifier actually emitted
	// for it (from a resolver, when one supplied it), so two paths whose
	// packages share a name are caught in render instead of producing a
	// file that cannot compile.
	quals map[string]string
	body  bytes.Buffer
}

func newFile() *file { return &file{imports: map[string]bool{}, quals: map[string]string{}} }

func (f *file) p(format string, a ...any) { fmt.Fprintf(&f.body, format, a...) }
func (f *file) use(paths ...string) {
	for _, p := range paths {
		f.imports[p] = true
	}
}

// useType is use for a resolved Go type: it also records the qualifier the
// type's expression really uses for each of its imports.
func (f *file) useType(g goType) {
	f.use(g.imports...)
	for p, q := range g.quals {
		if q != "" {
			f.quals[p] = q
		}
	}
}

// importQualifier derives the package qualifier an import path is referred
// to by, the way the type resolver's heuristic does: the last path segment,
// or the segment before a trailing version segment ("uuid/v2" -> "uuid"),
// with any ".vN" suffix dropped ("yaml.v3" -> "yaml"). It is the fallback
// for paths no resolver named, and the key collision detection groups by.
func importQualifier(p string) string {
	seg := p
	prev := ""
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		seg = p[i+1:]
		if j := strings.LastIndexByte(p[:i], '/'); j >= 0 {
			prev = p[j+1 : i]
		} else {
			prev = p[:i]
		}
	}
	if isVersionSuffix(seg) && prev != "" {
		seg = prev
	}
	if i := strings.LastIndexByte(seg, '.'); i > 0 && isVersionSuffix(seg[i+1:]) {
		seg = seg[:i]
	}
	return seg
}

// commentName sanitizes a raw database name for interpolation into a //
// comment: a CR or LF in the name (a quoted identifier may hold one) would
// end the comment and turn the rest of the name into broken declarations
// or, worse, into code. Each CR/LF becomes a space; the name is only ever
// prose here, the real name travels in %q literals.
func commentName(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		return r
	}, s)
}

// usesPackage reports whether the generated body refers to the package by
// its name (a selector such as qt.Null). When the body does not parse the
// answer is yes, so the real error comes from formatting.
func usesPackage(body []byte, name string) bool {
	fs := token.NewFileSet()
	af, err := parser.ParseFile(fs, "", append([]byte("package p\n"), body...), 0)
	if err != nil {
		return true
	}
	used := false
	ast.Inspect(af, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == name && id.Obj == nil {
				used = true
			}
		}
		return !used
	})
	return used
}

func (f *file) render(name string, cfg Config, s *catalog.Schema) ([]byte, error) {
	var out bytes.Buffer
	out.WriteString("// Code generated by qlx; DO NOT EDIT.\n")
	fmt.Fprintf(&out, "// Source: schema.lock %s (PostgreSQL %d)\n\n", s.Hash, s.Major())
	fmt.Fprintf(&out, "package %s\n\n", cfg.Package)
	f.use("github.com/noobmaisfier/qlx")
	for _, p := range []string{"github.com/noobmaisfier/qlx", "github.com/noobmaisfier/qlx/qt", "encoding/json"} {
		if !usesPackage(f.body.Bytes(), path.Base(p)) {
			delete(f.imports, p) // a table with no settable column never touches qt
		}
	}
	var paths []string
	for p := range f.imports {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	// Two distinct paths whose packages share a name cannot both be
	// imported unaliased in one file: the result parses but never compiles,
	// so refuse it here with both paths named (as claimTable refuses two
	// tables that would share a Go name).
	byQual := map[string]string{}
	for _, p := range paths {
		q := f.quals[p]
		if q == "" {
			q = importQualifier(p)
		}
		if prev, dup := byQual[q]; dup {
			return nil, fmt.Errorf("generated file %s: imports %q and %q both provide package %q, which Go cannot tell apart; give one of the types a different package or rename one package", name, prev, p, q)
		}
		byQual[q] = p
	}
	out.WriteString("import (\n")
	for _, p := range paths {
		fmt.Fprintf(&out, "\t%q\n", p)
	}
	out.WriteString(")\n\n")
	out.Write(f.body.Bytes())
	src, err := format.Source(out.Bytes())
	if err != nil {
		return out.Bytes(), fmt.Errorf("generated code in %s does not parse: %w", name, err)
	}
	return src, nil
}

// checkFingerprintVersion is the fingerprint format gate shared by Generate
// and Names. Any version older than the current one is a lock whose
// fingerprints came from older SQL (v1 is a pre-versioning lock, marked 1 by
// ParseLock; v2 predates enum labels in the hash; v3 predates the full type
// graph, collations and view facts; v4 predates composite attributes,
// INCLUDE columns and the PostgreSQL <18 conperiod alignment), so generating
// with the current FingerprintSQL would emit a Spec that can never verify. Refuse it
// and force a clean live regeneration to the current format
// (already-generated binaries are unaffected: their Spec carries its own SQL
// and hashes baked in). A negative version is likewise refused as invalid,
// and a version newer than this generator cannot be interpreted. Version 0
// is a hand-built schema (tests), and the current version, proceed with the
// current SQL.
func checkFingerprintVersion(s *catalog.Schema) error {
	if s.FingerprintVersion < 0 {
		return fmt.Errorf("schema.lock fingerprint format v%d is invalid; regenerate against the live database or migrations with `qlx gen` (run without -from-lock) to upgrade it to v%d", s.FingerprintVersion, catalog.FingerprintVersionCurrent)
	}
	if s.FingerprintVersion != 0 && s.FingerprintVersion < catalog.FingerprintVersionCurrent {
		return fmt.Errorf("schema.lock uses fingerprint format v%d; regenerate against the live database or migrations with `qlx gen` (run without -from-lock) to upgrade it to v%d", s.FingerprintVersion, catalog.FingerprintVersionCurrent)
	}
	if s.FingerprintVersion > catalog.FingerprintVersionCurrent {
		return fmt.Errorf("schema.lock fingerprint format v%d is newer than this generator; upgrade qlx", s.FingerprintVersion)
	}
	return nil
}

// uniqueSchemas removes duplicate schema names. ["public", "public"] must
// generate exactly like ["public"]: a duplicate is not a second schema, so it
// must not switch naming to the multi-schema layout or repeat in Spec.
func uniqueSchemas(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// Generate produces the Go package for a schema.
func Generate(s *catalog.Schema, cfg Config) (*Result, error) {
	if cfg.Package == "" {
		return nil, fmt.Errorf("config: package is required")
	}
	cfg.Schemas = uniqueSchemas(cfg.Schemas)
	if err := checkFingerprintVersion(s); err != nil {
		return nil, err
	}
	if err := checkConfigNames(s, cfg); err != nil {
		return nil, err
	}
	if err := checkNotNull(s, cfg.NotNull, cfg.Exclude); err != nil {
		return nil, err
	}
	res := &Result{Files: map[string][]byte{}}
	m := newMapper(s, cfg, func(w string) { res.Warnings = append(res.Warnings, w) })
	nm := newNamer(cfg)
	exclude := m.exclude

	// Enums first: columns refer to their Go names.
	ef := newFile()
	ef.use("github.com/noobmaisfier/qlx")
	enums, enumConsts := reserveEnums(s, m, nm)
	for _, t := range enums {
		emitEnum(ef, m.enumNames[t.OID], enumConsts[t.OID], t, s)
	}
	if len(enums) > 0 {
		src, err := ef.render("enums.go", cfg, s)
		if err != nil {
			return res, err
		}
		res.Files["enums.go"] = src
	}

	multiSchema := len(cfg.Schemas) > 1
	var gens []*tableGen
	byKey := map[string]*tableGen{}
	for _, t := range s.Tables {
		if exclude[t.Schema+"."+t.Name] || exclude[t.Name] {
			continue
		}
		g := newTableGen(m, nm, t, multiSchema, cfg.JSONTypes)
		g.all = byKey
		byKey[fpkey.Key(t.Schema, t.Name)] = g
		gens = append(gens, g)
	}
	if nm.err != nil {
		return res, nm.err
	}
	for _, g := range gens {
		t := g.t
		f := newFile()
		g.emit(f, nm)
		if nm.err != nil {
			return res, nm.err
		}
		fn := strings.ToLower(t.Name)
		if multiSchema {
			fn = strings.ToLower(t.Schema) + "_" + fn
		}
		fileName := uniqueFile(sanitizeFile(fn), res.Files) + ".go"
		src, err := f.render(fileName, cfg, s)
		if err != nil {
			return res, err
		}
		res.Files[fileName] = src
	}

	ff := newFile()
	emitFuncs(ff, m, nm, s, res)
	if ff.body.Len() > 0 {
		src, err := ff.render("functions.go", cfg, s)
		if err != nil {
			return res, err
		}
		res.Files["functions.go"] = src
	}

	rf := newFile()
	emitSpec(rf, s, cfg)
	src, err := rf.render("register.go", cfg, s)
	if err != nil {
		return res, err
	}
	res.Files["register.go"] = src
	sort.Strings(res.Warnings)
	sort.Strings(res.Skipped)
	return res, nil
}

// uniqueFile makes a table's file name usable and unique: Go ignores files
// that start with "_" or ".", and two tables whose names differ only in
// characters sanitizeFile replaces ("a b", "a-b") would otherwise overwrite
// each other's file and silently lose a table.
func uniqueFile(base string, taken map[string][]byte) string {
	if base == "" || base[0] == '_' {
		base = "t" + base
	}
	name := base
	for i := 2; ; i++ {
		if _, dup := taken[name+".go"]; !dup && name != "enums" && name != "functions" && name != "register" {
			return name
		}
		name = base + "_" + itoa(i)
	}
}

func sanitizeFile(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			b[i] = '_'
		}
	}
	out := string(b)
	// _test and platform suffixes would change how Go treats the file: Go
	// only includes a file ending _<GOOS>.go, _<GOARCH>.go,
	// _<GOOS>_<GOARCH>.go (each optionally followed by _test) on a matching
	// platform, so any such suffix is rewritten. Longest first, so that
	// _windows_arm matches before _arm or _windows.
	for _, suf := range platformSuffixes {
		if strings.HasSuffix(out, suf) {
			out += "_t"
			break
		}
	}
	return out
}

// GOOS and GOARCH values of `go tool dist list` for the Go versions this
// generator targets. Hardcoded: the suffix check must not depend on the
// toolchain that happens to run the generator.
var goosList = []string{
	"aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios",
	"js", "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows",
}

var goarchList = []string{
	"386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le",
	"mipsle", "ppc64", "ppc64le", "riscv64", "s390x", "wasm",
}

// platformSuffixes is every filename suffix Go treats specially:
// _<GOOS>_<GOARCH>, _<GOOS>, _<GOARCH>, plus each with _test, and _test
// itself. Sorted longest first so GOOS_GOARCH wins over either half.
var platformSuffixes = buildPlatformSuffixes()

func buildPlatformSuffixes() []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, goos := range goosList {
		for _, arch := range goarchList {
			add("_" + goos + "_" + arch)
		}
	}
	for _, goos := range goosList {
		add("_" + goos)
	}
	for _, arch := range goarchList {
		add("_" + arch)
	}
	add("_test")
	// The _test variants of all of the above (the latter was already
	// rewritten before this list existed).
	base := append([]string{}, out...)
	for _, s := range base {
		if s != "_test" {
			add(s + "_test")
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func emitEnum(f *file, goName string, names []string, t catalog.Type, s *catalog.Schema) {
	en, _ := s.EnumByOID(t.OID)
	f.p("// %s is the PostgreSQL enum %s.%s.\ntype %s string\n\n", goName, commentName(t.Schema), commentName(t.Name), goName)
	f.p("const (\n")
	for i, l := range en.Labels {
		f.p("\t%s %s = %q\n", names[i], goName, l)
	}
	f.p(")\n\n")
	f.p("// %sValues lists every label in sort order.\nvar %sValues = []%s{%s}\n\n", goName, goName, goName, strings.Join(names, ", "))
	if len(names) == 0 { // PostgreSQL allows ENUM (): no label is valid, and "case :" would not parse
		f.p("// Valid reports whether v is a label of the enum.\nfunc (%s) Valid() bool { return false }\n\n", goName)
	} else {
		f.p("// Valid reports whether v is a label of the enum.\nfunc (v %s) Valid() bool {\n\tswitch v {\n\tcase %s:\n\t\treturn true\n\t}\n\treturn false\n}\n\n", goName, strings.Join(names, ", "))
	}
	f.p("// %sType is the type symbol, for casts.\nvar %sType = qlx.NewPgType[%s](%q, %q)\n\n", goName, goName, goName, t.Schema, t.Name)
}

func emitSpec(f *file, s *catalog.Schema, cfg Config) {
	f.p("// ABI ties this package to the runtime it was generated for: a runtime\n// without this constant does not compile against this code.\nconst _ = qlx.ABI1\n\n")
	f.p("// Spec describes the database this package was generated from.\nvar Spec = qlx.SchemaSpec{\n")
	f.p("\tSchemas: []string{")
	for i, sc := range cfg.Schemas {
		if i > 0 {
			f.p(", ")
		}
		f.p("%q", sc)
	}
	f.p("},\n\tTargets: []int{")
	targets := cfg.Targets
	if len(targets) == 0 {
		targets = []int{18, 19}
	}
	for i, t := range targets {
		if i > 0 {
			f.p(", ")
		}
		f.p("%d", t)
	}
	f.p("},\n\tHash: %q,\n\tFingerprints: map[string]string{\n", s.Hash)
	for _, t := range s.Tables {
		f.p("\t\t%q: %q,\n", catalog.FingerprintKey(t.Schema, t.Name), t.Fingerprint)
	}
	f.p("\t},\n\tFingerprintSQL: %q,\n}\n", catalog.FingerprintSQL)
}
