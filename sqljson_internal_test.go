package qlx

import (
	"testing"
	"time"
)

// RFC3339Nano prints a zone offset as ±hh:mm and drops its seconds, so a
// sub-minute zone would move the instant (or the wall clock of a timestamp).
// sqlLiteral spells the exact offset instead.
func TestSQLLiteralKeepsSubMinuteOffset(t *testing.T) {
	lmt := time.FixedZone("LMT", 561) // 9m21s, as a local mean time zone
	v := time.Date(2024, 1, 2, 3, 4, 5, 0, lmt)
	got, err := sqlLiteral(v)
	if err != nil {
		t.Fatal(err)
	}
	if want := "'2024-01-02T03:04:05+00:09:21'"; got != want {
		t.Errorf("sqlLiteral(%v) = %s, want %s", v, got, want)
	}
	if truncated := "'" + v.Format(time.RFC3339Nano) + "'"; got == truncated {
		t.Errorf("offset truncated to the minute: %s", got)
	}

	// A whole-minute offset keeps the plain RFC3339 text.
	cet := time.FixedZone("CET", 3600)
	got, err = sqlLiteral(time.Date(2024, 1, 2, 3, 4, 5, 0, cet))
	if err != nil {
		t.Fatal(err)
	}
	if want := "'2024-01-02T03:04:05+01:00'"; got != want {
		t.Errorf("whole-minute zone = %s, want %s", got, want)
	}
}
