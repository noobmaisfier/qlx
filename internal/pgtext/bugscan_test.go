package pgtext_test

import (
	"testing"
	"time"

	"github.com/noobmaisfier/qlx/internal/pgtext"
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
