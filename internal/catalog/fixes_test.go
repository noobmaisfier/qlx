package catalog_test

import (
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/internal/catalog"
)

func execSQL(t *testing.T, conn interface {
	Exec(string) error
}, sql string) {
	t.Helper()
	if err := conn.Exec(sql); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func fingerprintOf(t *testing.T, s *catalog.Schema, schema, name string) string {
	t.Helper()
	for _, tb := range s.Tables {
		if tb.Schema == schema && tb.Name == name {
			if tb.Fingerprint == "" {
				t.Fatalf("%s.%s has an empty fingerprint", schema, name)
			}
			return tb.Fingerprint
		}
	}
	t.Fatalf("table %s.%s not loaded (have %v)", schema, name, func() []string {
		var n []string
		for _, tb := range s.Tables {
			n = append(n, tb.Schema+"."+tb.Name)
		}
		return n
	}())
	return ""
}

// The fingerprint must cover PK/unique/FK constraints, relation kind and
// view updatability — not just columns. Each step below changes exactly
// one of those facts in the database and requires the fingerprint to move.
func TestFingerprintCoversConstraintsKindAndUpdatable(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fpchg;
CREATE TABLE fpchg.orgs (id int PRIMARY KEY);
CREATE TABLE fpchg.t (id int, email text, org_id int);
CREATE TABLE fpchg.k1 (id int);
CREATE VIEW fpchg.v1 AS SELECT t.id, t.email FROM fpchg.t JOIN fpchg.orgs o ON o.id = t.org_id;
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fpchg"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	fpT := fingerprintOf(t, load(), "fpchg", "t")

	steps := []struct {
		name string
		sql  string
	}{
		{"unique constraint", `ALTER TABLE fpchg.t ADD CONSTRAINT t_email_key UNIQUE (email)`},
		{"foreign key", `ALTER TABLE fpchg.t ADD CONSTRAINT t_org_fk FOREIGN KEY (org_id) REFERENCES fpchg.orgs (id)`},
		{"primary key", `ALTER TABLE fpchg.t ADD CONSTRAINT t_pkey PRIMARY KEY (id)`},
	}
	for _, st := range steps {
		execSQL(t, c, st.sql)
		if got := fingerprintOf(t, load(), "fpchg", "t"); got == fpT {
			t.Errorf("fingerprint for fpchg.t unchanged after adding %s (%s)", st.name, got)
		} else {
			fpT = got
		}
	}

	// ON DELETE action: same columns, same referenced table, different
	// confdeltype — the fingerprint must move (version 2 hashes it).
	execSQL(t, c, `ALTER TABLE fpchg.t DROP CONSTRAINT t_org_fk`)
	execSQL(t, c, `ALTER TABLE fpchg.t ADD CONSTRAINT t_org_fk FOREIGN KEY (org_id) REFERENCES fpchg.orgs (id) ON DELETE CASCADE`)
	if got := fingerprintOf(t, load(), "fpchg", "t"); got == fpT {
		t.Errorf("fingerprint for fpchg.t unchanged after ON DELETE CASCADE (%s)", got)
	} else {
		fpT = got
	}

	// Kind: a table and a view with the same single int column. The view
	// is not updatable, so kind is the only thing that differs.
	fpK := fingerprintOf(t, load(), "fpchg", "k1")
	execSQL(t, c, `DROP TABLE fpchg.k1; CREATE VIEW fpchg.k1 AS SELECT 1 AS id`)
	if got := fingerprintOf(t, load(), "fpchg", "k1"); got == fpK {
		t.Errorf("fingerprint unchanged when fpchg.k1 changed from table to view (%s)", got)
	}

	// Updatability: an INSTEAD OF INSERT trigger makes the view accept
	// INSERT (Updatable 0 -> 8), columns unchanged.
	fpV := fingerprintOf(t, load(), "fpchg", "v1")
	execSQL(t, c, `
CREATE FUNCTION fpchg.noop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER trg INSTEAD OF INSERT ON fpchg.v1 FOR EACH ROW EXECUTE FUNCTION fpchg.noop();
`)
	s := load()
	if got := fingerprintOf(t, s, "fpchg", "v1"); got == fpV {
		t.Errorf("fingerprint unchanged when view fpchg.v1 became insertable (%s)", got)
	}
}

// The fingerprint must also cover the constraint facts version 2 hashes
// beyond ON DELETE: the ON UPDATE action (confupdtype), NULLS NOT
// DISTINCT, and exclusion operators/opclasses. Each step below rebuilds
// a constraint with only that one fact changed (same name, columns and
// referenced table) and requires the fingerprint to move — and to return
// to its previous value when the change is reverted.
func TestFingerprintCoversOnUpdateNullsNotDistinctAndExclusion(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fp2;
CREATE TABLE fp2.orgs (id int PRIMARY KEY);
CREATE TABLE fp2.t (id int, email text NULL, org_id int, r int4range);
ALTER TABLE fp2.t ADD CONSTRAINT t_org_fk FOREIGN KEY (org_id) REFERENCES fp2.orgs (id) ON UPDATE CASCADE ON DELETE CASCADE;
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fp2"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	moved := func(what, before string) string {
		got := fingerprintOf(t, load(), "fp2", "t")
		if got == before {
			t.Errorf("fingerprint for fp2.t unchanged after %s (%s)", what, got)
		}
		return got
	}
	same := func(what, want string) {
		if got := fingerprintOf(t, load(), "fp2", "t"); got != want {
			t.Errorf("fingerprint for fp2.t after %s = %s, want reverted value %s", what, got, want)
		}
	}

	// ON UPDATE action: CASCADE -> RESTRICT (confupdtype 'c' -> 'r'),
	// ON DELETE unchanged.
	fpCascade := fingerprintOf(t, load(), "fp2", "t")
	execSQL(t, c, `ALTER TABLE fp2.t DROP CONSTRAINT t_org_fk`)
	execSQL(t, c, `ALTER TABLE fp2.t ADD CONSTRAINT t_org_fk FOREIGN KEY (org_id) REFERENCES fp2.orgs (id) ON UPDATE RESTRICT ON DELETE CASCADE`)
	moved("ON UPDATE CASCADE -> RESTRICT", fpCascade)
	execSQL(t, c, `ALTER TABLE fp2.t DROP CONSTRAINT t_org_fk`)
	execSQL(t, c, `ALTER TABLE fp2.t ADD CONSTRAINT t_org_fk FOREIGN KEY (org_id) REFERENCES fp2.orgs (id) ON UPDATE CASCADE ON DELETE CASCADE`)
	same("reverting ON UPDATE to CASCADE", fpCascade)

	// NULLS NOT DISTINCT on a unique constraint (PG 15+).
	if srv.Major >= 15 {
		execSQL(t, c, `ALTER TABLE fp2.t ADD CONSTRAINT t_email_key UNIQUE (email)`)
		fpU := fingerprintOf(t, load(), "fp2", "t")
		execSQL(t, c, `ALTER TABLE fp2.t DROP CONSTRAINT t_email_key`)
		execSQL(t, c, `ALTER TABLE fp2.t ADD CONSTRAINT t_email_key UNIQUE NULLS NOT DISTINCT (email)`)
		moved("UNIQUE -> UNIQUE NULLS NOT DISTINCT", fpU)
	} else {
		t.Logf("skipping NULLS NOT DISTINCT stage on PostgreSQL %d (< 15)", srv.Major)
	}

	// Exclusion operator: int4range gist exclusion is core PostgreSQL (no
	// extension), and both && (overlap) and = (equality) are commutative
	// gist operators usable in EXCLUDE. Only conexclop changes.
	execSQL(t, c, `ALTER TABLE fp2.t ADD CONSTRAINT t_r_excl EXCLUDE USING gist (r WITH &&)`)
	fpX := fingerprintOf(t, load(), "fp2", "t")
	execSQL(t, c, `ALTER TABLE fp2.t DROP CONSTRAINT t_r_excl`)
	execSQL(t, c, `ALTER TABLE fp2.t ADD CONSTRAINT t_r_excl EXCLUDE USING gist (r WITH =)`)
	moved("exclusion operator && -> =", fpX)
	execSQL(t, c, `ALTER TABLE fp2.t DROP CONSTRAINT t_r_excl`)
	execSQL(t, c, `ALTER TABLE fp2.t ADD CONSTRAINT t_r_excl EXCLUDE USING gist (r WITH &&)`)
	same("reverting exclusion operator to &&", fpX)
}

// Identifiers containing chr(31)/chr(30) bytes must not be able to shift
// field boundaries in the fingerprint. The hostile/shifted pair below
// collided under the earlier chr(31)-separated encoding: column
// "a<US>b" of type int4 (pg_catalog.int4) and column "a" of domain
// b."pg_catalog<US>int4" produced byte-identical hash inputs. With
// length-prefixed fields they must differ, and both must load.
func TestFingerprintHostileSeparatorIdentifiers(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fphost;
CREATE SCHEMA b;
`)
	// chr(31) is unit separator, chr(30) record separator in the old
	// encoding. Build the names with chr() via format('%I') so no raw
	// control byte has to appear in this source file's SQL text.
	execSQL(t, c, `DO $$ BEGIN EXECUTE format('CREATE DOMAIN %I.%I AS int', 'b', 'pg_catalog' || chr(31) || 'int4'); END $$`)
	execSQL(t, c, `DO $$ BEGIN EXECUTE format('CREATE TABLE fphost.hostile (%I int)', 'a' || chr(31) || 'b'); END $$`)
	execSQL(t, c, `CREATE TABLE fphost.shifted (a int)`)
	execSQL(t, c, `DO $$ BEGIN EXECUTE format('ALTER TABLE fphost.shifted ALTER COLUMN a TYPE %I.%I', 'b', 'pg_catalog' || chr(31) || 'int4'); END $$`)
	execSQL(t, c, `DO $$ BEGIN EXECUTE format('CREATE TABLE fphost.rs_hostile (%I int)', 'a' || chr(30) || 'b'); END $$`)

	s, err := catalog.Load(c, []string{"fphost"})
	if err != nil {
		t.Fatal(err)
	}
	fpHostile := fingerprintOf(t, s, "fphost", "hostile")
	fpShifted := fingerprintOf(t, s, "fphost", "shifted")
	fpRS := fingerprintOf(t, s, "fphost", "rs_hostile")
	if fpHostile == fpShifted {
		t.Errorf("hostile %q and shifted %q fingerprints collide (%s): length-prefixing failed to separate them", "a\x1fb", "a", fpHostile)
	}
	if fpRS == fpHostile || fpRS == fpShifted {
		t.Errorf("chr(30) hostile table fingerprint collides with another table (%s)", fpRS)
	}
	// The hostile column names load back exactly.
	colName := func(table string) string {
		t.Helper()
		for _, tb := range s.Tables {
			if tb.Schema == "fphost" && tb.Name == table && len(tb.Columns) == 1 {
				return tb.Columns[0].Name
			}
		}
		t.Fatalf("table fphost.%s not loaded with one column", table)
		return ""
	}
	if got := colName("hostile"); got != "a\x1fb" {
		t.Errorf("hostile column name = %q, want %q", got, "a\x1fb")
	}
	if got := colName("rs_hostile"); got != "a\x1eb" {
		t.Errorf("rs_hostile column name = %q, want %q", got, "a\x1eb")
	}
}

// Tables and schemas with hostile names (newline, leading/trailing
// spaces, dashes, spaces, unicode) load with fingerprints, both when
// named explicitly and when discovered through "*".
func TestHostileSchemaAndTableNamesLoad(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, "CREATE SCHEMA \"nl-test\"")
	execSQL(t, c, "CREATE TABLE \"nl-test\".\"a\nb\" (id int PRIMARY KEY)")
	execSQL(t, c, `CREATE TABLE "nl-test"." spaced " (id int)`)
	execSQL(t, c, `CREATE SCHEMA " lead"`)
	execSQL(t, c, `CREATE TABLE " lead".t1 (id int)`)
	execSQL(t, c, `CREATE SCHEMA "my schema"`)
	execSQL(t, c, `CREATE TABLE "my schema".t1 (id int)`)
	execSQL(t, c, `CREATE SCHEMA "schéma-ü"`)
	execSQL(t, c, `CREATE TABLE "schéma-ü".t1 (id int)`)
	execSQL(t, c, "CREATE SCHEMA \"nl\nschema\"")
	execSQL(t, c, "CREATE TABLE \"nl\nschema\".t1 (id int)")

	// Explicit names, including the newline one.
	for _, tc := range [][2]string{{"nl-test", "a\nb"}, {"nl-test", " spaced "}, {" lead", "t1"}, {"my schema", "t1"}, {"schéma-ü", "t1"}, {"nl\nschema", "t1"}} {
		s, err := catalog.Load(c, []string{tc[0]})
		if err != nil {
			t.Fatalf("Load(%q): %v", tc[0], err)
		}
		_ = fingerprintOf(t, s, tc[0], tc[1])
	}

	// Discovery through "*": names come back exact, newlines and spaces
	// included, and every discovered name can be loaded by name.
	got, err := catalog.ResolveSchemas(c, []string{"*"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, n := range got {
		have[n] = true
	}
	for _, want := range []string{"nl-test", " lead", "my schema", "schéma-ü", "nl\nschema"} {
		if !have[want] {
			t.Errorf("ResolveSchemas(\"*\") missed %q (got %q)", want, strings.Join(got, "|"))
		}
	}
}

// Both fingerprint-key surfaces delegate to internal/fpkey, so this
// only guards that they keep doing so (belt and braces for the two
// public names). It does NOT check FingerprintSQL: that the SQL's tbl
// column uses the same encoding is proven against a real server by
// TestFingerprintKeyDottedNamesEndToEnd below.
func TestFingerprintKeyMatchesRuntime(t *testing.T) {
	for _, p := range [][2]string{
		{"public", "users"}, {"a.b", "c"}, {"a", "b.c"}, {"a.b", "c.d"},
		{"", "x"}, {"x", ""}, {"1:x", "y"}, {"x", "1:y"},
	} {
		if got, want := catalog.FingerprintKey(p[0], p[1]), qlx.FingerprintKey(p[0], p[1]); got != want {
			t.Errorf("FingerprintKey(%q, %q) = %q in catalog, %q in qlx", p[0], p[1], got, want)
		}
	}
}

// The Go encoding and FingerprintSQL's tbl column must agree end to end,
// including for quoted names containing a dot: "a.b".c and a."b.c" are
// different relations whose plain keys would both read "a.b.c". Load
// looks batch rows up by the Go key and falls back to a per-table
// WHERE tbl = <key> query, so a mismatch between the SQL encoding and
// fpkey.Key fails Load with an empty fingerprint instead of passing.
func TestFingerprintKeyDottedNamesEndToEnd(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `CREATE SCHEMA "a.b"`)
	execSQL(t, c, `CREATE TABLE "a.b".c (id int PRIMARY KEY)`)
	execSQL(t, c, `CREATE SCHEMA a`)
	execSQL(t, c, `CREATE TABLE a."b.c" (id int PRIMARY KEY)`)

	s, err := catalog.Load(c, []string{"a.b", "a"})
	if err != nil {
		t.Fatalf("Load dotted schemas: %v", err)
	}
	fingerprintOf(t, s, "a.b", "c")
	fingerprintOf(t, s, "a", "b.c")

	k1, k2 := qlx.FingerprintKey("a.b", "c"), qlx.FingerprintKey("a", "b.c")
	if k1 == k2 {
		t.Errorf("dotted relations share fingerprint key %q", k1)
	}
}

// Version 3 hashes, per enum-typed column, the enum's labels in
// enumsortorder: ALTER TYPE ... ADD VALUE must move the fingerprint of a
// table using the enum (directly, through an array, or through a domain
// over it), so verify cannot answer "matches" against a lock that predates
// the new label. A table not using the enum keeps its fingerprint.
func TestFingerprintCoversEnumLabels(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fpenum;
CREATE TYPE fpenum.mood AS ENUM ('sad', 'ok');
CREATE DOMAIN fpenum.mooddom AS fpenum.mood;
CREATE TABLE fpenum.t (id int PRIMARY KEY, m fpenum.mood, ma fpenum.mood[], md fpenum.mooddom);
CREATE TABLE fpenum.other (id int PRIMARY KEY);
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fpenum"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := load()
	fpT := fingerprintOf(t, before, "fpenum", "t")
	fpOther := fingerprintOf(t, before, "fpenum", "other")

	execSQL(t, c, `ALTER TYPE fpenum.mood ADD VALUE 'meh'`)
	after := load()
	if got := fingerprintOf(t, after, "fpenum", "t"); got == fpT {
		t.Errorf("fingerprint for fpenum.t unchanged after ALTER TYPE mood ADD VALUE 'meh' (%s)", got)
	}
	if got := fingerprintOf(t, after, "fpenum", "other"); got != fpOther {
		t.Errorf("fingerprint for fpenum.other moved (%s -> %s) although it does not use the enum", fpOther, got)
	}
}

// Check constraints contribute name, columns and validated state to the
// fingerprint: adding or dropping one moves it; changing only the check
// expression (same name and columns) deliberately does not — deparsed
// text is search_path-sensitive and must not enter the hash.
func TestFingerprintCoversCheckConstraintsStructurally(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fpcheck;
CREATE TABLE fpcheck.t (id int PRIMARY KEY, age int);
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fpcheck"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := fingerprintOf(t, load(), "fpcheck", "t")

	execSQL(t, c, `ALTER TABLE fpcheck.t ADD CONSTRAINT adult CHECK (age >= 18)`)
	withCheck := fingerprintOf(t, load(), "fpcheck", "t")
	if withCheck == before {
		t.Errorf("fingerprint unchanged after ADD CONSTRAINT adult CHECK (age >= 18)")
	}

	execSQL(t, c, `ALTER TABLE fpcheck.t DROP CONSTRAINT adult`)
	if got := fingerprintOf(t, load(), "fpcheck", "t"); got != before {
		t.Errorf("fingerprint after DROP CONSTRAINT = %s, want original %s", got, before)
	}

	execSQL(t, c, `ALTER TABLE fpcheck.t ADD CONSTRAINT adult CHECK (age >= 18)`)
	execSQL(t, c, `ALTER TABLE fpcheck.t DROP CONSTRAINT adult`)
	execSQL(t, c, `ALTER TABLE fpcheck.t ADD CONSTRAINT adult CHECK (age >= 21)`)
	if got := fingerprintOf(t, load(), "fpcheck", "t"); got != withCheck {
		t.Errorf("expression-only CHECK change moved the fingerprint (%s -> %s); expressions stay unhashed by design", withCheck, got)
	}
}
