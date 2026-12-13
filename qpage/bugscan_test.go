package qpage_test

import (
	"math"
	"strconv"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qpage"
)

type customPct float64

func (p customPct) MarshalText() ([]byte, error) {
	return []byte("pct:" + strconv.FormatFloat(float64(p), 'g', -1, 64)), nil
}

func (p *customPct) UnmarshalText(b []byte) error {
	s, ok := strings.CutPrefix(string(b), "pct:")
	if !ok {
		return strconv.ErrSyntax
	}
	f, err := strconv.ParseFloat(s, 64)
	*p = customPct(f)
	return err
}

func TestCustomFloatWithNonFiniteValuesRoundTripsCursor(t *testing.T) {
	if err := qpage.SetSecret([]byte("0123456789abcdef-test-secret")); err != nil {
		t.Fatal(err)
	}
	type row struct {
		Pct customPct `db:"balance"`
		ID  int64     `db:"id"`
	}
	col := q.NewCol[customPct](fixture.Users.TableRef, "balance")
	s := qpage.Sorts[row](qpage.Sort("s", qpage.Desc(col)), qpage.Tiebreak(qpage.Desc(fixture.Users.ID)))
	for _, val := range []customPct{customPct(math.Inf(1)), customPct(math.Inf(-1)), customPct(math.NaN())} {
		w, err := s.Window(qpage.Request{Size: 1})
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.Page(w, []row{{Pct: val, ID: 2}, {Pct: 0, ID: 1}})
		if err != nil {
			t.Fatalf("%v: Page err=%v", float64(val), err)
		}
		if _, err := s.Window(qpage.Request{Cursor: p.Next, Size: 1}); err != nil {
			t.Fatalf("%v: Cursor reopen failed: %v", float64(val), err)
		}
	}
}
