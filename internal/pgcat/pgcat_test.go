package pgcat_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/noobmaisfier/qlx/internal/pgcat"
	"github.com/noobmaisfier/qlx/internal/pgtool"
)

func extract(t *testing.T) *pgcat.Ledger {
	t.Helper()
	srv, err := pgtool.StartEphemeral("")
	if err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	t.Cleanup(srv.Close)
	l, err := pgcat.Extract(srv.Conn())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestExtract(t *testing.T) {
	l := extract(t)
	if len(l.Funcs) < 2000 || len(l.Ops) < 500 || len(l.Casts) < 100 {
		t.Fatalf("catalog looks truncated: %d funcs, %d ops, %d casts", len(l.Funcs), len(l.Ops), len(l.Casts))
	}
	find := func(sig string) *pgcat.Fn {
		for i := range l.Funcs {
			if l.Funcs[i].Sig() == sig {
				return &l.Funcs[i]
			}
		}
		return nil
	}
	if f := find("lower(text)"); f == nil || f.Ret != "text" || !f.Strict || f.Volatility != "i" {
		t.Fatalf("lower(text) wrong: %+v", f)
	}
	if f := find("count(any)"); f == nil || f.Kind != "a" {
		t.Fatalf("count(any) wrong: %+v", f)
	}
	if f := find("row_number()"); f == nil || f.Kind != "w" {
		t.Fatalf("row_number() wrong: %+v", f)
	}
}

func TestMergeSince(t *testing.T) {
	a := &pgcat.Ledger{Versions: []int{16}, Funcs: []pgcat.Fn{{Name: "old", Args: []string{}}, {Name: "both", Args: []string{}}}}
	b := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{{Name: "new", Args: []string{}}, {Name: "both", Args: []string{}}}}
	m := pgcat.Merge(a, b)
	got := map[string]int{}
	for _, f := range m.Funcs {
		got[f.Name] = f.Since
	}
	if got["both"] != 0 || got["old"] != 0 || got["new"] != 18 {
		t.Fatalf("since markers wrong: %v", got)
	}
	// Merging again with a newer ledger must not change older markers.
	c := &pgcat.Ledger{Versions: []int{19}, Funcs: []pgcat.Fn{{Name: "new", Args: []string{}}, {Name: "newer", Args: []string{}}}}
	m2 := pgcat.Merge(m, c)
	got = map[string]int{}
	for _, f := range m2.Funcs {
		got[f.Name] = f.Since
	}
	if got["new"] != 18 || got["newer"] != 19 || got["both"] != 0 {
		t.Fatalf("incremental merge wrong: %v", got)
	}
}

func TestExtPackageName(t *testing.T) {
	for in, want := range map[string]string{"pg_trgm": "pgtrgm", "uuid-ossp": "uuidossp", "btree_gist": "btreegist", "citext": "citext"} {
		if got := pgcat.ExtPackage(in); got != want {
			t.Errorf("ExtPackage(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExtractExtensionValidationAndHyphen(t *testing.T) {
	for _, bad := range []string{"", "bad;name", "bad space"} {
		if _, err := pgcat.ExtractExtension(pgtool.Conn{}, bad); err == nil || !strings.Contains(err.Error(), "not an extension name") {
			t.Errorf("ExtractExtension(%q) = %v, want extension-name error", bad, err)
		}
	}
	// uuid-ossp contains '-' and must pass name validation (failing only on DB connection here).
	if _, err := pgcat.ExtractExtension(pgtool.FromURL("postgres://127.0.0.1:1/db"), "uuid-ossp"); err == nil || strings.Contains(err.Error(), "not an extension name") {
		t.Errorf("ExtractExtension(uuid-ossp) rejected name: %v", err)
	}
}

func TestGenerateConcurrentCoreAndExtension(t *testing.T) {
	core := &pgcat.Ledger{
		Versions: []int{18},
		Funcs: []pgcat.Fn{
			{Name: "lower", Kind: "f", Args: []string{"text"}, Ret: "text", Strict: true, Volatility: "i"},
		},
	}
	ext := &pgcat.Ledger{
		Extension: "postgis",
		Schema:    "public",
		Versions:  []int{18},
		Funcs: []pgcat.Fn{
			{Name: "st_area", Kind: "f", Args: []string{"geometry"}, Ret: "float8", Strict: true, Volatility: "i", Schema: "public"},
		},
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := pgcat.Generate(core, "pg"); err != nil {
				t.Errorf("core Generate: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := pgcat.Generate(ext, "pg"); err != nil {
				t.Errorf("ext Generate: %v", err)
			}
		}()
	}
	wg.Wait()
}
