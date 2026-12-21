package qt

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Types of the extension packs. They travel in PostgreSQL's text form, which
// every extension type has, so no binary codec is needed and nothing depends
// on the extension's type OID (it differs per database).

// Vector is a pgvector vector.
type Vector []float32

// Value implements driver.Valuer: the text form "[1,2,3]".
func (v Vector) Value() (driver.Value, error) {
	if v == nil {
		return nil, nil
	}
	return formatFloats(v)
}

// Scan implements sql.Scanner.
func (v *Vector) Scan(src any) error {
	s, ok, err := textOf(src)
	if err != nil {
		return err
	}
	if !ok {
		*v = nil
		return nil
	}
	f, err := parseFloats(s)
	if err != nil {
		return err
	}
	*v = f
	return nil
}

// HalfVector is a pgvector halfvec; values are held as float32.
type HalfVector []float32

// Value implements driver.Valuer.
func (v HalfVector) Value() (driver.Value, error) { return Vector(v).Value() }

// Scan implements sql.Scanner.
func (v *HalfVector) Scan(src any) error { return (*Vector)(v).Scan(src) }

// SparseVector is a pgvector sparsevec in text form, "{1:0.5,3:2}/5".
type SparseVector string

// Scan implements sql.Scanner.
func (v *SparseVector) Scan(src any) error { return scanText((*string)(v), src, "qt.SparseVector") }

// Value implements driver.Valuer: the sparsevec text form.
func (v SparseVector) Value() (driver.Value, error) { return string(v), nil }

// Geometry is a PostGIS geometry as extended well-known binary in hex, the
// text form PostgreSQL uses for it.
type Geometry string

// Scan implements sql.Scanner.
func (v *Geometry) Scan(src any) error { return scanText((*string)(v), src, "qt.Geometry") }

// Value implements driver.Valuer: the hex EWKB text form.
func (v Geometry) Value() (driver.Value, error) { return string(v), nil }

// Geography is a PostGIS geography as extended well-known binary in hex.
type Geography string

// Scan implements sql.Scanner.
func (v *Geography) Scan(src any) error { return scanText((*string)(v), src, "qt.Geography") }

// Value implements driver.Valuer: the hex EWKB text form.
func (v Geography) Value() (driver.Value, error) { return string(v), nil }

// Box2D, Box2DF, Box3D, GIDX, Spheroid, GeometryDump and ValidDetail are the
// other PostGIS types in PostgreSQL's text form: "BOX(1 2,3 4)", "BOX(1 2 3,4 5 6)",
// "SPHEROID[...]", and the composite literals "({1,2},0101...)" and
// "(t,,)". They are named strings, so a value of one cannot be passed where
// another is expected; decode them with the library of your choice.
type (
	Box2D        string // box2d
	Box2DF       string // box2df
	Box3D        string // box3d
	GIDX         string // gidx
	Spheroid     string // spheroid
	GeometryDump string // geometry_dump (path int4[], geom geometry)
	ValidDetail  string // valid_detail (valid bool, reason text, location geometry)
)

// LTree is an ltree label path, "Top.Science.Astronomy".
// Array parameters ([]qt.LTree, []qt.LQuery) require pgxexec.Connect,
// pgxexec.AfterConnect, or pgxexec.LoadTypes so the database array OIDs are known.
type LTree string

// Scan implements sql.Scanner.
func (v *LTree) Scan(src any) error { return scanText((*string)(v), src, "qt.LTree") }

// Value implements driver.Valuer: the label path text.
func (v LTree) Value() (driver.Value, error) { return string(v), nil }

// LQuery is an ltree lquery pattern. Passing []qt.LQuery (e.g. for ltree ?)
// requires pgxexec.Connect, pgxexec.AfterConnect, or pgxexec.LoadTypes.
type LQuery string

// Scan implements sql.Scanner.
func (v *LQuery) Scan(src any) error { return scanText((*string)(v), src, "qt.LQuery") }

// Value implements driver.Valuer: the lquery pattern text.
func (v LQuery) Value() (driver.Value, error) { return string(v), nil }

// LTxtQuery is an ltree ltxtquery full-text pattern.
type LTxtQuery string

// Scan implements sql.Scanner.
func (v *LTxtQuery) Scan(src any) error { return scanText((*string)(v), src, "qt.LTxtQuery") }

// Value implements driver.Valuer: the ltxtquery pattern text.
func (v LTxtQuery) Value() (driver.Value, error) { return string(v), nil }

// Hstore is an hstore: string keys to nullable string values.
type Hstore map[string]Null[string]

// Value implements driver.Valuer: the hstore text form.
func (h Hstore) Value() (driver.Value, error) {
	if h == nil {
		return nil, nil
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sortStrings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(hstoreQuote(k))
		b.WriteString("=>")
		if v := h[k]; v.Valid {
			b.WriteString(hstoreQuote(v.V))
		} else {
			b.WriteString("NULL")
		}
	}
	return b.String(), nil
}

func hstoreQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	b.WriteByte('"')
	return b.String()
}

// Scan implements sql.Scanner for the hstore text form.
func (h *Hstore) Scan(src any) error {
	s, ok, err := textOf(src)
	if err != nil {
		return err
	}
	if !ok {
		*h = nil
		return nil
	}
	m := Hstore{}
	i := 0
	skip := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n') {
			i++
		}
	}
	quoted := func() (string, error) {
		if i >= len(s) || s[i] != '"' {
			return "", fmt.Errorf("qt: hstore: expected '\"' at %d in %q", i, s)
		}
		i++
		var b strings.Builder
		for i < len(s) {
			switch c := s[i]; c {
			case '\\':
				i++
				if i >= len(s) {
					return "", fmt.Errorf("qt: hstore: dangling escape in %q", s)
				}
				b.WriteByte(s[i])
			case '"':
				i++
				return b.String(), nil
			default:
				b.WriteByte(c)
			}
			i++
		}
		return "", fmt.Errorf("qt: hstore: unterminated string in %q", s)
	}
	for skip(); i < len(s); skip() {
		k, err := quoted()
		if err != nil {
			return err
		}
		skip()
		if !strings.HasPrefix(s[i:], "=>") {
			return fmt.Errorf("qt: hstore: expected '=>' at %d in %q", i, s)
		}
		i += 2
		skip()
		if strings.HasPrefix(s[i:], "NULL") {
			i += 4
			m[k] = Null[string]{}
		} else {
			v, err := quoted()
			if err != nil {
				return err
			}
			m[k] = Some(v)
		}
		skip()
		if i < len(s) {
			if s[i] != ',' {
				return fmt.Errorf("qt: hstore: expected ',' at %d in %q", i, s)
			}
			i++
			skip()
			if i >= len(s) {
				return fmt.Errorf("qt: hstore: trailing ',' in %q", s)
			}
		}
	}
	*h = m
	return nil
}

func textOf(src any) (string, bool, error) {
	switch v := src.(type) {
	case nil:
		return "", false, nil
	case string:
		return v, true, nil
	case []byte:
		return string(v), true, nil
	}
	return "", false, fmt.Errorf("qt: cannot scan %T from an extension type", src)
}

func formatFloats(v []float32) (string, error) {
	if len(v) == 0 {
		return "", errors.New("qt: vector must have at least 1 dimension")
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, f := range v {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return "", fmt.Errorf("qt: vector element %d: non-finite value is not allowed in vector", i)
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String(), nil
}

func parseFloats(s string) ([]float32, error) {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '[' || s[len(s)-1] != ']' {
		return nil, fmt.Errorf("qt: vector: expected [..], got %q", s)
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return nil, errors.New("qt: vector: must have at least 1 dimension")
	}
	parts := strings.Split(inner, ",")
	out := make([]float32, len(parts))
	for i, raw := range parts {
		f, err := parseVectorFloat32(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("qt: vector element %d: %w", i, err)
		}
		out[i] = f
	}
	return out, nil
}

func parseVectorFloat32(p string) (float32, error) {
	if p == "" {
		return 0, errors.New("empty element")
	}
	if strings.ContainsRune(p, '_') {
		return 0, fmt.Errorf("underscores are not allowed in vector element %q", p)
	}
	cand := p
	hexBody := strings.TrimPrefix(strings.TrimPrefix(p, "+"), "-")
	if (strings.HasPrefix(hexBody, "0x") || strings.HasPrefix(hexBody, "0X")) && !strings.ContainsAny(hexBody, "pP") {
		// pgvector parses via C strtof, which accepts hex floats without a 'p' exponent (e.g. 0x10).
		cand += "p0"
	}
	f, err := strconv.ParseFloat(cand, 32)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("non-finite value %q is not allowed in vector", p)
	}
	return float32(f), nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
