package main

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noobmaisfier/qlx/internal/catalog"
	"github.com/noobmaisfier/qlx/internal/pgtool"
)

// checkFingerprintVersion: an older-format lock (v1 legacy, v2 before enum
// labels, v3 before the full type graph, v4 before composite attributes,
// INCLUDE columns and the conperiod alignment; and invalid/too-new
// versions) is refused with a regenerate message; v0 and the current
// version proceed. No database is involved.
func TestCheckFingerprintVersion(t *testing.T) {
	for _, v := range []int{0, catalog.FingerprintVersionCurrent} {
		if err := checkFingerprintVersion(&catalog.Schema{FingerprintVersion: v}); err != nil {
			t.Errorf("version %d: %v, want nil", v, err)
		}
	}
	cases := []struct {
		v    int
		want string
	}{
		{1, "schema.lock uses fingerprint format v1; regenerate with `qlx gen` against your database or migrations to upgrade it to v6 (verify cannot compare across formats)"},
		{2, "schema.lock uses fingerprint format v2; regenerate with `qlx gen` against your database or migrations to upgrade it to v6 (verify cannot compare across formats)"},
		{3, "schema.lock uses fingerprint format v3; regenerate with `qlx gen` against your database or migrations to upgrade it to v6 (verify cannot compare across formats)"},
		{4, "schema.lock uses fingerprint format v4; regenerate with `qlx gen` against your database or migrations to upgrade it to v6 (verify cannot compare across formats)"},
		{5, "schema.lock uses fingerprint format v5; regenerate with `qlx gen` against your database or migrations to upgrade it to v6 (verify cannot compare across formats)"},
		{7, "v7 is newer than this verify"},
		{-1, "v-1 is invalid"},
	}
	for _, tc := range cases {
		err := checkFingerprintVersion(&catalog.Schema{FingerprintVersion: tc.v})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("version %d: error = %v, want containing %q", tc.v, err, tc.want)
		}
	}
}

// cmdVerify on a legacy v1 lock must fail with the format message before
// any database work — not report every table as changed. The lock is a
// hand-built v0 schema marshaled by Lock() (no fingerprint_version field),
// which ParseLock marks v1; the database URL is deliberately unreachable,
// so reaching it would produce a connection error instead.
func TestVerifyRefusesV1LockWithoutDB(t *testing.T) {
	dir := t.TempDir()
	legacy := &catalog.Schema{
		Version: 180000,
		Schemas: []string{"public"},
		Tables: []catalog.Table{{
			Schema: "public", Name: "t", Kind: "r",
			Columns:    []catalog.Column{{Num: 1, Name: "id", TypeOID: 23, NotNull: true}},
			PrimaryKey: []string{"id"},
		}},
	}
	lock, err := legacy.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(lock), "fingerprint_version") {
		t.Fatalf("fixture lock should be pre-versioning (no fingerprint_version):\n%s", lock)
	}
	if err := os.WriteFile(filepath.Join(dir, "schema.lock"), lock, 0o644); err != nil {
		t.Fatal(err)
	}
	f := File{Lock: "schema.lock", DatabaseURL: "postgres://127.0.0.1:1/nonexistent"}
	t.Setenv("DATABASE_URL", f.DatabaseURL)
	var out bytes.Buffer
	err = cmdVerify(f, dir, &out)
	want := "schema.lock uses fingerprint format v1; regenerate with `qlx gen` against your database or migrations to upgrade it to v6 (verify cannot compare across formats)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("cmdVerify error = %v, want containing %q", err, want)
	}
}

// ephemeralDSN builds a libpq URI for a throwaway server: PG* variables in the
// server's Conn environment carry the socket directory (and user, as root).
func ephemeralDSN(srv *pgtool.Server) string {
	q := url.Values{}
	db := srv.DBName
	for _, kv := range srv.Conn().Env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "PGHOST":
			q.Set("host", v)
		case "PGUSER":
			q.Set("user", v)
		case "PGDATABASE":
			db = v
		}
	}
	return "postgresql:///" + db + "?" + q.Encode()
}

// cmdVerify compares in both directions: a table or enum that exists in the
// database but not in schema.lock is drift too, and must be reported.
func TestVerifyReportsDatabaseObjectsMissingFromLock(t *testing.T) {
	srv, err := pgtool.StartEphemeral("")
	if err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	t.Cleanup(srv.Close)
	c := srv.Conn()
	// t0 uses an empty enum: it has no pg_enum rows, so it reaches the
	// lock only as a type — verify must not report it missing afterwards.
	if err := c.Exec(`CREATE TABLE t1 (id int PRIMARY KEY);
CREATE TYPE empty_used AS ENUM ();
CREATE TABLE t0 (id int PRIMARY KEY, e empty_used)`); err != nil {
		t.Fatal(err)
	}
	s, err := catalog.Load(c, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	lock, _, err := catalog.Seal(s)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "schema.lock"), lock, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", ephemeralDSN(srv))
	f := File{Lock: "schema.lock", Schemas: []string{"public"}}
	var out bytes.Buffer
	if err := cmdVerify(f, dir, &out); err != nil {
		t.Fatalf("baseline verify: %v", err)
	}

	// An enum reachable only from a function signature moves no table
	// fingerprint, but verify must still see it.
	if err := c.Exec(`CREATE TYPE extra_mood AS ENUM ('a', 'b');
CREATE FUNCTION extra_fn() RETURNS extra_mood LANGUAGE sql AS 'SELECT ''a''::extra_mood'`); err != nil {
		t.Fatal(err)
	}
	err = cmdVerify(f, dir, &out)
	if err == nil || !strings.Contains(err.Error(), "public.extra_mood: not in schema.lock") {
		t.Errorf("verify error = %v, want a public.extra_mood not-in-schema.lock entry", err)
	}

	// An orphan enum — present in a requested schema but used by no
	// relation or function, so Load never reaches it — is drift too.
	if err := c.Exec(`CREATE TYPE orphan_mood AS ENUM ('x', 'y')`); err != nil {
		t.Fatal(err)
	}
	err = cmdVerify(f, dir, &out)
	if err == nil || !strings.Contains(err.Error(), "public.orphan_mood: not in schema.lock") {
		t.Errorf("verify error = %v, want a public.orphan_mood not-in-schema.lock entry", err)
	}

	// A table created after the lock.
	if err := c.Exec(`CREATE TABLE t2 (id int PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	err = cmdVerify(f, dir, &out)
	if err == nil || !strings.Contains(err.Error(), "public.t2: not in schema.lock") {
		t.Errorf("verify error = %v, want a public.t2 not-in-schema.lock entry", err)
	}
}

func TestGenCheckCycle(t *testing.T) {
	if _, err := pgtool.FindBin(); err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	dir := t.TempDir()
	mig := filepath.Join(dir, "migrations")
	os.MkdirAll(mig, 0o755)
	schema, err := os.ReadFile("../../fixture/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(mig, "001.sql"), schema, 0o644)
	cfg := filepath.Join(dir, "qlx.json")
	os.WriteFile(cfg, []byte(`{"package":"db","out":"db","migrations":"migrations"}`), 0o644)

	var out, errb bytes.Buffer
	if code := run([]string{"gen", "-config", cfg}, &out, &errb); code != 0 {
		t.Fatalf("gen failed (%d): %s", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"check", "-config", cfg}, &out, &errb); code != 0 {
		t.Fatalf("check after gen failed: %s", errb.String())
	}

	// Hand-editing a generated file must be caught.
	f := filepath.Join(dir, "db", "users.go")
	data, _ := os.ReadFile(f)
	os.WriteFile(f, append(data, []byte("\n// tampered\n")...), 0o644)
	errb.Reset()
	if code := run([]string{"check", "-config", cfg}, &out, &errb); code == 0 || !strings.Contains(errb.String(), "users.go") {
		t.Fatalf("tampering not detected: code=%d %s", code, errb.String())
	}

	// -from-lock repairs it with no database at all.
	os.WriteFile(cfg, []byte(`{"package":"db","out":"db"}`), 0o644)
	errb.Reset()
	if code := run([]string{"gen", "-config", cfg, "-from-lock"}, &out, &errb); code != 0 {
		t.Fatalf("gen -from-lock failed: %s", errb.String())
	}
	errb.Reset()
	if code := run([]string{"check", "-config", cfg}, &out, &errb); code != 0 {
		t.Fatalf("check after repair failed: %s", errb.String())
	}

	// A config typo is an error, not silence.
	os.WriteFile(cfg, []byte(`{"pakage":"db"}`), 0o644)
	errb.Reset()
	if code := run([]string{"check", "-config", cfg}, &out, &errb); code != 2 {
		t.Fatalf("unknown key accepted: %d", code)
	}
}

func TestSQL2GoSubcommand(t *testing.T) {
	if _, err := pgtool.FindBin(); err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	dir := t.TempDir()
	mig := filepath.Join(dir, "migrations")
	os.MkdirAll(mig, 0o755)
	schema, _ := os.ReadFile("../../fixture/schema.sql")
	os.WriteFile(filepath.Join(mig, "001.sql"), schema, 0o644)
	cfg := filepath.Join(dir, "qlx.json")
	os.WriteFile(cfg, []byte(`{"package":"db","out":"db","migrations":"migrations"}`), 0o644)
	var out, errb bytes.Buffer
	if code := run([]string{"gen", "-config", cfg}, &out, &errb); code != 0 {
		t.Fatalf("gen: %s", errb.String())
	}
	out.Reset()
	errb.Reset()
	for _, c := range []struct{ sql, want string }{
		{"SELECT id FROM users WHERE id = 1", "q.Select(Users.ID)"},
		{"INSERT INTO users (email) VALUES ('a')", `q.InsertInto(Users)`},
		{"UPDATE users SET email = 'b' WHERE id = 1", "q.Update(Users)"},
		{"DELETE FROM users WHERE id = 1", "q.DeleteFrom(Users)"},
	} {
		out.Reset()
		errb.Reset()
		if code := run([]string{"sql2go", "-config", cfg, "-e", c.sql}, &out, &errb); code != 0 {
			if strings.Contains(errb.String(), "built without SQL parsing") {
				return // default build: the stub explains how to enable parsing
			}
			t.Fatalf("sql2go %q: %s", c.sql, errb.String())
		}
		if !strings.Contains(out.String(), c.want) {
			t.Fatalf("%q: unexpected output:\n%s", c.sql, out.String())
		}
	}
}

func TestPrepareSubcommand(t *testing.T) {
	if _, err := pgtool.FindBin(); err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	dir := t.TempDir()
	mig := filepath.Join(dir, "migrations")
	os.MkdirAll(mig, 0o755)
	schema, _ := os.ReadFile("../../fixture/schema.sql")
	os.WriteFile(filepath.Join(mig, "001.sql"), schema, 0o644)
	cfg := filepath.Join(dir, "qlx.json")
	os.WriteFile(cfg, []byte(`{"package":"db","out":"db","migrations":"migrations"}`), 0o644)

	good := filepath.Join(dir, "good.json")
	os.WriteFile(good, []byte(`[{"name":"a","sql":"SELECT \"id\" FROM \"public\".\"users\" WHERE \"id\" = $1"},
		{"name":"b","sql":"SELECT 1"}]`), 0o644)
	var out, errb bytes.Buffer
	if code := run([]string{"prepare", "-config", cfg, "-queries", good}, &out, &errb); code != 0 {
		t.Fatalf("prepare failed: %s", errb.String())
	}
	if !strings.Contains(out.String(), "2 queries prepared") {
		t.Fatalf("output: %q", out.String())
	}

	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`[{"name":"ok","sql":"SELECT 1"},{"name":"typo","sql":"SELECT \"nope\" FROM \"public\".\"users\""}]`), 0o644)
	out.Reset()
	errb.Reset()
	if code := run([]string{"prepare", "-config", cfg, "-queries", bad}, &out, &errb); code == 0 {
		t.Fatal("a query on a missing column must fail")
	}
	if e := errb.String(); !strings.Contains(e, "1 of 2 queries rejected") || !strings.Contains(e, "typo:") || strings.Contains(e, "\n  ok:") {
		t.Fatalf("error report: %s", e)
	}
}

func TestInitScaffoldsAndGenWorks(t *testing.T) {
	if _, err := pgtool.FindBin(); err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"init", "-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("init: %s", errb.String())
	}
	if code := run([]string{"init", "-dir", dir}, &out, &errb); code == 0 {
		t.Fatal("a second init must refuse to overwrite")
	}
	cfg := filepath.Join(dir, "qlx.yaml")
	out.Reset()
	errb.Reset()
	if code := run([]string{"gen", "-config", cfg}, &out, &errb); code != 0 {
		t.Fatalf("gen on the scaffold failed: %s", errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "db", "users.go")); err != nil {
		t.Fatalf("scaffold did not generate users.go: %v", err)
	}
}

// An unknown subcommand must be diagnosed as such even where no config
// file exists (the test runs outside any module with a qlx.yaml).
func TestUnknownCommandBeforeConfigLoad(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"frobnicate"}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), `unknown command "frobnicate"`) {
		t.Fatalf("code %d err %q, want the unknown-command diagnosis", code, errb.String())
	}
	if strings.Contains(errb.String(), "reading") && !strings.Contains(errb.String(), "unknown") {
		t.Fatalf("config error leaked before the command check: %q", errb.String())
	}
}

func TestVetPointsToTheAnalyzer(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"vet", "./..."}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "qlxvet") || !strings.Contains(errb.String(), "go install") {
		t.Fatalf("code %d out %q err %q", code, out.String(), errb.String())
	}
}

func TestWatchRegeneratesAndSurvivesErrors(t *testing.T) {
	if _, err := pgtool.FindBin(); err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"init", "-dir", dir}, &out, &errb); code != 0 {
		t.Fatal(errb.String())
	}
	cfgPath := filepath.Join(dir, "qlx.yaml")
	f, err := loadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- watch(ctx, f, dir, cfgPath, 50*time.Millisecond, log, log) }()

	waitFor := func(what string, cond func() bool) {
		t.Helper()
		for i := 0; i < 400; i++ {
			if cond() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s; log:\n%s", what, log.String())
	}
	users := filepath.Join(dir, "db", "users.go")
	waitFor("the first generation", func() bool { _, err := os.Stat(users); return err == nil })

	mig := filepath.Join(dir, "migrations", "002_posts.sql")
	os.WriteFile(mig, []byte("CREATE TABLE posts (id bigint PRIMARY KEY, title text NOT NULL);\n"), 0o644)
	posts := filepath.Join(dir, "db", "posts.go")
	waitFor("posts.go after a new migration", func() bool { _, err := os.Stat(posts); return err == nil })

	os.WriteFile(mig, []byte("CREATE TABL oops;\n"), 0o644)
	waitFor("a reported failure", func() bool { return strings.Contains(log.String(), "gen failed") })

	os.WriteFile(mig, []byte("CREATE TABLE posts (id bigint PRIMARY KEY, title text NOT NULL, body text);\n"), 0o644)
	waitFor("recovery after the fix", func() bool {
		b, _ := os.ReadFile(posts)
		return strings.Contains(string(b), "Body")
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestInitAndRowsFlagsUseErrWriterAndExit2(t *testing.T) {
	for _, args := range [][]string{
		{"init", "-h"},
		{"init", "-no-such-flag"},
		{"rows", "-h"},
		{"rows", "-no-such-flag"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 2 {
			t.Errorf("run(%v): exit %d, want 2 (err=%q)", args, code, errb.String())
		}
		if errb.Len() == 0 {
			t.Errorf("run(%v): expected flag output on errw, got empty", args)
		}
	}
}

func TestLoadConfigStrictJSON(t *testing.T) {
	cases := []struct {
		name string
		body string
		ok   bool
	}{
		{"valid", `{"package":"db"}`, true},
		{"valid trailing whitespace", "{\"package\":\"db\"}\n\n", true},
		{"null", `null`, false},
		{"second value", `{"package":"db"} {"package":"x"}`, false},
		{"trailing garbage", `{"package":"db"} garbage`, false},
		{"wrong-case key", `{"Package":"db"}`, false},
		{"upper-case key", `{"PACKAGE":"db"}`, false},
		{"unknown key", `{"pakage":"db"}`, false},
		{"nested wrong-case key", `{"overrides":{"numeric":{"Type":"x.Y"}}}`, false},
		{"nested unknown key", `{"overrides":{"numeric":{"bogus":1}}}`, false},
		{"nested valid", `{"package":"db","overrides":{"numeric":{"type":"x.Y","family":"num"}}}`, true},
		{"map keys are data", `{"package":"db","json_types":{"users.settings":"model.Settings"}}`, true},
		{"duplicate top-level key", `{"package":"db","package":"x"}`, false},
		{"duplicate nested key", `{"overrides":{"numeric":{"type":"a","type":"b"}}}`, false},
	}
	for _, c := range cases {
		p := filepath.Join(t.TempDir(), "qlx.json")
		if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := loadConfig(p)
		if c.ok && err != nil {
			t.Errorf("%s: rejected a valid config: %v", c.name, err)
		}
		if c.ok && err == nil && f.Package != "db" {
			t.Errorf("%s: package = %q, want db", c.name, f.Package)
		}
		if !c.ok && err == nil {
			t.Errorf("%s: accepted %q, want an error", c.name, c.body)
		}
	}
}

func TestLoadConfigNestedStrictAndDuplicates(t *testing.T) {
	load := func(name, body string) (File, error) {
		t.Helper()
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return loadConfig(p)
	}
	f, err := load("qlx.json", `{"package":"db","overrides":{"numeric":{"type":"x.Y","family":"num"}}}`)
	if err != nil {
		t.Fatalf("valid nested config: %v", err)
	}
	if got := f.Overrides["numeric"]; got.Type != "x.Y" || got.Family != "num" {
		t.Fatalf("overrides not applied: %+v", got)
	}
	for _, c := range []struct{ body, want string }{
		{`{"overrides":{"numeric":{"Type":"x.Y"}}}`, "overrides.numeric.Type"},
		{`{"overrides":{"numeric":{"bogus":1}}}`, "overrides.numeric.bogus"},
		{`{"overrides":{"numeric":{"type":"a","type":"b"}}}`, "duplicate"},
		{`{"package":"db","package":"x"}`, "duplicate"},
	} {
		if _, err := load("qlx.json", c.body); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error containing %q", c.body, err, c.want)
		}
	}
	// The YAML path is validated by the same walk over the converted JSON.
	if _, err := load("qlx.yaml", "package: db\noverrides:\n  numeric:\n    Type: x.Y\n"); err == nil || !strings.Contains(err.Error(), "overrides.numeric.Type") {
		t.Errorf("yaml nested wrong-case: got %v, want overrides.numeric.Type", err)
	}
	f, err = load("qlx.yaml", "package: db\noverrides:\n  numeric:\n    type: x.Y\n    family: num\n")
	if err != nil {
		t.Fatalf("valid yaml: %v", err)
	}
	if got := f.Overrides["numeric"]; got.Type != "x.Y" || got.Family != "num" {
		t.Fatalf("yaml overrides not applied: %+v", got)
	}
}

type validatorInner struct {
	Inner string `json:"inner_field"`
}

type validatorTaggedEmbed struct {
	validatorInner `json:"inner"`
	Name           string `json:"name"`
}

type validatorIgnoredEmbed struct {
	validatorInner `json:"-"`
	Name           string `json:"name"`
}

type validatorDashEmbed struct {
	validatorInner `json:"-,"`
	Name           string `json:"name"`
}

type validatorFlatEmbed struct {
	validatorInner
	Name string `json:"name"`
}

type validatorDashField struct {
	Dash    string `json:"-,"`
	Ignored string `json:"-"`
	Name    string `json:"name"`
}

type validatorSelfEmbed struct {
	*validatorSelfEmbed
	Name string `json:"name"`
}

func TestConfigJSONFieldTypesEmbeddedTagsAndSelfEmbed(t *testing.T) {
	cases := []struct {
		name  string
		typ   reflect.Type
		want  []string
		unwat []string
	}{
		{"tagged embed is named, not flattened", reflect.TypeOf(validatorTaggedEmbed{}), []string{"inner", "name"}, []string{"inner_field"}},
		{"dash embed ignored", reflect.TypeOf(validatorIgnoredEmbed{}), []string{"name"}, []string{"inner_field", "-"}},
		{"dash-comma embed names dash", reflect.TypeOf(validatorDashEmbed{}), []string{"-", "name"}, []string{"inner_field"}},
		{"untagged embed flattened", reflect.TypeOf(validatorFlatEmbed{}), []string{"inner_field", "name"}, nil},
		{"dash-comma field names dash, dash ignores", reflect.TypeOf(validatorDashField{}), []string{"-", "name"}, []string{"Ignored"}},
		{"self embed terminates", reflect.TypeOf(validatorSelfEmbed{}), []string{"name"}, nil},
	}
	for _, c := range cases {
		fields := configJSONFieldTypes(c.typ)
		for _, k := range c.want {
			if _, ok := fields[k]; !ok {
				t.Errorf("%s: missing field %q in %v", c.name, k, fields)
			}
		}
		for _, k := range c.unwat {
			if _, ok := fields[k]; ok {
				t.Errorf("%s: unwanted field %q in %v", c.name, k, fields)
			}
		}
	}
	// A tagged embed validates as a named field, not by its promoted keys.
	good := map[string]any{"inner": map[string]any{"inner_field": "x"}}
	if err := validateConfigJSONKeys(good, reflect.TypeOf(validatorTaggedEmbed{}), "", 0); err != nil {
		t.Errorf("tagged embed valid: %v", err)
	}
	bad := map[string]any{"inner_field": "x"}
	if err := validateConfigJSONKeys(bad, reflect.TypeOf(validatorTaggedEmbed{}), "", 0); err == nil {
		t.Error("tagged embed flattened key accepted, want unknown field")
	}
}

func TestConfigJSONTooDeeplyNested(t *testing.T) {
	p := filepath.Join(t.TempDir(), "qlx.json")
	body := strings.Repeat("[", 200) + strings.Repeat("]", 200)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(p); err == nil || !strings.Contains(err.Error(), "config nested too deeply") {
		t.Errorf("deep config: got %v, want config nested too deeply", err)
	}
	// Validate recurses by type (interfaces are not recursed into), so use
	// nested slice types: each level descends one slice element type.
	var v any = "leaf"
	deepType := reflect.TypeOf("")
	for i := 0; i < 150; i++ {
		v = []any{v}
		deepType = reflect.SliceOf(deepType)
	}
	if err := validateConfigJSONKeys(v, deepType, "", 0); err == nil || !strings.Contains(err.Error(), "config nested too deeply") {
		t.Errorf("deep validate: got %v, want config nested too deeply", err)
	}
	// Current configs are unaffected: a valid nested config still loads.
	p = filepath.Join(t.TempDir(), "qlx.json")
	if err := os.WriteFile(p, []byte(`{"package":"db","overrides":{"numeric":{"type":"x.Y"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(p); err != nil {
		t.Errorf("valid nested config: %v", err)
	}
}

func TestInitStatErrorSurfaces(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission-denied stat does not apply to root")
	}
	dir := t.TempDir()
	mig := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(mig, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(mig, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(mig, 0o755) })
	var out, errb bytes.Buffer
	if err := runInit([]string{"-dir", dir}, &out, &errb); err == nil {
		t.Fatal("init with an unstattable 001_init.sql must fail, not print success")
	}
	if _, err := os.Stat(filepath.Join(dir, "qlx.yaml")); !os.IsNotExist(err) {
		t.Fatalf("config must not be written on the stat failure (err=%v)", err)
	}
}

func TestDoctorRespectsPGBin(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "pgbin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	f := File{Lock: "missing.lock", Migrations: "migrations", PGBin: bin}
	var out bytes.Buffer
	_ = cmdDoctor(f, dir, &out)
	if !strings.Contains(out.String(), "FAIL pg_bin") {
		t.Fatalf("expected missing pg_bin failure in:\n%s", out.String())
	}
	if err := os.WriteFile(filepath.Join(bin, "postgres"), []byte(""), 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	_ = cmdDoctor(f, dir, &out)
	if !strings.Contains(out.String(), "ok   server binaries in "+bin) {
		t.Fatalf("expected pg_bin success in:\n%s", out.String())
	}
}

// A failed gen must not advance schema.lock nor leave a half-written
// package: the lock is the commit marker and is written last.
func TestFailedGenLeavesLockAndPackageUntouched(t *testing.T) {
	if _, err := pgtool.FindBin(); err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	dir := t.TempDir()
	mig := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(mig, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "qlx.json")
	writeCfg := func(extra string) {
		t.Helper()
		cfg := `{"package":"db","out":"db","migrations":"migrations"` + extra + `}`
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeCfg("")
	if err := os.WriteFile(filepath.Join(mig, "001.sql"),
		[]byte("CREATE TABLE t (id int PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"gen", "-config", cfgPath}, &out, &errb); code != 0 {
		t.Fatalf("first gen failed (%d): %s", code, errb.String())
	}
	lockPath := filepath.Join(dir, "schema.lock")
	lock1, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string][]byte {
		t.Helper()
		ents, err := os.ReadDir(filepath.Join(dir, "db"))
		if err != nil {
			t.Fatal(err)
		}
		m := map[string][]byte{}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, "db", e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			m[e.Name()] = data
		}
		return m
	}
	pkg1 := snapshot()
	unchanged := func(what string) {
		t.Helper()
		lockNow, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(lockNow) != string(lock1) {
			t.Fatalf("%s advanced schema.lock", what)
		}
		pkgNow := snapshot()
		if len(pkgNow) != len(pkg1) {
			t.Fatalf("%s changed the set of generated files", what)
		}
		for name, data := range pkg1 {
			if string(pkgNow[name]) != string(data) {
				t.Fatalf("%s changed generated file %s", what, name)
			}
		}
	}

	// The schema changes, then generation is made to fail: the lock must
	// not move to the new schema.
	if err := os.WriteFile(filepath.Join(mig, "001.sql"),
		[]byte("CREATE TABLE t (id int PRIMARY KEY, extra text);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeCfg(`,"not_null":["missing.id"]`)
	out.Reset()
	errb.Reset()
	if code := run([]string{"gen", "-config", cfgPath}, &out, &errb); code == 0 {
		t.Fatal("gen with a bogus not_null entry must fail")
	}
	unchanged("failed gen")

	// Unwritable output directory: the write fails mid-package; lock and
	// package must both be as they were. (Root ignores the read-only bit.)
	writeCfg("")
	if os.Geteuid() != 0 {
		dbDir := filepath.Join(dir, "db")
		if err := os.Chmod(dbDir, 0o555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dbDir, 0o755)
		out.Reset()
		errb.Reset()
		if code := run([]string{"gen", "-config", cfgPath}, &out, &errb); code == 0 {
			t.Fatal("gen into a read-only package dir must fail")
		}
		os.Chmod(dbDir, 0o755)
		unchanged("unwritable gen")
	}

	// A clean run still works and advances the lock exactly once.
	out.Reset()
	errb.Reset()
	if code := run([]string{"gen", "-config", cfgPath}, &out, &errb); code != 0 {
		t.Fatalf("clean gen failed (%d): %s", code, errb.String())
	}
	lock2, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(lock2) == string(lock1) {
		t.Fatal("clean gen did not advance schema.lock")
	}
}

func TestRestoreGeneratedSnapshotRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, data string, perm os.FileMode) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, perm); err != nil {
			t.Fatal(err)
		}
	}
	put("a.go", "package db // orig\n", 0o600)
	put("foreign.go.tmp", "foreign", 0o640)
	snap, err := snapshotGenerated(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A failed run's effects: a.go rewritten (new content, new mode), the
	// foreign .tmp removed, and this run's own files left behind.
	put("a.go", "package db // changed\n", 0o644)
	if err := os.Remove(filepath.Join(dir, "foreign.go.tmp")); err != nil {
		t.Fatal(err)
	}
	put("ours.go", "package db // ours\n", 0o644)
	put("ours.go.tmp", "partial", 0o644)
	if err := restoreGenerated(dir, snap); err != nil {
		t.Fatal(err)
	}
	check := func(name, want string, perm os.FileMode) {
		t.Helper()
		p := filepath.Join(dir, name)
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != want || info.Mode().Perm() != perm {
			t.Errorf("%s = %q perm %v, want %q perm %v", name, data, info.Mode().Perm(), want, perm)
		}
	}
	check("a.go", "package db // orig\n", 0o600)
	check("foreign.go.tmp", "foreign", 0o640)
	for _, gone := range []string{"ours.go", "ours.go.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s should have been removed by restore (err=%v)", gone, err)
		}
	}
	// A dir deleted mid-run is recreated by restore, not an abort.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerated(dir, snap); err != nil {
		t.Fatalf("restore into a deleted dir: %v", err)
	}
	check("a.go", "package db // orig\n", 0o600)
	check("foreign.go.tmp", "foreign", 0o640)
	// A dir that did not exist before the run is removed again when empty.
	dir2 := filepath.Join(t.TempDir(), "fresh")
	snap2, err := snapshotGenerated(dir2) // dir2 does not exist yet
	if err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerated(dir2, snap2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir2); !os.IsNotExist(err) {
		t.Errorf("fresh dir should be removed by restore (err=%v)", err)
	}
}

// The lock write fails last (its path is a directory, so the rename onto it
// fails after the package was rewritten): rollback must restore the
// package (content and modes), leave no schema.lock.tmp, and not touch a
// foreign *.go.tmp it did not create.
func TestFailedGenLockWriteRollback(t *testing.T) {
	if _, err := pgtool.FindBin(); err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	dir := t.TempDir()
	mig := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(mig, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "qlx.json")
	if err := os.WriteFile(cfgPath, []byte(`{"package":"db","out":"db","migrations":"migrations"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mig, "001.sql"), []byte("CREATE TABLE t (id int PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"gen", "-config", cfgPath}, &out, &errb); code != 0 {
		t.Fatalf("first gen failed (%d): %s", code, errb.String())
	}
	dbDir := filepath.Join(dir, "db")
	ents, err := os.ReadDir(dbDir)
	if err != nil {
		t.Fatal(err)
	}
	var genFile string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			genFile = e.Name()
			break
		}
	}
	if genFile == "" {
		t.Fatal("no generated .go file to track")
	}
	genPath := filepath.Join(dbDir, genFile)
	orig, err := os.ReadFile(genPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(genPath, 0o600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(dbDir, "foreign.go.tmp")
	if err := os.WriteFile(foreign, []byte("foreign"), 0o640); err != nil {
		t.Fatal(err)
	}
	// Change the schema so the package is rewritten, then make the lock
	// write fail by putting a directory at the lock path.
	if err := os.WriteFile(filepath.Join(mig, "001.sql"), []byte("CREATE TABLE t (id int PRIMARY KEY, extra text);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "schema.lock")
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockPath, 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"gen", "-config", cfgPath}, &out, &errb); code == 0 {
		t.Fatal("gen with a directory at the lock path must fail")
	}
	if _, err := os.Stat(lockPath + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("lock .tmp residue left behind (err=%v)", err)
	}
	if info, err := os.Stat(lockPath); err != nil || !info.IsDir() {
		t.Errorf("lock path should still be the directory (err=%v)", err)
	}
	if data, err := os.ReadFile(foreign); err != nil || string(data) != "foreign" {
		t.Errorf("foreign .go.tmp = %q, %v; want it untouched", data, err)
	}
	data, err := os.ReadFile(genPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(orig) {
		t.Errorf("%s was not restored to its pre-gen content", genFile)
	}
	if info, err := os.Stat(genPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%s perm = %v, %v; want the recorded 0600", genFile, info, err)
	}
}

func TestCLIVersionAndHelp(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"--version"}, {"-version"}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "qlx ") {
			t.Errorf("run(%v): code=%d out=%q err=%q", args, code, out.String(), errb.String())
		}
	}
	for _, args := range [][]string{{"help"}, {"--help"}, {"-help"}, {"-h"}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 0 || !strings.Contains(out.String(), "usage: qlx ") {
			t.Errorf("run(%v): code=%d out=%q err=%q", args, code, out.String(), errb.String())
		}
	}
}

func TestVerifyAndCheckDiagnostics(t *testing.T) {
	// Verify catalog.TableDrift and schemaDriftSummary diagnostics directly without a DB.
	a := catalog.Table{
		Schema: "public", Name: "widgets", Kind: "r",
		Columns: []catalog.Column{
			{Name: "id", TypeName: "pg_catalog.int8", NotNull: true},
			{Name: "title", TypeName: "pg_catalog.text", NotNull: true},
		},
		PrimaryKey: []string{"id"},
	}
	b := catalog.Table{
		Schema: "public", Name: "widgets", Kind: "r",
		Columns: []catalog.Column{
			{Name: "id", TypeName: "pg_catalog.int8", NotNull: true},
			{Name: "title", TypeName: "pg_catalog.int4", NotNull: false},
			{Name: "extra", TypeName: "pg_catalog.text"},
		},
		PrimaryKey: []string{"id"},
	}
	td := catalog.TableDrift(a, b)
	joined := strings.Join(td, "; ")
	if !strings.Contains(joined, `column "title"`) || !strings.Contains(joined, `column "extra" added`) {
		t.Fatalf("unexpected TableDrift: %v", td)
	}

	// Physical OID/attnum difference only -> schemaDriftSummary is empty (R24).
	s1 := &catalog.Schema{
		Version: 180000, Schemas: []string{"public"},
		Tables: []catalog.Table{{
			Schema: "public", Name: "t", Kind: "r", Fingerprint: "fp1",
			Columns: []catalog.Column{{Num: 1, Name: "id", TypeOID: 23, TypeName: "pg_catalog.int4"}},
		}},
	}
	s2 := &catalog.Schema{
		Version: 180000, Schemas: []string{"public"},
		Tables: []catalog.Table{{
			Schema: "public", Name: "t", Kind: "r", Fingerprint: "fp1",
			Columns: []catalog.Column{{Num: 2, Name: "id", TypeOID: 23, TypeName: "pg_catalog.int4"}},
		}},
	}
	if sum := schemaDriftSummary(s1, s2); len(sum) != 0 {
		t.Fatalf("expected empty logical diff when only attnum changed, got %v", sum)
	}
}
