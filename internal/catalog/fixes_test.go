package catalog_test

import (
	"strings"
	"testing"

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
