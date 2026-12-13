package pgxexec

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

// A text-only type must refuse the binary format everywhere: pgx.CopyFrom
// forces binary, and the embedded TextCodec would happily write text bytes
// there (money '$1234.56' was stored as a different amount).
func TestTextOnlyCodecRefusesBinary(t *testing.T) {
	c := textOnlyCodec{}
	m := pgtype.NewMap()
	const moneyOID = 790

	if c.FormatSupported(pgtype.BinaryFormatCode) || !c.FormatSupported(pgtype.TextFormatCode) {
		t.Errorf("FormatSupported: binary=%v text=%v, want false/true", c.FormatSupported(pgtype.BinaryFormatCode), c.FormatSupported(pgtype.TextFormatCode))
	}
	p := c.PlanEncode(m, moneyOID, pgtype.BinaryFormatCode, "$1.00")
	if p == nil {
		t.Fatal("PlanEncode binary = nil, want a plan that refuses when used")
	}
	if _, err := p.Encode("$1.00", nil); err == nil || !strings.Contains(err.Error(), "binary") || !strings.Contains(err.Error(), "790") {
		t.Errorf("PlanEncode binary error = %v, want a binary-format refusal naming OID 790", err)
	}
	// NULL has no format: the refusal keeps writing it as NULL.
	if b, err := p.Encode(pgtype.Text{}, nil); err != nil || b != nil {
		t.Errorf("PlanEncode binary NULL = %v, %v, want nil, nil", b, err)
	}
	// Typed nil pointers must also encode as NULL without dereferencing/panicking.
	if b, err := p.Encode((*qt.Null[string])(nil), nil); err != nil || b != nil {
		t.Errorf("PlanEncode typed nil pointer = %v, %v, want nil, nil", b, err)
	}
	sp := c.PlanScan(m, moneyOID, pgtype.BinaryFormatCode, new(string))
	if sp == nil {
		t.Fatal("PlanScan binary = nil, want a plan that refuses when used")
	}
	if err := sp.Scan([]byte{1}, new(string)); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Errorf("PlanScan binary error = %v, want a binary-format refusal", err)
	}
	if _, err := c.DecodeValue(m, moneyOID, pgtype.BinaryFormatCode, []byte{1}); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Errorf("DecodeValue binary: err = %v, want a binary-format refusal", err)
	}
	if _, err := c.DecodeDatabaseSQLValue(m, moneyOID, pgtype.BinaryFormatCode, []byte{1}); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Errorf("DecodeDatabaseSQLValue binary: err = %v, want a binary-format refusal", err)
	}
	// NULL has no format: a nil source decodes to (nil, nil) in either
	// format, for both decode entry points — only a present binary value
	// is refused above.
	for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		if v, err := c.DecodeValue(m, moneyOID, format, nil); err != nil || v != nil {
			t.Errorf("DecodeValue NULL format=%d = %v, %v, want nil, nil", format, v, err)
		}
		if v, err := c.DecodeDatabaseSQLValue(m, moneyOID, format, nil); err != nil || v != nil {
			t.Errorf("DecodeDatabaseSQLValue NULL format=%d = %v, %v, want nil, nil", format, v, err)
		}
	}

	// The text format keeps working, and the array type still prefers it.
	if p := c.PlanEncode(m, moneyOID, pgtype.TextFormatCode, "$1.00"); p == nil {
		t.Error("PlanEncode text = nil")
	}
	if p := c.PlanScan(m, moneyOID, pgtype.TextFormatCode, new(string)); p == nil {
		t.Error("PlanScan text = nil")
	}
	if v, err := c.DecodeValue(m, moneyOID, pgtype.TextFormatCode, []byte("$1.00")); err != nil || v != "$1.00" {
		t.Errorf("DecodeValue text = %v, %v", v, err)
	}
	registerCatalogTypes(m)
	if got := m.FormatCodeForOID(791); got != pgtype.TextFormatCode {
		t.Errorf("money[] format = %d, want text: its element codec has no binary form", got)
	}
}
