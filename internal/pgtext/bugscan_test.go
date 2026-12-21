package pgtext_test

import (
	"testing"
	"time"

	"github.com/noobmaisfier/qlx/internal/pgtext"
	"github.com/noobmaisfier/qlx/qt"
)

func TestElemSubMinuteTimezoneOffset(t *testing.T) {
	loc := time.FixedZone("LMT", 5*3600+53*60+28)
	tm := time.Date(1900, 1, 2, 3, 4, 5, 123456789, loc)
	got, null, err := pgtext.Elem(tm)
	if err != nil || null {
		t.Fatalf("Elem error: got=%q null=%v err=%v", got, null, err)
	}
	want := "1900-01-02 03:04:05.123456789+05:53:28"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestElemBCTimeAndChar(t *testing.T) {
	bc := time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)
	got, null, err := pgtext.Elem(bc)
	if err != nil || null {
		t.Fatalf("Elem(BC): got=%q null=%v err=%v", got, null, err)
	}
	if got != "0001-01-01 00:00:00Z BC" {
		t.Fatalf("Elem(BC) = %q, want %q", got, "0001-01-01 00:00:00Z BC")
	}
	ch, null, err := pgtext.Elem(qt.Char('r'))
	if err != nil || null || ch != "r" {
		t.Fatalf("Elem(Char('r')) = %q null=%v err=%v, want \"r\"", ch, null, err)
	}
	ch0, null, err := pgtext.Elem(qt.Char(0))
	if err != nil || null || ch0 != "" {
		t.Fatalf("Elem(Char(0)) = %q null=%v err=%v, want \"\"", ch0, null, err)
	}
}
