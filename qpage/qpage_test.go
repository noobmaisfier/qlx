package qpage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

type row struct {
	ID      int64     `db:"id"`
	Email   string    `db:"email"`
	Created time.Time `db:"created_at"`
}

var testSecret = []byte("0123456789abcdef-test-secret")

func setup(t *testing.T) {
	t.Helper()
	old := secret.Load()
	if err := SetSecret(testSecret); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { secret.Store(old) })
}

// both sorts go the same way, so every After is one row comparison whose
// arguments are the key values: that lets a fake table apply the cursor.
func sorts() *SortSet[row] {
	return Sorts[row](
		Sort("created", Desc(Users.CreatedAt)),
		Sort("email", Desc(Users.Email)),
		Tiebreak(Desc(Users.ID)),
	)
}

func table(n int) []row {
	day := time.Date(2026, 1, 1, 12, 0, 0, 123456789, time.UTC)
	var out []row
	for i := 0; i < n; i++ {
		// two rows share each timestamp, so the id breaks the tie
		out = append(out, row{ID: int64(n - i), Email: string(rune('z'-i/2)) + "@x.io", Created: day.Add(-time.Duration(i/2) * time.Hour)})
	}
	return out
}

func selectRows() q.SelectQuery { return q.Select(Users.ID, Users.Email, Users.CreatedAt).From(Users) }

// fake plays the database: it renders the real statement, reads the key
// values from its arguments (one row comparison: key1, key2, limit), and
// filters the rows that come strictly after them in the sort order.
func fake(t *testing.T, all []row, w *Window, sqls *[]string) []row {
	t.Helper()
	return fakeSel(t, all, w, sqls, selectRows())
}

func fakeSel(t *testing.T, all []row, w *Window, sqls *[]string, base q.SelectQuery) []row {
	t.Helper()
	sel, err := w.Apply(base)
	if err != nil {
		t.Fatal(err)
	}
	st, err := q.Render(q.Dialect{Version: q.PG18}, sel)
	if err != nil {
		t.Fatal(err)
	}
	*sqls = append(*sqls, st.SQL)
	args, _ := st.Args()
	var out []row
	for _, r := range all {
		if len(args) == 3 {
			switch k := args[0].(type) {
			case time.Time:
				id := args[1].(int64)
				if !(r.Created.Before(k) || (r.Created.Equal(k) && r.ID < id)) {
					continue
				}
			case string:
				id := args[1].(int64)
				if !(r.Email < k || (r.Email == k && r.ID < id)) {
					continue
				}
			}
		}
		out = append(out, r)
		if int64(len(out)) == w.Limit {
			break
		}
	}
	return out
}

func walk(t *testing.T, s *SortSet[row], sort string, size int, all []row) ([]int64, []string) {
	t.Helper()
	var ids []int64
	var sqls []string
	cursor := ""
	for pages := 0; pages < 50; pages++ {
		w, err := s.Window(Request{Sort: sort, Cursor: cursor, Size: size})
		if err != nil {
			t.Fatal(err)
		}
		page, err := s.Page(w, fake(t, all, &w, &sqls))
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Items {
			ids = append(ids, r.ID)
		}
		if page.Next == "" {
			return ids, sqls
		}
		if len(page.Items) != size {
			t.Fatalf("a page before the last has %d items, want %d", len(page.Items), size)
		}
		cursor = page.Next
	}
	t.Fatal("never ended")
	return nil, nil
}

func TestWalkEverySort(t *testing.T) {
	setup(t)
	s := sorts()
	all := table(11)
	for _, sort := range []string{"", "created"} {
		ids, sqls := walk(t, s, sort, 4, all)
		if len(ids) != 11 {
			t.Fatalf("sort %q: %d rows", sort, len(ids))
		}
		for i, id := range ids {
			if id != all[i].ID {
				t.Fatalf("sort %q: row %d is %d, want %d (skipped or repeated)", sort, i, id, all[i].ID)
			}
		}
		if strings.Contains(sqls[0], "WHERE") {
			t.Errorf("first page has a predicate: %s", sqls[0])
		}
		if !strings.Contains(sqls[1], `("users"."created_at", "users"."id") < ($1, $2) ORDER BY "users"."created_at" DESC, "users"."id" DESC LIMIT $3`) {
			t.Errorf("later page: %s", sqls[1])
		}
	}
	ids, sqls := walk(t, s, "email", 3, all)
	if len(ids) != 11 || !strings.Contains(sqls[1], `("users"."email", "users"."id") < ($1, $2)`) {
		t.Errorf("email: %d rows, %s", len(ids), sqls[1])
	}
}

func TestExactMultipleEmptyAndSizes(t *testing.T) {
	setup(t)
	s := sorts()
	var sqls []string
	all := table(8)
	w, _ := s.Window(Request{Size: 4})
	first, _ := s.Page(w, fake(t, all, &w, &sqls))
	w, err := s.Window(Request{Cursor: first.Next, Size: 4})
	if err != nil {
		t.Fatal(err)
	}
	second, _ := s.Page(w, fake(t, all, &w, &sqls))
	if len(second.Items) != 4 || second.Next != "" {
		t.Fatalf("a full last page has no next: %+v", second)
	}
	w, _ = s.Window(Request{})
	empty, err := s.Page(w, nil)
	if err != nil || empty.Items == nil || len(empty.Items) != 0 || empty.Next != "" {
		t.Fatalf("empty page: %#v %v", empty, err)
	}
	for size, want := range map[int]int{0: 20, -5: 20, 7: 7, 100: 100, 5000: 100} {
		if w, _ := s.Window(Request{Size: size}); w.Size() != want || w.Limit != int64(want)+1 {
			t.Errorf("size %d: got %d (limit %d), want %d", size, w.Size(), w.Limit, want)
		}
	}
	//qlx:ignore test without tiebreak
	small := Sorts[row](Sort("a", Asc(Users.ID)), Sizes(50, 10))
	if w, _ := small.Window(Request{}); w.Size() != 10 {
		t.Errorf("a default above the maximum is capped: %d", w.Size())
	}
}

func TestSortNames(t *testing.T) {
	setup(t)
	s := sorts()
	if got := strings.Join(s.Names(), ","); got != "created,email" {
		t.Errorf("names %s", got)
	}
	_, err := s.Window(Request{Sort: "password"})
	if !errors.Is(err, ErrSort) || !errors.Is(err, q.ErrSort) || !strings.Contains(err.Error(), "created, email") {
		t.Errorf("unknown sort: %v", err)
	}
}

func TestCursorIsRefused(t *testing.T) {
	setup(t)
	s := sorts()
	var sqls []string
	w, _ := s.Window(Request{Size: 2})
	page, _ := s.Page(w, fake(t, table(5), &w, &sqls))
	good := page.Next
	if good == "" || strings.ContainsAny(good, "+/= ") {
		t.Fatalf("cursor %q", good)
	}
	flip := func(i int) string {
		b := []byte(good)
		if b[i] == 'A' {
			b[i] = 'B'
		} else {
			b[i] = 'A'
		}
		return string(b)
	}
	for name, c := range map[string]Request{
		"garbage":        {Cursor: "not base64 !!"},
		"truncated":      {Cursor: good[:10]},
		"body altered":   {Cursor: flip(12)},
		"mac altered":    {Cursor: flip(len(good) - 2)},
		"other sort":     {Sort: "email", Cursor: good},
		"default vs not": {Sort: "", Cursor: mustSeal(t, s.byName["email"].sig, "email")},
	} {
		if _, err := s.Window(c); !errors.Is(err, ErrCursor) {
			t.Errorf("%s: got %v, want ErrCursor", name, err)
		}
	}
	if _, err := s.Window(Request{Cursor: good}); err != nil {
		t.Errorf("the untouched cursor must pass: %v", err)
	}
	// a cursor with the wrong number of keys, correctly signed
	bad, _ := sealCursor(s.byName["created"].sig, "created", nil)
	if _, err := s.Window(Request{Cursor: bad}); !errors.Is(err, ErrCursor) {
		t.Errorf("wrong key count: %v", err)
	}
	// a key that does not decode into the column's type
	bad, _ = sealCursor(s.byName["created"].sig, "created", []json.RawMessage{json.RawMessage(`"not a time"`), json.RawMessage(`1`)})
	if _, err := s.Window(Request{Cursor: bad}); !errors.Is(err, ErrCursor) {
		t.Errorf("undecodable key: %v", err)
	}
}

func mustSeal(t *testing.T, sig, name string) string {
	t.Helper()
	c, err := sealCursor(sig, name, []json.RawMessage{json.RawMessage(`"2026-01-01T00:00:00Z"`), json.RawMessage(`1`)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSecretSetupAndRotation(t *testing.T) {
	old := secret.Load()
	t.Cleanup(func() { secret.Store(old) })
	s := sorts()
	var sqls []string
	mk := func() string {
		w, _ := s.Window(Request{Size: 2})
		p, err := s.Page(w, fake(t, table(5), &w, &sqls))
		if err != nil {
			t.Fatal(err)
		}
		return p.Next
	}

	secret.Store(nil)
	if _, err := s.Window(Request{Size: 2}); !errors.Is(err, ErrCursorKey) {
		t.Errorf("no secret, first page: %v", err)
	}
	if err := CheckSecret(); !errors.Is(err, ErrCursorKey) {
		t.Errorf("CheckSecret without a secret: %v", err)
	}
	_ = SetSecret(testSecret)
	if err := CheckSecret(); err != nil {
		t.Errorf("CheckSecret with a secret: %v", err)
	}
	w, _ := s.Window(Request{Size: 2})
	secret.Store(nil) // the secret goes away between the two steps
	if _, err := s.Page(w, table(5)[:3]); !errors.Is(err, ErrCursorKey) {
		t.Errorf("no secret, making a cursor: %v", err)
	}
	if _, err := s.Window(Request{Cursor: "AAAAAAAAAAAAAAAAAAAAAAAAAAAA"}); !errors.Is(err, ErrCursor) && !errors.Is(err, ErrCursorKey) {
		t.Errorf("no secret, checking: %v", err)
	}
	for name, f := range map[string]func() error{
		"short":          func() error { return SetSecret([]byte("short")) },
		"short previous": func() error { return SetSecret(testSecret, []byte("short")) },
	} {
		if f() == nil {
			t.Errorf("%s secret accepted", name)
		}
	}

	oldSecret := []byte("old-secret-0123456789")
	_ = SetSecret(oldSecret)
	issuedBefore := mk()
	_ = SetSecret([]byte("brand-new-secret-0123"), oldSecret)
	if _, err := s.Window(Request{Cursor: issuedBefore}); err != nil {
		t.Errorf("a cursor signed with a previous secret must pass: %v", err)
	}
	issuedAfter := mk()
	_ = SetSecret(oldSecret)
	if _, err := s.Window(Request{Cursor: issuedAfter}); !errors.Is(err, ErrCursor) {
		t.Errorf("the old secret must not accept a cursor of the new one: %v", err)
	}
	_ = SetSecret([]byte("unrelated-secret-01234"))
	if _, err := s.Window(Request{Cursor: issuedBefore}); !errors.Is(err, ErrCursor) {
		t.Errorf("an unrelated secret must refuse: %v", err)
	}
}

func TestKeyKeepsNanoseconds(t *testing.T) {
	setup(t)
	s := sorts()
	rows := table(3)
	w, _ := s.Window(Request{Size: 2})
	p, _ := s.Page(w, rows)
	w, err := s.Window(Request{Cursor: p.Next, Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	sel, err := w.Apply(selectRows())
	if err != nil {
		t.Fatal(err)
	}
	st, err := q.Render(q.Dialect{Version: q.PG18}, sel)
	if err != nil {
		t.Fatal(err)
	}
	args, err := st.Args()
	if err != nil {
		t.Fatal(err)
	}
	if got := args[0].(time.Time); !got.Equal(rows[1].Created) {
		t.Errorf("key came back as %v, want %v", got, rows[1].Created)
	}
}

func TestMixedDirectionsRender(t *testing.T) {
	setup(t)
	s := Sorts[row](Sort("mixed", Desc(Users.CreatedAt)), Tiebreak(Asc(Users.ID)))
	rows := table(3)
	w, _ := s.Window(Request{Size: 2})
	p, _ := s.Page(w, rows)
	w, _ = s.Window(Request{Cursor: p.Next, Size: 2})
	sel, err := w.Apply(selectRows())
	if err != nil {
		t.Fatal(err)
	}
	st, err := q.Render(q.Dialect{Version: q.PG18}, sel)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `"users"."created_at" < $1 OR ("users"."created_at" = $2 AND "users"."id" > $3)`) {
		t.Errorf("mixed directions: %s", st.SQL)
	}
}

func TestApplyChecksTheSelectList(t *testing.T) {
	setup(t)
	s := sorts()
	w, _ := s.Window(Request{})
	if _, err := w.Apply(q.Select(Users.ID, Users.Email).From(Users)); err == nil || !strings.Contains(err.Error(), "created_at") {
		t.Errorf("a key missing from the select list must be reported: %v", err)
	}
	if _, err := w.Apply(q.Select(Users.ID, Users.Email, Users.CreatedAt.As("made")).From(Users)); err == nil {
		t.Error("an aliased key is not returned under its own name")
	}
	var zero Window
	if _, err := zero.Apply(selectRows()); err == nil {
		t.Error("a zero Window must be refused")
	}
	//qlx:ignore test without tiebreak
	other := Sorts[row](Sort("x", Asc(Users.ID)))
	if _, err := other.Page(w, nil); err == nil {
		t.Error("a Window of another SortSet must be refused")
	}
	for name, bad := range map[string]q.SelectQuery{
		"OrderBy":    selectRows().OrderBy(Users.ID.Asc()),
		"Limit":      selectRows().Limit(10),
		"Offset":     selectRows().Offset(5),
		"FetchFirst": selectRows().FetchFirst(10),
	} {
		if _, err := w.Apply(bad); err == nil {
			t.Errorf("Apply must refuse a base SELECT with %s", name)
		}
	}
}

type embedded struct {
	ID int64 `db:"id"`
}
type withEmbedded struct {
	embedded
	Mail    string `db:"Email"` // the tag is matched without regard to case
	Balance int64
	skipped int64
}
type nullableRow struct {
	Nick qt.Null[string] `db:"nickname"`
	ID   int64           `db:"id"`
}
type wrongType struct {
	ID int `db:"id"`
}

func TestDeclarationsThatCannotWork(t *testing.T) {
	setup(t)
	cases := map[string]func() error{
		"no sort": func() error { _, e := newSorts[row](nil); return e },
		"duplicate name": func() error {
			_, e := newSorts[row]([]Option{Sort("a", Asc(Users.ID)), Sort("a", Asc(Users.Email))})
			return e
		},
		"bad name":     func() error { _, e := newSorts[row]([]Option{Sort("a,b", Asc(Users.ID))}); return e },
		"no key":       func() error { _, e := newSorts[row]([]Option{Sort("a")}); return e },
		"expression":   func() error { _, e := newSorts[row]([]Option{Sort("a", Asc(Users.Balance.Add(1)))}); return e },
		"key twice":    func() error { _, e := newSorts[row]([]Option{Sort("a", Asc(Users.ID), Desc(Users.ID))}); return e },
		"not a struct": func() error { _, e := newSorts[int]([]Option{Sort("a", Asc(Users.ID))}); return e },
		"no field":     func() error { _, e := newSorts[row]([]Option{Sort("a", Asc(Users.Balance))}); return e },
		"wrong type":   func() error { _, e := newSorts[wrongType]([]Option{Sort("a", Asc(Users.ID))}); return e },
		"nullable":     func() error { _, e := newSorts[nullableRow]([]Option{Sort("a", Asc(Users.Nickname))}); return e },
	}
	for name, f := range cases {
		if err := f(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("Sorts must panic on a declaration that cannot work")
		}
	}()
	//qlx:ignore test empty declaration
	Sorts[row]()
}

func TestRowFieldsLikePgxexec(t *testing.T) {
	setup(t)
	// an embedded struct is flattened, a tag matches without regard to case,
	// an untagged field is matched by its name, an unexported one is not
	s, err := newSorts[withEmbedded]([]Option{Sort("a", Asc(Users.Email), Desc(Users.Balance)), Tiebreak(Asc(Users.ID))})
	if err != nil {
		t.Fatal(err)
	}
	rows := []withEmbedded{{embedded{3}, "c", 30, 0}, {embedded{2}, "b", 20, 0}}
	w, _ := s.Window(Request{Size: 1})
	p, err := s.Page(w, rows)
	if err != nil || p.Next == "" || len(p.Items) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := s.Window(Request{Cursor: p.Next}); err != nil {
		t.Errorf("the cursor of an embedded row must read back: %v", err)
	}
}

func TestTiebreakAlreadyAKeyIsKept(t *testing.T) {
	setup(t)
	s, err := newSorts[row]([]Option{Sort("by_id", Desc(Users.ID)), Tiebreak(Asc(Users.ID))})
	if err != nil {
		t.Fatal(err)
	}
	w, _ := s.Window(Request{})
	sel, err := w.Apply(selectRows())
	if err != nil {
		t.Fatal(err)
	}
	st, err := q.Render(q.Dialect{Version: q.PG18}, sel)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `ORDER BY "users"."id" DESC LIMIT`) {
		t.Errorf("the sort's own key must win over the tiebreak: %s", st.SQL)
	}
}

func TestMaxIntPageSizeDoesNotOverflowLimit(t *testing.T) {
	setup(t)
	//qlx:ignore test without tiebreak
	s := Sorts[row](Sort("id", Asc(Users.ID)), Sizes(math.MaxInt, math.MaxInt))
	w, err := s.Window(Request{Size: math.MaxInt})
	if err != nil {
		t.Fatal(err)
	}
	if w.Limit <= 0 {
		t.Fatalf("Limit overflowed to %d", w.Limit)
	}
}

func TestOversizedCursorRejected(t *testing.T) {
	setup(t)
	//qlx:ignore test without tiebreak
	s := Sorts[row](Sort("id", Asc(Users.ID)))
	_, err := s.Window(Request{Cursor: strings.Repeat("A", maxCursorLen+1)})
	if !errors.Is(err, ErrCursor) {
		t.Fatalf("expected ErrCursor for oversized cursor, got %v", err)
	}
}

// A key value too large for a cursor must fail when the page is sealed,
// not on the next request, which would reject the cursor openCursor
// cannot read back.
func TestOversizedCursorKeyFailsAtSeal(t *testing.T) {
	setup(t)
	s := Sorts[row](Sort("email", Asc(Users.Email)), Tiebreak(Asc(Users.ID)))
	w, err := s.Window(Request{Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Page(w, []row{{Email: strings.Repeat("x", 13_000)}, {}})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected a too-large error at seal time, got %v", err)
	}
	// A large-but-fitting key still seals and reopens.
	w2, err := s.Window(Request{Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Page(w2, []row{{ID: 7, Email: strings.Repeat("y", 1_000)}, {}})
	if err != nil || p.Next == "" {
		t.Fatalf("fitting key must seal: err=%v next=%q", err, p.Next)
	}
	if _, err := s.Window(Request{Cursor: p.Next}); err != nil {
		t.Fatalf("sealed cursor must reopen: %v", err)
	}
}

func TestQPageFixes(t *testing.T) {
	setup(t)

	// QP-1: qualified column matching rejects another table's or aliased column.
	s := Sorts[row](Sort("x", Asc(Users.ID)), Tiebreak(Asc(Users.Email)))
	w, err := s.Window(Request{})
	if err != nil {
		t.Fatal(err)
	}
	joinedWrongTable := q.Select(Orders.ID, Users.Email).From(Users).Join(Orders).On(Orders.UserID.EqX(Users.ID))
	if _, err := w.Apply(joinedWrongTable); err == nil {
		t.Error("Orders.ID must not satisfy Users.ID")
	}
	misleadingAlias := q.Select(Users.Email.As("id"), Users.Email).From(Users)
	if _, err := w.Apply(misleadingAlias); err == nil {
		t.Error("Users.Email.As(\"id\") must not satisfy Users.ID")
	}
	exprAlias := q.Select(Users.ID.Add(1).As("id"), Users.Email).From(Users)
	if _, err := w.Apply(exprAlias); err == nil {
		t.Error("expression aliased to id must not satisfy Users.ID")
	}
	goodAlias := q.Select(Users.ID.As("id"), Users.Email).From(Users)
	if _, err := w.Apply(goodAlias); err != nil {
		t.Errorf("Users.ID.As(\"id\") should satisfy Users.ID: %v", err)
	}

	// QP-2: ambiguous struct fields are rejected at declaration.
	type dupTagRow struct {
		A int64 `db:"id"`
		B int64 `db:"id"`
	}
	if _, err := newSorts[dupTagRow]([]Option{Sort("id", Asc(Users.ID))}); err == nil {
		t.Error("duplicate db:\"id\" tag must fail")
	}
	type shadowedRow struct {
		ID int64
		embedded
	}
	if _, err := newSorts[shadowedRow]([]Option{Sort("id", Asc(Users.ID))}); err == nil {
		t.Error("shadowed embedded ID field must fail")
	}

	// QP-3: cursors cannot be replayed across distinct SortSets with the same sort name.
	//qlx:ignore test without tiebreak
	sUsers := Sorts[row](Sort("id", Asc(Users.ID)))
	//qlx:ignore test without tiebreak
	sOrders := Sorts[row](Sort("id", Asc(Orders.ID)))
	wu, _ := sUsers.Window(Request{Size: 1})
	pu, err := sUsers.Page(wu, []row{{ID: 1}, {ID: 2}})
	if err != nil || pu.Next == "" {
		t.Fatalf("expected cursor: %v", err)
	}
	if _, err := sOrders.Window(Request{Cursor: pu.Next}); !errors.Is(err, ErrCursor) {
		t.Errorf("cursor from another SortSet accepted: %v", err)
	}

	// QP-4: pointer/sql.Null key types rejected; NOT NULL []byte allowed; null qt.Range rejected in Page.
	type ptrRow struct {
		ID *int64 `db:"id"`
	}
	if _, err := newSorts[ptrRow]([]Option{Sort("id", Asc(q.NewCol[*int64](Users.TableRef, "id")))}); err == nil {
		t.Error("*int64 key must be rejected")
	}
	type sqlNullRow struct {
		ID sql.NullInt64 `db:"id"`
	}
	if _, err := newSorts[sqlNullRow]([]Option{Sort("id", Asc(q.NewCol[sql.NullInt64](Users.TableRef, "id")))}); err == nil {
		t.Error("sql.NullInt64 key must be rejected")
	}
	type bytesRow struct {
		Payload []byte `db:"payload"`
	}
	if _, err := newSorts[bytesRow]([]Option{Sort("p", Asc(q.NewCol[[]byte](Users.TableRef, "payload")))}); err != nil {
		t.Errorf("NOT NULL []byte key rejected: %v", err)
	}
	type rangeRow struct {
		R qt.Range[int32] `db:"r"`
	}
	//qlx:ignore test without tiebreak
	sRange := Sorts[rangeRow](Sort("r", Asc(q.NewCol[qt.Range[int32]](Users.TableRef, "r"))))
	wr, _ := sRange.Window(Request{Size: 1})
	if _, err := sRange.Page(wr, []rangeRow{{R: qt.Range[int32]{Null: true}}, {R: qt.Range[int32]{}}}); err == nil {
		t.Error("Page must refuse encoding a NULL qt.Range key")
	}

	// QP-5: nil or zero SortSet returns error instead of panicking.
	var nilSet *SortSet[row]
	if _, err := nilSet.Window(Request{}); err == nil {
		t.Error("nil SortSet must return error")
	}
	var zeroSet SortSet[row]
	if _, err := zeroSet.Window(Request{}); err == nil {
		t.Error("zero SortSet must return error")
	}

	// QP-6: duplicate column in Tiebreak is rejected.
	if _, err := newSorts[row]([]Option{Sort("email", Asc(Users.Email)), Tiebreak(Desc(Users.ID), Asc(Users.ID))}); err == nil {
		t.Error("duplicate column in Tiebreak must fail")
	}

	// QP-7: typed-nil ScanTargets pointer rejected at Sorts construction.
	if _, err := newSorts[typedNilTargetRow]([]Option{Sort("id", Asc(Users.ID))}); err == nil {
		t.Error("typed-nil ScanTargets pointer must fail")
	}

	// QP-8: nil []byte (SQL NULL) rejected as cursor key.
	//qlx:ignore test without tiebreak
	sBytes := Sorts[bytesRow](Sort("p", Asc(q.NewCol[[]byte](Users.TableRef, "payload"))))
	wb, _ := sBytes.Window(Request{Size: 1})
	if _, err := sBytes.Page(wb, []bytesRow{{Payload: nil}, {Payload: []byte("x")}}); err == nil {
		t.Error("Page must refuse nil []byte (SQL NULL) cursor key")
	}
}

type typedNilTargetRow struct{ ID int64 }

func (r *typedNilTargetRow) ScanTargets() []any { return []any{(*int64)(nil)} }

func TestNonFiniteFloatKeysRoundTrip(t *testing.T) {
	setup(t)
	type floatRow struct {
		Score float64 `db:"balance"`
		ID    int64   `db:"id"`
	}
	scoreCol := q.NewCol[float64](Users.TableRef, "balance")
	for _, special := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		//qlx:ignore test without tiebreak
		s := Sorts[floatRow](Sort("score", Desc(scoreCol)), Tiebreak(Desc(Users.ID)))
		rows := []floatRow{{Score: special, ID: 2}, {Score: 1.5, ID: 1}}
		w, err := s.Window(Request{Size: 1})
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.Page(w, rows)
		if err != nil {
			t.Fatalf("Page with %v key: %v", special, err)
		}
		if p.Next == "" {
			t.Fatalf("Page with %v key: no next cursor", special)
		}
		w2, err := s.Window(Request{Cursor: p.Next, Size: 1})
		if err != nil {
			t.Fatalf("Window decoding %v cursor: %v", special, err)
		}
		sel, err := w2.Apply(q.Select(scoreCol, Users.ID).From(Users))
		if err != nil {
			t.Fatal(err)
		}
		st, err := q.Render(q.Dialect{Version: q.PG18}, sel)
		if err != nil {
			t.Fatal(err)
		}
		args, err := st.Args()
		if err != nil {
			t.Fatal(err)
		}
		got, ok := args[0].(float64)
		if !ok {
			t.Fatalf("args[0] is %T, want float64", args[0])
		}
		if math.IsInf(special, 1) && !math.IsInf(got, 1) {
			t.Errorf("key round trip: got %v, want +Inf", got)
		}
		if math.IsInf(special, -1) && !math.IsInf(got, -1) {
			t.Errorf("key round trip: got %v, want -Inf", got)
		}
		if special == special { // not NaN
			if got != special {
				t.Errorf("key round trip: got %v, want %v", got, special)
			}
		} else if got == got {
			t.Errorf("key round trip: got %v, want NaN", got)
		}
	}
	// Finite floats keep plain number encoding (no string sentinel).
	b, err := marshalKeyValue(1.5)
	if err != nil || string(b) != "1.5" {
		t.Errorf("finite float encoding: %s %v", b, err)
	}
	// float32 non-finite keys round trip too.
	type float32Row struct {
		Score float32 `db:"balance"`
		ID    int64   `db:"id"`
	}
	score32Col := q.NewCol[float32](Users.TableRef, "balance")
	//qlx:ignore test without tiebreak
	s32 := Sorts[float32Row](Sort("score", Desc(score32Col)), Tiebreak(Desc(Users.ID)))
	w, _ := s32.Window(Request{Size: 1})
	p, err := s32.Page(w, []float32Row{{Score: float32(math.Inf(1)), ID: 2}, {Score: 1, ID: 1}})
	if err != nil || p.Next == "" {
		t.Fatalf("float32 +Inf Page: %+v %v", p, err)
	}
	w2, err := s32.Window(Request{Cursor: p.Next})
	if err != nil {
		t.Fatalf("float32 +Inf cursor decode: %v", err)
	}
	sel, err := w2.Apply(q.Select(score32Col, Users.ID).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	st, err := q.Render(q.Dialect{Version: q.PG18}, sel)
	if err != nil {
		t.Fatal(err)
	}
	args, err := st.Args()
	if err != nil {
		t.Fatal(err)
	}
	got32, ok := args[0].(float32)
	if !ok {
		t.Fatalf("float32 key decoded as %T, want float32", args[0])
	}
	if !math.IsInf(float64(got32), 1) {
		t.Errorf("float32 key round trip: got %v, want +Inf", got32)
	}
}

func TestOptKeyRejectedAndNilReceivers(t *testing.T) {
	setup(t)
	type optRow struct {
		Nick qt.Opt[string] `db:"nickname"`
		ID   int64          `db:"id"`
	}
	if _, err := newSorts[optRow]([]Option{Sort("n", Asc(q.NewCol[qt.Opt[string]](Users.TableRef, "nickname")), Asc(Users.ID))}); err == nil {
		t.Error("qt.Opt key must be rejected at construction")
	}
	if !isNullKeyValue(qt.Opt[string]{}) {
		t.Error("unset qt.Opt must count as null")
	}
	if isNullKeyValue(qt.Of("x")) {
		t.Error("set qt.Opt must not count as null")
	}
	var nilSet *SortSet[row]
	if _, err := nilSet.Page(Window{}, nil); err == nil {
		t.Error("nil SortSet.Page must return error, not panic")
	}
	var nilWindow *Window
	if _, err := nilWindow.Apply(selectRows()); err == nil {
		t.Error("nil *Window.Apply must return error, not panic")
	}
	if _, err := newSorts[row]([]Option{nil}); err == nil {
		t.Error("nil Option must return error from newSorts")
	}
}

// nilOptFunc is a func-based Option; a nil value of it wrapped in an Option
// interface is a typed nil, not a nil interface.
type nilOptFunc func(*decl)

func (f nilOptFunc) apply(d *decl) { f(d) }

func TestTypedNilOptionRejected(t *testing.T) {
	setup(t)
	var m nilOptFunc
	if _, err := newSorts[row]([]Option{m}); err == nil || !strings.Contains(err.Error(), "nil Option") {
		t.Errorf("typed-nil Option: newSorts err = %v, want a nil Option error", err)
	}
	defer func() {
		r := recover()
		if r == nil {
			t.Error("Sorts with a typed-nil Option must panic")
			return
		}
		err, ok := r.(error)
		if !ok || !strings.Contains(err.Error(), "nil Option") {
			t.Errorf("Sorts panic = %v (%T), want the nil Option error, not a nil dereference", r, r)
		}
	}()
	//qlx:ignore test without tiebreak
	Sorts[row](Sort("id", Asc(Users.ID)), m)
}

type posFloatRow struct {
	Score float32
	ID    int64
}

func (r *posFloatRow) ScanTargets() []any { return []any{&r.Score, &r.ID} }

func TestNonFiniteFloatKeyByPosition(t *testing.T) {
	setup(t)
	scoreCol := q.NewCol[float32](Users.TableRef, "balance")
	//qlx:ignore test without tiebreak
	s := Sorts[posFloatRow](Sort("score", Desc(scoreCol)), Tiebreak(Desc(Users.ID)))
	w, err := s.Window(Request{Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(q.Select(scoreCol, Users.ID).From(Users)); err != nil {
		t.Fatal(err)
	}
	p, err := s.Page(w, []posFloatRow{{Score: float32(math.Inf(1)), ID: 2}, {Score: 1, ID: 1}})
	if err != nil || p.Next == "" {
		t.Fatalf("positional float32 +Inf Page: %+v %v", p, err)
	}
	w2, err := s.Window(Request{Cursor: p.Next})
	if err != nil {
		t.Fatalf("positional float32 +Inf cursor decode: %v", err)
	}
	sel, err := w2.Apply(q.Select(scoreCol, Users.ID).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	st, err := q.Render(q.Dialect{Version: q.PG18}, sel)
	if err != nil {
		t.Fatal(err)
	}
	args, err := st.Args()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := args[0].(float32)
	if !ok {
		t.Fatalf("positional float32 key decoded as %T, want float32", args[0])
	}
	if !math.IsInf(float64(got), 1) {
		t.Errorf("positional float32 key round trip: got %v, want +Inf", got)
	}
}

// A nil map key is SQL NULL like a nil slice: Page must refuse it at
// minting instead of sealing a "null" cursor, while a non-nil empty map
// seals and reopens.
func TestNilMapKeyRefusedAtMinting(t *testing.T) {
	setup(t)
	type mapRow struct {
		Payload map[string]int `db:"payload"`
		ID      int64          `db:"id"`
	}
	payloadCol := q.NewCol[map[string]int](Users.TableRef, "payload")
	//qlx:ignore test without tiebreak
	s := Sorts[mapRow](Sort("p", Asc(payloadCol)), Tiebreak(Asc(Users.ID)))
	w, err := s.Window(Request{Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Page(w, []mapRow{{Payload: nil, ID: 2}, {}}); err == nil || !strings.Contains(err.Error(), "NULL") {
		t.Errorf("nil map key: got %v, want a NULL refusal", err)
	}
	w, err = s.Window(Request{Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Page(w, []mapRow{{Payload: map[string]int{}, ID: 2}, {}})
	if err != nil || p.Next == "" {
		t.Fatalf("empty non-nil map key: %+v %v", p, err)
	}
	if _, err := s.Window(Request{Cursor: p.Next}); err != nil {
		t.Fatalf("empty map cursor must reopen: %v", err)
	}
}

// A correctly signed cursor whose key element is the literal null must be
// refused: json.Unmarshal("null", &v) is a no-op that would otherwise page
// from the zero value. The float sentinel accepts only the three forms
// marshalKeyValue emits, not every string strconv.ParseFloat accepts.
func TestCursorRejectsNullAndNonCanonicalFloatSentinel(t *testing.T) {
	setup(t)
	// null element on a non-float sort.
	s := sorts()
	bad, err := sealCursor(s.byName["created"].sig, "created",
		[]json.RawMessage{json.RawMessage(`null`), json.RawMessage(`1`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Window(Request{Cursor: bad}); !errors.Is(err, ErrCursor) {
		t.Errorf("null time key: got %v, want ErrCursor", err)
	}
	if _, err := openCursor(bad, s.byName["created"].sig, "created"); !errors.Is(err, ErrCursor) {
		t.Errorf("openCursor null key: got %v, want ErrCursor", err)
	}

	type floatRow struct {
		Score float64 `db:"balance"`
		ID    int64   `db:"id"`
	}
	scoreCol := q.NewCol[float64](Users.TableRef, "balance")
	//qlx:ignore test without tiebreak
	fs := Sorts[floatRow](Sort("score", Desc(scoreCol)), Tiebreak(Desc(Users.ID)))
	sig, name := fs.byName["score"].sig, "score"
	for _, raw := range []string{
		`null`, `"1_000.5"`, `"0x1p4"`, `"Infinity"`, `"-Infinity"`,
		`"inf"`, `"+infinity"`, `"1.5"`, `""`,
	} {
		c, err := sealCursor(sig, name,
			[]json.RawMessage{json.RawMessage(raw), json.RawMessage(`1`)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fs.Window(Request{Cursor: c}); !errors.Is(err, ErrCursor) {
			t.Errorf("float key %s: got %v, want ErrCursor", raw, err)
		}
	}
	for _, raw := range []string{`"+Inf"`, `"-Inf"`, `"NaN"`, `1.5`, `-0.25`} {
		c, err := sealCursor(sig, name,
			[]json.RawMessage{json.RawMessage(raw), json.RawMessage(`1`)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fs.Window(Request{Cursor: c}); err != nil {
			t.Errorf("float key %s: got %v, want a decodable cursor", raw, err)
		}
	}
}

// A composite key carrying a field encoding/json discards (`json:"-"`)
// loses that field in the cursor, and a key with only half of a
// Marshal/Unmarshal pair produces a form the other half cannot read
// back: both are refused at declaration. Keys encoding/json does carry
// — integer map keys, text-unmarshaler map keys, and an unexported
// embedded struct's exported subtree — are accepted.
func TestSortsRefusesKeysThatDoNotRoundTrip(t *testing.T) {
	setup(t)
	type dashKey struct {
		A int64  `json:"a"`
		B string `json:"-"`
	}
	type dashRow struct {
		K dashKey `db:"id"`
	}
	if _, err := newSorts[dashRow]([]Option{Sort("k", Asc(q.NewCol[dashKey](Users.TableRef, "id")))}); err == nil {
		t.Error("a composite key with a json:\"-\" field must be refused at declaration")
	}
	type jsonOnlyRow struct {
		K jsonMarshalOnlyVal `db:"id"`
	}
	if _, err := newSorts[jsonOnlyRow]([]Option{Sort("k", Asc(q.NewCol[jsonMarshalOnlyVal](Users.TableRef, "id")))}); err == nil {
		t.Error("MarshalJSON value alone must be refused at declaration")
	}
	type textOnlyRow struct {
		K textMarshalOnlyVal `db:"id"`
	}
	if _, err := newSorts[textOnlyRow]([]Option{Sort("k", Asc(q.NewCol[textMarshalOnlyVal](Users.TableRef, "id")))}); err == nil {
		t.Error("MarshalText value alone must be refused at declaration")
	}
	type mapRow struct {
		K map[int]int64 `db:"id"`
	}
	if _, err := newSorts[mapRow]([]Option{Sort("k", Asc(q.NewCol[map[int]int64](Users.TableRef, "id")))}); err != nil {
		t.Errorf("a map[int]int64 key must be accepted: %v", err)
	}
	// An unexported *embed key is accepted by its exported subtree and
	// its cursor round-trips (the decoder allocates the nil embed).
	type innerKey struct {
		A int64 `json:"a"`
	}
	type embedKey struct {
		*innerKey
		B int64 `json:"b"`
	}
	type embedRow struct {
		K embedKey `db:"id"`
	}
	keyCol := q.NewCol[embedKey](Users.TableRef, "id")
	//qlx:ignore test without tiebreak
	s, err := newSorts[embedRow]([]Option{Sort("k", Asc(keyCol))})
	if err != nil {
		t.Fatalf("an unexported *embed key must be accepted: %v", err)
	}
	w, err := s.Window(Request{Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	rows := []embedRow{
		{K: embedKey{innerKey: &innerKey{A: 7}, B: 2}},
		{K: embedKey{innerKey: &innerKey{A: 8}, B: 3}},
	}
	p, err := s.Page(w, rows)
	if err != nil || p.Next == "" {
		t.Fatalf("Page with an unexported *embed key: %+v %v", p, err)
	}
	w2, err := s.Window(Request{Cursor: p.Next, Size: 1})
	if err != nil {
		t.Fatalf("cursor with an unexported *embed key must reopen: %v", err)
	}
	sel, err := w2.Apply(q.Select(keyCol).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	st, err := q.Render(q.Dialect{Version: q.PG18}, sel)
	if err != nil {
		t.Fatal(err)
	}
	args, err := st.Args()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := args[0].(embedKey)
	if !ok {
		t.Fatalf("key argument is %T, want the embed key type", args[0])
	}
	if got.innerKey == nil || got.A != 7 || got.B != 2 {
		t.Errorf("unexported *embed key came back as %+v, want A=7 B=2", got)
	}
}
