package catalog_test

import (
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/catalog"
)

// A view's Go type comes from facts applyViewNullability copies out of the
// base tables (NOT NULL, default, identity, generated). The fingerprint must
// move when those base facts change, even when the base table lives in a
// schema the caller does not generate for (so its own fingerprint is not in
// the lock).
func TestFingerprintCoversViewInferredFacts(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA vfbase;
CREATE SCHEMA vfview;
CREATE TABLE vfbase.src (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  req text NOT NULL DEFAULT 'x',
  dflt text NOT NULL DEFAULT 'y',
  gen int GENERATED ALWAYS AS (1) STORED
);
CREATE VIEW vfview.v AS SELECT id, req, dflt, gen FROM vfbase.src;
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"vfview"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	fp := fingerprintOf(t, load(), "vfview", "v")
	steps := []struct {
		name string
		sql  string
	}{
		{"DROP NOT NULL on a source column", `ALTER TABLE vfbase.src ALTER COLUMN req DROP NOT NULL`},
		{"DROP DEFAULT on a source column", `ALTER TABLE vfbase.src ALTER COLUMN dflt DROP DEFAULT`},
		{"DROP IDENTITY on a source column", `ALTER TABLE vfbase.src ALTER COLUMN id DROP IDENTITY`},
		{"DROP EXPRESSION on a source column", `ALTER TABLE vfbase.src ALTER COLUMN gen DROP EXPRESSION`},
	}
	for _, st := range steps {
		execSQL(t, c, st.sql)
		got := fingerprintOf(t, load(), "vfview", "v")
		if got == fp {
			t.Errorf("fingerprint for vfview.v unchanged after %s (%s)", st.name, got)
		}
		fp = got
	}
}

// Enum labels must be resolved through the whole type graph, not one hop:
// a domain over a domain over the enum, a range (and multirange) over it and
// a composite containing it all move under ALTER TYPE ... ADD VALUE.
func TestFingerprintCoversNestedEnumResolution(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fpenum2;
CREATE TYPE fpenum2.mood AS ENUM ('sad', 'ok');
CREATE DOMAIN fpenum2.d1 AS fpenum2.mood;
CREATE DOMAIN fpenum2.d2 AS fpenum2.d1;
CREATE TYPE fpenum2.mood_range AS RANGE (subtype = fpenum2.mood, multirange_type_name = fpenum2.mood_multi);
CREATE TYPE fpenum2.mood_pair AS (m fpenum2.mood, n int);
CREATE TABLE fpenum2.t_domain (x fpenum2.d2);
CREATE TABLE fpenum2.t_range (x fpenum2.mood_range);
CREATE TABLE fpenum2.t_multi (x fpenum2.mood_multi);
CREATE TABLE fpenum2.t_comp (x fpenum2.mood_pair);
CREATE TABLE fpenum2.other (id int);
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fpenum2"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := load()
	names := []string{"t_domain", "t_range", "t_multi", "t_comp"}
	old := map[string]string{}
	for _, n := range names {
		old[n] = fingerprintOf(t, before, "fpenum2", n)
	}
	fpOther := fingerprintOf(t, before, "fpenum2", "other")

	execSQL(t, c, `ALTER TYPE fpenum2.mood ADD VALUE 'meh'`)
	after := load()
	for _, n := range names {
		if got := fingerprintOf(t, after, "fpenum2", n); got == old[n] {
			t.Errorf("fingerprint for fpenum2.%s unchanged after ALTER TYPE mood ADD VALUE (%s)", n, got)
		}
	}
	if got := fingerprintOf(t, after, "fpenum2", "other"); got != fpOther {
		t.Errorf("fingerprint for fpenum2.other moved (%s -> %s) although it does not use the enum", fpOther, got)
	}
}

// A type is identified by more than schema and name: recreating app.d over
// another base type, or changing a domain's NOT NULL or CHECK state, must
// move the fingerprint of a table using it (and nothing else). OIDs never
// enter the hash, so the identity is the resolved type names.
func TestFingerprintCoversTypeIdentity(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA tid;
CREATE DOMAIN tid.d AS int;
CREATE TABLE tid.t (x tid.d);
CREATE DOMAIN tid.unrelated AS int;
CREATE TABLE tid.u (y tid.unrelated);
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"tid"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	fpT := fingerprintOf(t, load(), "tid", "t")
	fpU := fingerprintOf(t, load(), "tid", "u")

	// Same schema, same type name, same column name: only the base type
	// changed (int -> text).
	execSQL(t, c, `DROP TABLE tid.t`)
	execSQL(t, c, `DROP DOMAIN tid.d`)
	execSQL(t, c, `CREATE DOMAIN tid.d AS text`)
	execSQL(t, c, `CREATE TABLE tid.t (x tid.d)`)
	fpT = func() string {
		got := fingerprintOf(t, load(), "tid", "t")
		if got == fpT {
			t.Error("fingerprint for tid.t unchanged after recreating tid.d over text instead of int")
		}
		return got
	}()
	if got := fingerprintOf(t, load(), "tid", "u"); got != fpU {
		t.Errorf("fingerprint for tid.u moved after an unrelated domain was recreated (%s -> %s)", fpU, got)
	}

	// Domain NOT NULL state.
	execSQL(t, c, `ALTER DOMAIN tid.d SET NOT NULL`)
	got := fingerprintOf(t, load(), "tid", "t")
	if got == fpT {
		t.Error("fingerprint for tid.t unchanged after ALTER DOMAIN tid.d SET NOT NULL")
	}
	fpT = got

	// Domain CHECK constraint (name and validated state are hashed; the
	// expression itself is not, like table checks).
	execSQL(t, c, `ALTER DOMAIN tid.d ADD CONSTRAINT d_nonempty CHECK (VALUE <> '')`)
	got = fingerprintOf(t, load(), "tid", "t")
	if got == fpT {
		t.Error("fingerprint for tid.t unchanged after adding a CHECK to tid.d")
	}
}

// confdelsetcols (ON DELETE SET NULL (col)) and conperiod (PERIOD foreign
// keys) must be part of a constraint's record. The pairs below differ only in
// that one field: same constraint name, same columns, same referenced table.
func TestFingerprintCoversConstraintExtras(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fpcst;
CREATE TABLE fpcst.p (id int, a int, b int, PRIMARY KEY (id, a, b));
CREATE TABLE fpcst.setnull_all (id int, a int, b int,
  CONSTRAINT fk FOREIGN KEY (id, a, b) REFERENCES fpcst.p (id, a, b) ON DELETE SET NULL);
CREATE TABLE fpcst.setnull_a (id int, a int, b int,
  CONSTRAINT fk FOREIGN KEY (id, a, b) REFERENCES fpcst.p (id, a, b) ON DELETE SET NULL (a));
`)
	s, err := catalog.Load(c, []string{"fpcst"})
	if err != nil {
		t.Fatal(err)
	}
	if fingerprintOf(t, s, "fpcst", "setnull_all") == fingerprintOf(t, s, "fpcst", "setnull_a") {
		t.Error("fingerprints of ON DELETE SET NULL and ON DELETE SET NULL (a) are equal: confdelsetcols is not hashed")
	}

	if srv.Major < 18 {
		t.Logf("skipping PERIOD on PostgreSQL %d (< 18)", srv.Major)
		return
	}
	execSQL(t, c, `
CREATE TABLE fpcst.pp (idr int4range, valid_at tsrange, UNIQUE (idr, valid_at WITHOUT OVERLAPS));
CREATE TABLE fpcst.per (idr int4range, valid_at tsrange,
  CONSTRAINT fk FOREIGN KEY (idr, PERIOD valid_at) REFERENCES fpcst.pp (idr, PERIOD valid_at));
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fpcst"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	fpPeriod := fingerprintOf(t, load(), "fpcst", "per")
	// Flip only conperiod in the throwaway server's catalog: every other
	// recorded fact of the constraint stays identical.
	execSQL(t, c, `UPDATE pg_constraint SET conperiod = false WHERE conrelid = 'fpcst.per'::regclass AND conname = 'fk'`)
	if got := fingerprintOf(t, load(), "fpcst", "per"); got == fpPeriod {
		t.Error("fingerprint unchanged when only conperiod changed: conperiod is not hashed")
	}
}

// A column's collation changes how comparisons order and how indexes work,
// so it is part of its fingerprint (by schema and name, never by OID).
func TestFingerprintCoversColumnCollation(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fpcoll;
CREATE TABLE fpcoll.t (a text, b text COLLATE "C");
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fpcoll"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	fp := fingerprintOf(t, load(), "fpcoll", "t")
	execSQL(t, c, `ALTER TABLE fpcoll.t ALTER COLUMN a TYPE text COLLATE "C"`)
	got := fingerprintOf(t, load(), "fpcoll", "t")
	if got == fp {
		t.Error(`fingerprint unchanged after changing a column's collation from the default to "C"`)
	}
	fp = got
	execSQL(t, c, `ALTER TABLE fpcoll.t ALTER COLUMN b TYPE text COLLATE "POSIX"`)
	if got := fingerprintOf(t, load(), "fpcoll", "t"); got == fp {
		t.Error(`fingerprint unchanged after changing a column's collation from "C" to "POSIX"`)
	}
}

// PRIMARY KEY ... INCLUDE adds non-key columns to the backing index, but they
// are not part of the key: Table.PrimaryKey must list only the key columns.
func TestPrimaryKeyExcludesIncludeColumns(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `CREATE SCHEMA fpinc; CREATE TABLE fpinc.t (a int, b int, c int, PRIMARY KEY (a, b) INCLUDE (c))`)
	s, err := catalog.Load(c, []string{"fpinc"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range s.Tables {
		if tb.Name != "t" {
			continue
		}
		if want := []string{"a", "b"}; strings.Join(tb.PrimaryKey, ",") != strings.Join(want, ",") {
			t.Errorf("PrimaryKey = %v, want %v (INCLUDE (c) is not part of the key)", tb.PrimaryKey, want)
		}
		return
	}
	t.Fatal("table fpinc.t not loaded")
}

// A composite type's attributes are part of every column using it: renaming
// a field, changing its typmod or its collation moves the fingerprint even
// though the composite's name and its fields' type names are unchanged.
func TestFingerprintCoversCompositeAttributes(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fpcomp;
CREATE TYPE fpcomp.pair AS (a int, b varchar(10) COLLATE "C");
CREATE TABLE fpcomp.t (x fpcomp.pair);
CREATE TABLE fpcomp.u (y int);
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fpcomp"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := load()
	// loadSQL's type closure follows composite fields (through typrelid)
	// as the fingerprint graph does: the field type varchar (oid 1043),
	// used by nothing but the composite field, is loaded.
	sawVarchar := false
	for _, ty := range first.Types {
		if ty.OID == 1043 {
			sawVarchar = true
		}
	}
	if !sawVarchar {
		t.Errorf("loaded types lack varchar (oid 1043), used only as a composite field type: %+v", first.Types)
	}
	fpT := fingerprintOf(t, first, "fpcomp", "t")
	fpU := fingerprintOf(t, first, "fpcomp", "u")
	steps := []struct {
		name string
		sql  string
	}{
		{"rename a composite field", `ALTER TYPE fpcomp.pair RENAME ATTRIBUTE a TO a2`},
		// A field's type cannot be altered while a column uses the
		// composite, so recreating it (same type and table names, one
		// field fact changed) is the typmod/collation step.
		{"change a field typmod", `
DROP TABLE fpcomp.t;
DROP TYPE fpcomp.pair;
CREATE TYPE fpcomp.pair AS (a2 int, b varchar(20) COLLATE "C");
CREATE TABLE fpcomp.t (x fpcomp.pair);`},
		{"change a field collation", `
DROP TABLE fpcomp.t;
DROP TYPE fpcomp.pair;
CREATE TYPE fpcomp.pair AS (a2 int, b varchar(20) COLLATE "POSIX");
CREATE TABLE fpcomp.t (x fpcomp.pair);`},
	}
	for _, st := range steps {
		execSQL(t, c, st.sql)
		got := fingerprintOf(t, load(), "fpcomp", "t")
		if got == fpT {
			t.Errorf("fingerprint for fpcomp.t unchanged after %s (%s)", st.name, got)
		}
		fpT = got
	}
	if got := fingerprintOf(t, load(), "fpcomp", "u"); got != fpU {
		t.Errorf("fingerprint for fpcomp.u moved (%s -> %s) although it does not use the composite", fpU, got)
	}
}

// A composite field's TYPE and a range's subtype collation move the
// fingerprint: swapping int4/int8 between two fields (same names,
// typmods and collations) and recreating a range over a same-named
// domain whose collation changed both left the fingerprint identical
// when only names/typmods/collations of the fields were hashed.
func TestFingerprintCoversCompositeFieldTypesAndRangeCollation(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fptyp;
CREATE TYPE fptyp.pair AS (a int, b bigint);
CREATE TABLE fptyp.t (x fptyp.pair);
CREATE DOMAIN fptyp.dtext AS text COLLATE "C";
CREATE TYPE fptyp.r1 AS RANGE (subtype = fptyp.dtext);
CREATE TABLE fptyp.rt (x fptyp.r1);
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fptyp"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	fpT := fingerprintOf(t, load(), "fptyp", "t")
	fpRT := fingerprintOf(t, load(), "fptyp", "rt")

	execSQL(t, c, `
DROP TABLE fptyp.t;
DROP TYPE fptyp.pair;
CREATE TYPE fptyp.pair AS (a bigint, b int);
CREATE TABLE fptyp.t (x fptyp.pair);`)
	if got := fingerprintOf(t, load(), "fptyp", "t"); got == fpT {
		t.Errorf("fingerprint unchanged after swapping composite field types (%s)", got)
	}

	execSQL(t, c, `
DROP TABLE fptyp.rt;
DROP TYPE fptyp.r1;
DROP DOMAIN fptyp.dtext;
CREATE DOMAIN fptyp.dtext AS text;
CREATE TYPE fptyp.r1 AS RANGE (subtype = fptyp.dtext);
CREATE TABLE fptyp.rt (x fptyp.r1);`)
	if got := fingerprintOf(t, load(), "fptyp", "rt"); got == fpRT {
		t.Errorf("fingerprint unchanged after changing the range subtype collation (%s)", got)
	}
}

// INCLUDE columns of a constraint's backing index are hashed (in order,
// beyond the key columns): INCLUDE (b) and INCLUDE (c) differ, and both
// differ from no INCLUDE at all.
func TestFingerprintCoversIncludeColumns(t *testing.T) {
	srv := server(t)
	c := srv.Conn()
	execSQL(t, c, `
CREATE SCHEMA fpinc2;
CREATE TABLE fpinc2.plain (a int, b int, c int, PRIMARY KEY (a));
CREATE TABLE fpinc2.inc_b (a int, b int, c int, PRIMARY KEY (a) INCLUDE (b));
CREATE TABLE fpinc2.inc_c (a int, b int, c int, PRIMARY KEY (a) INCLUDE (c));
`)
	load := func() *catalog.Schema {
		s, err := catalog.Load(c, []string{"fpinc2"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := load()
	fps := map[string]string{
		"plain": fingerprintOf(t, s, "fpinc2", "plain"),
		"inc_b": fingerprintOf(t, s, "fpinc2", "inc_b"),
		"inc_c": fingerprintOf(t, s, "fpinc2", "inc_c"),
	}
	if fps["plain"] == fps["inc_b"] {
		t.Error("fingerprints of PRIMARY KEY (a) and PRIMARY KEY (a) INCLUDE (b) are equal: INCLUDE columns are not hashed")
	}
	if fps["inc_b"] == fps["inc_c"] {
		t.Error("fingerprints of INCLUDE (b) and INCLUDE (c) are equal: INCLUDE column names are not hashed")
	}
}

// Load is given explicit schema names: a name that does not exist is a
// configuration error, not an empty schema.
func TestLoadRejectsUnknownSchema(t *testing.T) {
	srv := server(t)
	for _, schemas := range [][]string{{"no_such_schema"}, {"public", "no_such_schema"}} {
		_, err := catalog.Load(srv.Conn(), schemas)
		if err == nil || !strings.Contains(err.Error(), "no_such_schema") {
			t.Errorf("Load(%q) error = %v, want an error naming no_such_schema", schemas, err)
		}
	}
}
