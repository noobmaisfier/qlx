// Command qlx generates typed query-builder symbols from a PostgreSQL
// schema and keeps them honest.
//
//	qlx init     write qlx.yaml and a migrations directory
//	qlx gen      read the schema, write schema.lock and the Go package
//	qlx check    fail if the Go package or schema.lock is out of date
//	qlx verify   fail if a live database differs from schema.lock
//	qlx doctor   report tools, warnings and unsupported objects
//	qlx watch    regenerate on every change to the migrations or qlx.json
//	qlx prepare  make a server PREPARE every query in a qtest.Dump file
//	qlx sql2go   turn SQL text into QLX code (build with -tags sql2go)
//	qlx regress  translate PostgreSQL's regression statements and track every outcome (-tags sql2go)
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"sort"
	"strings"

	"github.com/noobmaisfier/qlx/internal/catalog"
	"github.com/noobmaisfier/qlx/internal/codegen"
	"github.com/noobmaisfier/qlx/internal/fpkey"
	"github.com/noobmaisfier/qlx/internal/miniyaml"
	"github.com/noobmaisfier/qlx/internal/pgtool"
)

// File is qlx.yaml (or the same keys as qlx.json).
type File struct {
	codegen.Config
	Lock        string `json:"lock"`                   // default schema.lock
	DatabaseURL string `json:"database_url,omitempty"` // read the schema from a live server
	Migrations  string `json:"migrations,omitempty"`   // or build it from *.sql files on a throwaway server
	PGBin       string `json:"pg_bin,omitempty"`       // directory with postgres, initdb, pg_ctl
	// ExcludeSchemas removes schemas from schemas: ["*"]. It has no meaning with a list of names.
	ExcludeSchemas []string `json:"exclude_schemas,omitempty"`
}

var version = "dev"

func cliVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

const cliUsage = "usage: qlx rows|init|gen|watch|check|verify|doctor|prepare|sql2go|regress|version [-config qlx.yaml] [-from-lock]"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func runSubcmd(err error, errw io.Writer) int {
	if err == nil {
		return 0
	}
	var ue usageError
	if errors.As(err, &ue) {
		return 2
	}
	fmt.Fprintln(errw, "qlx:", err)
	return 1
}

func run(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errw, cliUsage)
		return 2
	}
	cmd := args[0]
	switch cmd {
	case "version", "--version", "-version":
		fmt.Fprintf(out, "qlx %s\n", cliVersion())
		return 0
	case "help", "--help", "-help", "-h":
		fmt.Fprintln(out, cliUsage)
		return 0
	}
	if cmd == "vet" { // removed: the analyzer is the only static checker
		fmt.Fprintln(errw, "qlx: `qlx vet` was removed; use the analyzer, which reports every rule:\n"+
			"  go install github.com/noobmaisfier/qlx/analyzer/cmd/qlxvet@latest\n"+
			"  go vet -vettool=$(which qlxvet) ./...")
		return 2 // not 0: a CI step that still calls `qlx vet` must not pass silently
	}
	if cmd == "rows" { // needs no config either
		return runSubcmd(runRows(args[1:], out, errw), errw)
	}
	if cmd == "init" { // runs before a config exists
		return runSubcmd(runInit(args[1:], out, errw), errw)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(errw)
	cfgPath := fs.String("config", "", "config file (default qlx.yaml, qlx.yml or qlx.json)")
	fromLock := fs.Bool("from-lock", false, "use schema.lock instead of reading a database")
	queries := fs.String("queries", "", "prepare: JSON file written by qtest.Dump")
	regDir := fs.String("dir", "", "regress: directory of PostgreSQL regression .sql files")
	regLedger := fs.String("ledger", "", "regress: write the ledger here")
	regCases := fs.String("cases", "", "regress: write a Go file of cases for qtest.RunRegress")
	regBase := fs.String("baseline", "", "regress: fail if a statement this ledger translated no longer does")
	inline := fs.String("e", "", "sql2go: SQL text to convert")
	qName := fs.String("q", "q", "sql2go: name the qlx package is imported as")
	pkgName := fs.String("pkg", "", "sql2go: qualifier of the generated package (empty when dot-imported)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	// An unknown subcommand is reported before any config is loaded:
	// otherwise a typo'd command in a directory without qlx.yaml
	// complains about the missing config instead of the command.
	switch cmd {
	case "gen", "check", "verify", "doctor", "watch", "prepare", "regress", "sql2go":
	default:
		fmt.Fprintf(errw, "qlx: unknown command %q\n", cmd)
		return 2
	}
	if *cfgPath == "" {
		*cfgPath = findConfig(".")
	}
	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(errw, "qlx:", err)
		return 2
	}
	base := filepath.Dir(*cfgPath)
	var runErr error
	switch cmd {
	case "gen":
		runErr = cmdGen(cfg, base, *fromLock, out)
	case "check":
		runErr = cmdCheck(cfg, base, out)
	case "verify":
		runErr = cmdVerify(cfg, base, out)
	case "doctor":
		runErr = cmdDoctor(cfg, base, out)
	case "watch":
		runErr = cmdWatch(cfg, base, *cfgPath, out, errw)
	case "prepare":
		runErr = cmdPrepare(cfg, base, *queries, out)
	case "regress":
		runErr = cmdRegress(cfg, base, *regDir, *regLedger, *regCases, *regBase, *pkgName, out)
	case "sql2go":
		runErr = cmdSQL2Go(cfg, base, *inline, *qName, *pkgName, fs.Args(), os.Stdin, out)
	default:
		fmt.Fprintf(errw, "qlx: unknown command %q\n", cmd)
		return 2
	}
	if runErr != nil {
		fmt.Fprintln(errw, "qlx:", runErr)
		return 1
	}
	return 0
}

// findConfig picks the first of qlx.yaml, qlx.yml and qlx.json that
// exists in dir; with none it names qlx.yaml so the error says what to create.
func findConfig(dir string) string {
	for _, n := range []string{"qlx.yaml", "qlx.yml", "qlx.json"} {
		p := filepath.Join(dir, n)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return filepath.Join(dir, "qlx.yaml")
}

func loadConfig(path string) (File, error) {
	var f File
	data, err := os.ReadFile(path)
	if err != nil {
		return f, fmt.Errorf("reading %s: %w", path, err)
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".yaml" || ext == ".yml" {
		if data, err = miniyaml.ToJSON(data); err != nil {
			return f, fmt.Errorf("%s: %w", path, err)
		}
	}
	if string(bytes.TrimSpace(data)) == "null" {
		return f, fmt.Errorf("%s: config must be a JSON object, not null", path)
	}
	// encoding/json matches keys case-insensitively, so a wrong-case key
	// ("Package", or overrides' "Type") would decode without complaint.
	// Scan the raw JSON once — detecting duplicate keys, which a plain
	// unmarshal loses — then walk the value against File's shape,
	// rejecting unknown or wrong-case keys at any depth.
	raw, err := scanConfigJSON(data)
	if err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	if err := validateConfigJSONKeys(raw, reflect.TypeOf(File{}), "", 0); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // a typo in a key must not be silently ignored
	if err := dec.Decode(&f); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	// Nothing may follow the one config object: a second JSON value or
	// trailing garbage is an error, not silently ignored input.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return f, fmt.Errorf("%s: unexpected data after the config object", path)
		}
		return f, fmt.Errorf("%s: %w", path, err)
	}
	if f.Lock == "" {
		f.Lock = "schema.lock"
	}
	switch f.UUID {
	case "", "std", "bytes":
	default:
		return f, fmt.Errorf(`%s: uuid must be "std" or "bytes", not %q`, path, f.UUID)
	}
	switch f.IDs {
	case "", "int", "string":
	default:
		return f, fmt.Errorf(`%s: ids must be "int" or "string", not %q`, path, f.IDs)
	}
	switch f.Date {
	case "", "qt", "stdlib":
	default:
		return f, fmt.Errorf(`%s: date must be "qt" or "stdlib", not %q`, path, f.Date)
	}
	switch f.Timestamptz {
	case "", "qt", "stdlib":
	default:
		return f, fmt.Errorf(`%s: timestamptz must be "qt" or "stdlib", not %q`, path, f.Timestamptz)
	}
	if f.Nullable != "" && f.Nullable != "null" {
		return f, fmt.Errorf(`%s: nullable must be "null" (qt.Null[T]); pointers cannot tell NULL from not-loaded`, path)
	}
	for _, t := range f.Targets {
		if t < 14 || t > 99 {
			return f, fmt.Errorf("%s: targets lists PostgreSQL majors such as 18 and 19, not %d", path, t)
		}
	}
	for _, e := range f.Extensions {
		if !codegen.KnownExtension(e) {
			return f, fmt.Errorf("%s: unknown extension pack %q (known: %s)", path, e, strings.Join(codegen.ExtensionNames(), ", "))
		}
	}
	if len(f.Schemas) == 0 {
		f.Schemas = []string{"public"}
	}
	if wantsAll(f.Schemas) && len(f.Schemas) != 1 {
		return f, fmt.Errorf(`%s: schemas: "*" means every schema and cannot be combined with other names`, path)
	}
	if len(f.ExcludeSchemas) > 0 && !(len(f.Schemas) == 1 && f.Schemas[0] == catalog.AllSchemas) {
		return f, fmt.Errorf(`%s: exclude_schemas only applies to schemas: ["*"]`, path)
	}
	if f.Package == "" {
		f.Package = "db"
	}
	if f.Out == "" {
		f.Out = f.Package
	}
	return f, nil
}

// configJSONKeys returns the exact JSON names of File's fields, including
// the promoted fields of the embedded codegen.Config.
func configJSONKeys() map[string]bool {
	keys := map[string]bool{}
	for k := range configJSONFieldTypes(reflect.TypeOf(File{})) {
		keys[k] = true
	}
	return keys
}

// maxConfigJSONDepth bounds scanJSONValue and validateConfigJSONKeys
// recursion on hostile or cyclic-shaped config input.
const maxConfigJSONDepth = 100

// configJSONFieldTypes maps a struct's exact JSON field names to their
// types, flattening embedded structs the way configJSONKeys originally
// did (and encoding/json does for the untagged embeds in the config tree).
// An embedded struct with a json tag name is a named field, not flattened;
// a tag of exactly "-" ignores the field, while "-,..." names it "-".
func configJSONFieldTypes(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	if t == nil {
		return fields
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return fields
	}
	onStack := map[reflect.Type]bool{}
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		if onStack[t] {
			return
		}
		onStack[t] = true
		defer delete(onStack, t)
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			rawTag := sf.Tag.Get("json")
			tagName := rawTag
			if j := strings.IndexByte(tagName, ','); j >= 0 {
				tagName = tagName[:j]
			}
			if rawTag == "-" {
				continue
			}
			if sf.Anonymous {
				ft := sf.Type
				for ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct {
					if tagName != "" {
						fields[tagName] = sf.Type
						continue
					}
					walk(ft)
					continue
				}
			}
			if sf.PkgPath != "" { // unexported
				continue
			}
			name := tagName
			if name == "" {
				name = sf.Name
			}
			fields[name] = sf.Type
		}
	}
	walk(t)
	return fields
}

// scanConfigJSON tokenises data into a generic value, rejecting duplicate
// keys in any object (standard unmarshal silently keeps the last). The
// decoder below still performs the authoritative decode, including
// rejecting trailing data.
func scanConfigJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	return scanJSONValue(dec, "", 0)
}

func configKeyPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func scanJSONValue(dec *json.Decoder, path string, depth int) (any, error) {
	if depth > maxConfigJSONDepth {
		return nil, fmt.Errorf("config nested too deeply at %s", path)
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			ktok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := ktok.(string)
			child := configKeyPath(path, key)
			if _, dup := obj[key]; dup {
				return nil, fmt.Errorf("duplicate key %q at %s", key, child)
			}
			val, err := scanJSONValue(dec, child, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = val
		}
		if _, err := dec.Token(); err != nil { // closing '}'
			return nil, err
		}
		return obj, nil
	case '[':
		var arr []any
		for dec.More() {
			val, err := scanJSONValue(dec, fmt.Sprintf("%s[%d]", path, len(arr)), depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		if _, err := dec.Token(); err != nil { // closing ']'
			return nil, err
		}
		return arr, nil
	}
	return nil, fmt.Errorf("unexpected delimiter %q at %s", delim, path)
}

var configUnmarshalerType = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()

// validateConfigJSONKeys rejects unknown or wrong-case keys at any depth,
// walking v (from scanConfigJSON) against t: structs by exact JSON field
// names (embedded fields flattened), maps by element type (keys are user
// data), slices/arrays by element, interfaces not at all. A type with a
// custom UnmarshalJSON is not recursed into — its keys are its own affair.
// A shape mismatch (object where a scalar belongs, say) is left to the
// decoder to report.
func validateConfigJSONKeys(v any, t reflect.Type, path string, depth int) error {
	if depth > maxConfigJSONDepth {
		return fmt.Errorf("config nested too deeply at %s", path)
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if v == nil || t.Implements(configUnmarshalerType) || reflect.PointerTo(t).Implements(configUnmarshalerType) {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		fields := configJSONFieldTypes(t)
		for _, k := range sortedKeys(obj) {
			child := configKeyPath(path, k)
			ft, known := fields[k]
			if !known {
				return fmt.Errorf("unknown field %q at %s", k, child)
			}
			if err := validateConfigJSONKeys(obj[k], ft, child, depth+1); err != nil {
				return err
			}
		}
	case reflect.Map:
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		for _, k := range sortedKeys(obj) {
			if err := validateConfigJSONKeys(obj[k], t.Elem(), configKeyPath(path, k), depth+1); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		arr, ok := v.([]any)
		if !ok {
			return nil
		}
		for i, el := range arr {
			if err := validateConfigJSONKeys(el, t.Elem(), fmt.Sprintf("%s[%d]", path, i), depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// wantsAll reports whether the schemas setting asks for every schema.
func wantsAll(schemas []string) bool { return slices.Contains(schemas, catalog.AllSchemas) }

// schemasFor resolves the schemas setting against a server (see
// catalog.ResolveSchemas). A list of names comes back unchanged.
func schemasFor(f File, c pgtool.Conn) ([]string, error) {
	return catalog.ResolveSchemas(c, f.Schemas, f.ExcludeSchemas)
}

// withLockSchemas gives the generator the schemas the lock was built from,
// when the config says "*": the generated package must list names, and the
// lock is what says which ones there were. It also attaches the package
// resolver rooted at base (the config file's directory) when the File
// does not already carry one, so every Generate/Names call in the
// commands below resolves override and json_types type references
// against the real toolchain; this is the single funnel those calls go
// through, including watch's config reloads.
func withLockSchemas(f File, s *catalog.Schema, base string) File {
	if wantsAll(f.Schemas) {
		f.Schemas = catalog.PublicFirst(s.Schemas)
	}
	if f.ResolvePackage == nil {
		f.ResolvePackage = makeResolver(base)
	}
	return f
}

func rel(base, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

// readSource reads the schema from its configured source.
func readSource(f File, base string) (*catalog.Schema, error) {
	switch {
	case f.DatabaseURL != "":
		conn := pgtool.FromURL(f.DatabaseURL)
		schemas, err := schemasFor(f, conn)
		if err != nil {
			return nil, err
		}
		return catalog.Load(conn, schemas)
	case f.Migrations != "":
		srv, err := pgtool.StartEphemeral(f.PGBin)
		if err != nil {
			return nil, fmt.Errorf("starting a throwaway server for the migrations: %w", err)
		}
		defer srv.Close()
		if err := srv.Conn().ApplySQLDir(rel(base, f.Migrations)); err != nil {
			return nil, fmt.Errorf("applying migrations: %w", err)
		}
		schemas, err := schemasFor(f, srv.Conn())
		if err != nil {
			return nil, err
		}
		return catalog.Load(srv.Conn(), schemas)
	}
	return nil, errors.New(`no schema source: set "database_url" or "migrations" in qlx.json, or use -from-lock`)
}

func readLock(f File, base string) (*catalog.Schema, []byte, error) {
	data, err := os.ReadFile(rel(base, f.Lock))
	if err != nil {
		return nil, nil, err
	}
	s, err := catalog.ParseLock(data)
	return s, data, err
}

func cmdGen(f File, base string, fromLock bool, out io.Writer) error {
	var s *catalog.Schema
	var lock []byte
	if fromLock {
		var err error
		if s, _, err = readLock(f, base); err != nil {
			return err
		}
	} else {
		raw, err := readSource(f, base)
		if err != nil {
			return err
		}
		sealedLock, sealed, err := catalog.Seal(raw)
		if err != nil {
			return err
		}
		// The lock is written last, as the commit marker: a failed
		// generation must not advance it past the package on disk.
		lock = sealedLock
		s = sealed
	}
	res, err := codegen.Generate(s, withLockSchemas(f, s, base).Config)
	if err != nil {
		return err
	}
	// Concurrent gen runs are unsupported: everything here assumes a
	// single writer, and two writers would race on the same .tmp files
	// and the rollback snapshot. Run one gen at a time per config.
	dir := rel(base, f.Out)
	// Snapshot before MkdirAll: a snapshot error returns with nothing
	// created, and rollback is defined before anything is written.
	snapshot, err := snapshotGenerated(dir)
	if err != nil {
		return err
	}
	lockTmp := rel(base, f.Lock) + ".tmp"
	lockWriteAttempted := false
	rollback := func(err error) error {
		if lockWriteAttempted {
			_ = os.Remove(lockTmp) // best effort: a failed lock rename leaves it
		}
		if rerr := restoreGenerated(dir, snapshot); rerr != nil {
			return fmt.Errorf("%w (rollback failed: %v)", err, rerr)
		}
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return rollback(err)
	}
	for name, src := range res.Files {
		if err := writeIfChanged(filepath.Join(dir, name), src); err != nil {
			return rollback(err)
		}
	}
	removed, err := removeStale(dir, res.Files)
	if err != nil {
		return rollback(err)
	}
	if lock != nil {
		lockWriteAttempted = true
		if err := writeIfChanged(rel(base, f.Lock), lock); err != nil {
			return rollback(err)
		}
	}
	fmt.Fprintf(out, "qlx: %d files in %s (schema %s)\n", len(res.Files), dir, s.Hash[:12])
	for _, r := range removed {
		fmt.Fprintf(out, "  removed %s\n", r)
	}
	report(out, res)
	return nil
}

type genFileSnap struct {
	data []byte
	perm os.FileMode // recorded perm bits, restored after a rollback rewrite
}

// genSnapshot is the pre-gen state of the output dir: dirExisted plus every
// *.go and *.go.tmp file in it (content and perm bits, so foreign .tmp
// files this run did not create survive a rollback untouched).
type genSnapshot struct {
	files      map[string]genFileSnap
	dirExisted bool
}

// snapshotGenerated records the *.go and *.go.tmp files of dir (taken
// before MkdirAll; whether dir existed is derived here by stat), so a
// failed cmdGen can restore the package's previous contents and permissions.
func snapshotGenerated(dir string) (*genSnapshot, error) {
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return &genSnapshot{files: map[string]genFileSnap{}}, nil
		}
		return nil, err
	}
	snap := &genSnapshot{files: map[string]genFileSnap{}, dirExisted: true}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if e.IsDir() || (!strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), ".go.tmp")) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		snap.files[e.Name()] = genFileSnap{data: data, perm: info.Mode().Perm()}
	}
	return snap, nil
}

// restoreGenerated puts dir back to the snapshot taken by
// snapshotGenerated: files the failed run created (including its *.go.tmp
// files, which by definition are not in the snapshot) are removed, files
// it changed or removed are rewritten with their recorded perm bits, and
// pre-existing *.go.tmp files are kept, restored if overwritten. The dir
// is recreated first, so a dir deleted mid-run does not abort rollback.
func restoreGenerated(dir string, snap *genSnapshot) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".go.tmp") {
			continue
		}
		if _, ok := snap.files[name]; !ok {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return err
			}
		}
	}
	for name, fs := range snap.files {
		path := filepath.Join(dir, name)
		if err := writeIfChanged(path, fs.data); err != nil {
			return err
		}
		// writeIfChanged creates 0644; put the recorded perm bits back.
		if err := os.Chmod(path, fs.perm); err != nil {
			return err
		}
	}
	if !snap.dirExisted {
		_ = os.Remove(dir) // best effort: only succeeds when empty again
	}
	return nil
}

func report(out io.Writer, res *codegen.Result) {
	for _, w := range res.Warnings {
		fmt.Fprintln(out, "  warning:", w)
	}
	for _, s := range res.Skipped {
		fmt.Fprintln(out, "  no wrapper:", s)
	}
}

const genMarker = "// Code generated by qlx; DO NOT EDIT."

// removeStale deletes generated files whose table or type no longer exists.
// Files without the marker are never touched.
func removeStale(dir string, keep map[string][]byte) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		if _, ok := keep[e.Name()]; ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return gone, err
		}
		if bytes.HasPrefix(data, []byte(genMarker)) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return gone, err
			}
			gone = append(gone, e.Name())
		}
	}
	sort.Strings(gone)
	return gone, nil
}

func writeIfChanged(path string, data []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path) // atomic: a crash never leaves half a file
}

func schemaDriftSummary(lock, live *catalog.Schema) []string {
	have := make(map[string]catalog.Table, len(live.Tables))
	for _, t := range live.Tables {
		have[fpkey.Key(t.Schema, t.Name)] = t
	}
	locked := make(map[string]bool, len(lock.Tables))
	var out []string
	for _, t := range lock.Tables {
		k := fpkey.Key(t.Schema, t.Name)
		locked[k] = true
		liveTbl, ok := have[k]
		if !ok {
			out = append(out, k+": missing from the schema source")
			continue
		}
		if liveTbl.Fingerprint != t.Fingerprint {
			if details := catalog.TableDrift(t, liveTbl); len(details) > 0 {
				out = append(out, k+": changed ("+strings.Join(details, "; ")+")")
			} else {
				out = append(out, k+": changed")
			}
		}
	}
	for _, t := range live.Tables {
		if k := fpkey.Key(t.Schema, t.Name); !locked[k] {
			out = append(out, k+": not in schema.lock")
		}
	}
	out = append(out, catalog.EnumDrift(lock, live)...)
	out = append(out, catalog.FuncDrift(lock, live)...)
	sort.Strings(out)
	return out
}

// cmdCheck regenerates from schema.lock in memory and compares bytes with the
// files on disk. When a schema source is configured it also checks that the
// lock still matches it.
func cmdCheck(f File, base string, out io.Writer) error {
	s, lockBytes, err := readLock(f, base)
	if err != nil {
		return err
	}
	res, err := codegen.Generate(s, withLockSchemas(f, s, base).Config)
	if err != nil {
		return err
	}
	var drift []string
	dir := rel(base, f.Out)
	for name, want := range res.Files {
		got, err := os.ReadFile(filepath.Join(dir, name))
		switch {
		case err != nil:
			drift = append(drift, name+": missing")
		case !bytes.Equal(got, want):
			drift = append(drift, name+": differs from what the lock generates")
		}
	}
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if _, ok := res.Files[e.Name()]; ok || e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil && bytes.HasPrefix(data, []byte(genMarker)) {
				drift = append(drift, e.Name()+": stale generated file")
			}
		}
	}
	if f.DatabaseURL != "" || f.Migrations != "" {
		raw, err := readSource(f, base)
		if err != nil {
			return err
		}
		lock, _, err := catalog.Seal(raw)
		if err != nil {
			return err
		}
		if !bytes.Equal(lock, lockBytes) {
			if details := schemaDriftSummary(s, raw); len(details) > 0 {
				drift = append(drift, f.Lock+": schema source has changed ("+strings.Join(details, "; ")+")")
			} else {
				drift = append(drift, f.Lock+": server OIDs, column numbers, or server version changed while the logical schema is unchanged (`qlx verify` passes); run `qlx gen` to refresh "+f.Lock)
			}
		}
	}
	sort.Strings(drift)
	if len(drift) > 0 {
		return fmt.Errorf("generated code is out of date; run `qlx gen`:\n  %s", strings.Join(drift, "\n  "))
	}
	fmt.Fprintln(out, "qlx: up to date")
	return nil
}

// checkFingerprintVersion refuses a lock whose fingerprints were not
// computed with the current FingerprintSQL: any older format (v1
// pre-versioning, v2 before enum labels, v3 before the full type graph,
// collations, view-inferred facts and the remaining constraint fields, v4
// before composite attributes, INCLUDE columns and the PostgreSQL <18
// conperiod alignment), an invalid negative version, or a
// version newer than this binary. Comparing such a lock against a live
// current-version schema would report every table as changed, which is
// noise, not drift — so verify fails fast, before any database work.
// Versions 0 (never produced by ParseLock, which marks a field-less lock 1)
// and the current version proceed.
func checkFingerprintVersion(s *catalog.Schema) error {
	switch {
	case s.FingerprintVersion > 0 && s.FingerprintVersion < catalog.FingerprintVersionCurrent:
		return fmt.Errorf("schema.lock uses fingerprint format v%d; regenerate with `qlx gen` against your database or migrations to upgrade it to v%d (verify cannot compare across formats)", s.FingerprintVersion, catalog.FingerprintVersionCurrent)
	case s.FingerprintVersion < 0:
		return fmt.Errorf("schema.lock fingerprint format v%d is invalid; regenerate with `qlx gen` against your database or migrations to upgrade it to v%d (verify cannot compare across formats)", s.FingerprintVersion, catalog.FingerprintVersionCurrent)
	case s.FingerprintVersion > catalog.FingerprintVersionCurrent:
		return fmt.Errorf("schema.lock fingerprint format v%d is newer than this verify; upgrade qlx (verify cannot compare across formats)", s.FingerprintVersion)
	}
	return nil
}

// cmdVerify compares a live database to schema.lock using the same
// fingerprint query the generated package embeds.
func cmdVerify(f File, base string, out io.Writer) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		url = f.DatabaseURL
	}
	if url == "" {
		return errors.New("verify needs DATABASE_URL or database_url in qlx.json")
	}
	s, _, err := readLock(f, base)
	if err != nil {
		return err
	}
	if err := checkFingerprintVersion(s); err != nil {
		return err
	}
	conn := pgtool.FromURL(url)
	schemas, err := schemasFor(f, conn)
	if err != nil {
		return err
	}
	live, err := catalog.Load(conn, schemas)
	if err != nil {
		return err
	}
	have := map[string]catalog.Table{}
	for _, t := range live.Tables {
		have[fpkey.Key(t.Schema, t.Name)] = t
	}
	locked := map[string]bool{}
	var bad []string
	for _, t := range s.Tables {
		k := fpkey.Key(t.Schema, t.Name)
		locked[k] = true
		switch liveTbl, ok := have[k]; {
		case !ok:
			bad = append(bad, k+": missing from the database")
		case liveTbl.Fingerprint != t.Fingerprint:
			if details := catalog.TableDrift(t, liveTbl); len(details) > 0 {
				bad = append(bad, k+": changed ("+strings.Join(details, "; ")+")")
			} else {
				bad = append(bad, k+": changed")
			}
		}
	}
	// The comparison is symmetric: a relation or enum that exists in the
	// database but not in the lock is drift too, not silently ignored.
	for _, t := range live.Tables {
		if k := fpkey.Key(t.Schema, t.Name); !locked[k] {
			bad = append(bad, k+": not in schema.lock")
		}
	}
	// Enums reachable only from function signatures move no table
	// fingerprint; compare their labels directly.
	bad = append(bad, catalog.EnumDrift(s, live)...)
	// Functions move no table fingerprint either; compare their
	// identities and generated-relevant signature facts directly.
	bad = append(bad, catalog.FuncDrift(s, live)...)
	// Reverse presence for enums cannot rely on the loaded live schema:
	// Load only reaches types used by a relation or a function signature,
	// so an orphan enum in a requested schema (used by nothing) is absent
	// from it. List every enum in those schemas directly and report the
	// ones the lock does not know.
	lockEnums := enumNames(s)
	dbEnums, err := catalog.SchemaEnumNames(conn, schemas)
	if err != nil {
		return err
	}
	for name := range dbEnums {
		if !lockEnums[name] {
			bad = append(bad, name+": not in schema.lock")
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		return fmt.Errorf("database differs from %s:\n  %s", f.Lock, strings.Join(bad, "\n  "))
	}
	fmt.Fprintf(out, "qlx: database matches %s (%d tables)\n", f.Lock, len(s.Tables))
	return nil
}

// enumNames keys a schema's enums by their schema-qualified name (the same
// fpkey encoding as tables). An enum whose OID is not in the types list has no
// name to report and is skipped.
func enumNames(s *catalog.Schema) map[string]bool {
	names := make(map[uint32]string, len(s.Types))
	for _, t := range s.Types {
		names[t.OID] = fpkey.Key(t.Schema, t.Name)
	}
	out := make(map[string]bool, len(s.Enums)+len(s.Types))
	// An empty enum has no pg_enum rows, so it never reaches Enums (which
	// loadSQL builds by grouping pg_enum): its type entry is the only
	// evidence, and the live side lists it through pg_type. Union the
	// enum types in so a used empty enum is not reported missing here.
	for _, t := range s.Types {
		if t.Kind == "e" {
			out[fpkey.Key(t.Schema, t.Name)] = true
		}
	}
	for _, e := range s.Enums {
		if n, ok := names[e.TypeOID]; ok {
			out[n] = true
		}
	}
	return out
}

func cmdDoctor(f File, base string, out io.Writer) error {
	ok := true
	say := func(good bool, format string, a ...any) {
		mark := "ok  "
		if !good {
			mark, ok = "FAIL", false
		}
		fmt.Fprintf(out, "%s %s\n", mark, fmt.Sprintf(format, a...))
	}
	if _, err := os.Stat(rel(base, f.Lock)); err != nil {
		say(false, "%s not found (run `qlx gen`)", f.Lock)
	} else if s, _, err := readLock(f, base); err != nil {
		say(false, "%v", err)
	} else {
		say(true, "%s valid: PostgreSQL %d, %d tables, %d enums, %d functions", f.Lock, s.Major(), len(s.Tables), len(s.Enums), len(s.Funcs))
		if res, err := codegen.Generate(s, withLockSchemas(f, s, base).Config); err != nil {
			say(false, "generation: %v", err)
		} else {
			report(out, res)
		}
	}
	switch {
	case f.DatabaseURL != "":
		if _, err := pgtool.FromURL(f.DatabaseURL).Query("SELECT 1"); err != nil {
			say(false, "database_url: %v", err)
		} else {
			say(true, "database_url reachable")
		}
	case f.Migrations != "":
		if f.PGBin != "" {
			if _, err := os.Stat(filepath.Join(f.PGBin, "postgres")); err != nil {
				say(false, "pg_bin %s: %v", f.PGBin, err)
			} else {
				say(true, "server binaries in %s", f.PGBin)
			}
		} else if bin, err := pgtool.FindBin(); err != nil {
			say(false, "migrations need PostgreSQL server binaries: %v", err)
		} else {
			say(true, "server binaries in %s", bin)
		}
	default:
		say(true, "no schema source configured; only -from-lock works")
	}
	if !ok {
		return errors.New("doctor found problems")
	}
	return nil
}
