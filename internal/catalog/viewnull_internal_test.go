package catalog

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/pgtool"
)

// The stored query tree of
//
//	SELECT a.id, a.email, i.qty, i.id AS item_id, 1 AS one, COALESCE(i.qty,0) AS q0,
//	       count(*) OVER () AS c, a.balance::bal_nn AS bnn
//	FROM accounts a LEFT JOIN items i ON i.account_id = a.id
//
// as PostgreSQL 16 prints it (testdata/view_left_join.pg16.tree).
func TestInferFromAPostgres16Tree(t *testing.T) {
	raw, err := os.ReadFile("testdata/view_left_join.pg16.tree")
	if err != nil {
		t.Fatal(err)
	}
	tree := strings.TrimSpace(string(raw))
	const accounts, items, notNullDomain = 294913, 303106, 303105
	facts := viewFacts{
		Views:   []viewDef{{OID: 1, Schema: "vw", Name: "j", Tree: tree}},
		Attrs:   nn(accounts, 1, 2, 3), // plus items below
		Domains: []uint32{notNullDomain},
	}
	facts.Attrs = append(facts.Attrs, nn(items, 1, 3)...)
	got := inferViewNotNull(facts)[1]
	want := map[int]string{1: "id", 2: "email", 5: "one", 6: "q0", 7: "c", 8: "bnn"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k].Name != v {
			t.Errorf("column %d: got %q, want %q (all: %v)", k, got[k].Name, v, got)
		}
	}
	// qty (3) and item_id (4) come from the nullable side of the LEFT JOIN.
	if _, ok := got[3]; ok {
		t.Error("qty is on the nullable side of a LEFT JOIN")
	}
	if _, ok := got[4]; ok {
		t.Error("item_id is on the nullable side of a LEFT JOIN")
	}

	// Without the domain, and with accounts.balance not NOT NULL, the cast proves
	// nothing.
	facts.Domains = nil
	facts.Attrs = nn(accounts, 1)
	got = inferViewNotNull(facts)[1]
	if _, ok := got[8]; ok {
		t.Errorf("bnn must not be proven without the domain or a NOT NULL balance: %v", got)
	}
}

func TestInferBailsOutOnWhatItDoesNotUnderstand(t *testing.T) {
	for name, tree := range map[string]string{
		"garbage":     "not a tree",
		"unbalanced":  "({QUERY :commandType 1",
		"two queries": "({QUERY :commandType 1} {QUERY :commandType 1})",
		"not select":  "({QUERY :commandType 2 :rtable <> :targetList <>})",
		"union":       "({QUERY :commandType 1 :setOperations {SETOPERATIONSTMT :op 1} :rtable <> :targetList <>})",
		"rollup":      "({QUERY :commandType 1 :groupingSets ({GROUPINGSET :kind 1}) :rtable <> :targetList <>})",
		"srf":         "({QUERY :commandType 1 :hasTargetSRFs true :rtable <> :targetList <>})",
	} {
		got := inferViewNotNull(viewFacts{Views: []viewDef{{OID: 1, Name: name, Tree: tree}}})
		if len(got) != 0 {
			t.Errorf("%s: proved %v from a tree it cannot trust", name, got)
		}
	}
}

func TestInferVarsAreNotTrustedWhenAnythingIsOff(t *testing.T) {
	// One base relation (oid 10) with a NOT NULL column 1, referenced by a Var.
	q := func(varFields string) string {
		return "({QUERY :commandType 1 :rtable ({RANGETBLENTRY :rtekind 0 :relid 10}) " +
			":targetList ({TARGETENTRY :expr {VAR :varno 1 :varattno 1 " + varFields + "} :resno 1 :resname x :resjunk false})})"
	}
	facts := func(tree string) viewFacts {
		return viewFacts{Views: []viewDef{{OID: 1, Tree: tree}}, Attrs: nn(10, 1)}
	}
	if got := inferViewNotNull(facts(q(":varnullingrels (b) :varlevelsup 0")))[1]; got[1].Name != "x" {
		t.Fatalf("the baseline must be proven: %v", got)
	}
	for name, fields := range map[string]string{
		"nulled by an outer join": ":varnullingrels (b 3) :varlevelsup 0",
		"no nullingrels field":    ":varlevelsup 0",
		"outer query":             ":varnullingrels (b) :varlevelsup 1",
	} {
		if got := inferViewNotNull(facts(q(fields)))[1]; len(got) != 0 {
			t.Errorf("%s: proved %v", name, got)
		}
	}
}

func TestParserHandlesEscapesAndDatums(t *testing.T) {
	v, err := parseNodeTree(`({A :resname my\ col :constvalue 4 [ 1 0 0 0 ] :x <> :l (b 1 2)})`)
	if err != nil {
		t.Fatal(err)
	}
	n := v.([]any)[0].(*treeNode)
	if atom(n.f["resname"]) != "my col" || atom(n.f["constvalue"]) != "4" || n.f["x"] != nil || len(n.f["l"].([]any)) != 3 {
		t.Errorf("parsed wrongly: %+v", n.f)
	}
}

// nn lists NOT NULL columns of one relation, without defaults.
func nn(rel int64, nums ...int) []attrFact {
	var out []attrFact
	for _, n := range nums {
		out = append(out, attrFact{Rel: rel, Num: n})
	}
	return out
}

func TestInferSkipsResjunkTargets(t *testing.T) {
	tree := "({QUERY :commandType 1 :rtable ({RANGETBLENTRY :rtekind 0 :relid 10}) " +
		":targetList (" +
		"{TARGETENTRY :expr {VAR :varno 1 :varattno 1 :varnullingrels (b) :varlevelsup 0} :resno 1 :resname id :resjunk false} " +
		"{TARGETENTRY :expr {VAR :varno 1 :varattno 2 :varnullingrels (b) :varlevelsup 0} :resno 2 :resname <> :resjunk true}" +
		")})"
	got := inferViewNotNull(viewFacts{
		Views: []viewDef{{OID: 1, Name: "v", Tree: tree}},
		Attrs: nn(10, 1),
	})[1]
	if len(got) != 1 || got[1].Name != "id" {
		t.Fatalf("expected column 1 (id) to remain proven despite resjunk target, got %v", got)
	}

	bad := strings.Replace(tree, ":resjunk true", ":resjunk maybe", 1)
	if res := inferViewNotNull(viewFacts{Views: []viewDef{{OID: 1, Name: "v", Tree: bad}}, Attrs: nn(10, 1)}); len(res) != 0 {
		t.Fatalf("expected invalid resjunk value to bail out, got %v", res)
	}
}

// A failed viewNull query must be loud: the same query carries view
// updatability, so silently continuing would generate every view as
// read-only. With no views there is nothing to read and no error.
func TestApplyViewNullabilityFailureIsAnError(t *testing.T) {
	bad := pgtool.Conn{URL: "postgres://127.0.0.1:1/postgres?connect_timeout=2"}
	withView := &Schema{Tables: []Table{{Schema: "s", Name: "v", Kind: "v", Columns: []Column{{Name: "id", Num: 1}}}}}
	if err := applyViewNullability(bad, withView); err == nil {
		t.Error("viewNull query failure with a view present: want an error, got nil (views would silently become read-only)")
	}
	noView := &Schema{Tables: []Table{{Schema: "s", Name: "t", Kind: "r", Columns: []Column{{Name: "id", Num: 1}}}}}
	if err := applyViewNullability(bad, noView); err != nil {
		t.Errorf("no views: want nil error, got %v", err)
	}
	// A materialized-view-only schema gains nothing from the query (matviews
	// are read-only regardless; their nullability is in pg_attribute), so it
	// is skipped entirely and cannot fail the load.
	onlyMat := &Schema{Tables: []Table{{Schema: "s", Name: "m", Kind: "m", Columns: []Column{{Name: "id", Num: 1}}}}}
	if err := applyViewNullability(bad, onlyMat); err != nil {
		t.Errorf("matview-only: want nil error (query skipped), got %v", err)
	}
}

// The wrapped error must keep the underlying sentinel reachable: callers
// distinguish "psql missing" (ErrNoPsql, offering -from-lock) from a server
// failure with errors.Is.
func TestApplyViewNullabilityWrapsErrNoPsql(t *testing.T) {
	t.Setenv("PATH", "")
	bad := pgtool.Conn{URL: "postgres://127.0.0.1:1/postgres?connect_timeout=2"}
	withView := &Schema{Tables: []Table{{Schema: "s", Name: "v", Kind: "v", Columns: []Column{{Name: "id", Num: 1}}}}}
	err := applyViewNullability(bad, withView)
	if !errors.Is(err, pgtool.ErrNoPsql) {
		t.Errorf("applyViewNullability error = %v, want errors.Is(err, pgtool.ErrNoPsql)", err)
	}
}

func TestViewFactsLargeOIDs(t *testing.T) {
	const bigRel = int64(4294967290)
	const bigView = uint32(2147483648)
	raw := `{"views":[{"oid":2147483648,"schema":"s","name":"v","tree":""}],"attrs":[[4294967290,1,false,"",""]],"domains":[4294967295]}`
	var decoded viewFacts
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("viewFacts failed on >=2^31 OIDs: %v", err)
	}
	if decoded.Views[0].OID != bigView || decoded.Attrs[0].Rel != bigRel || decoded.Domains[0] != 4294967295 {
		t.Fatalf("unexpected decoded high OIDs: %+v", decoded)
	}

	tree := "({QUERY :commandType 1 :rtable ({RANGETBLENTRY :rtekind 0 :relid 4294967290}) " +
		":targetList ({TARGETENTRY :expr {VAR :varno 1 :varattno 1 :varnullingrels (b) :varlevelsup 0} :resno 1 :resname id :resjunk false})})"
	got := inferViewNotNull(viewFacts{
		Views:   []viewDef{{OID: bigView, Name: "v", Tree: tree}},
		Attrs:   nn(bigRel, 1),
		Domains: []uint32{bigView},
	})[bigView]
	if len(got) != 1 || got[1].Name != "id" || got[1].Src != [2]int64{bigRel, 1} {
		t.Fatalf("expected high OID view column to be proven with src, got %v", got)
	}
}
