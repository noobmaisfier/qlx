package pgxexec

import (
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

const (
	pgvectorMaxDim  = 16000
	sparsevecMaxDim = 1_000_000_000
	sparsevecMaxNNZ = 16000
)

// vectorCodec encodes and decodes pgvector's `vector` type in both binary and
// text formats, enabling binary COPY (pgxexec.CopyIn), binary COPY OUT decoding,
// and []qt.Vector array parameters (= ANY($1)) via LoadTypes.
type vectorCodec struct{}

func (vectorCodec) FormatSupported(format int16) bool {
	return format == pgtype.BinaryFormatCode || format == pgtype.TextFormatCode
}

func (vectorCodec) PreferredFormat() int16 { return pgtype.BinaryFormatCode }

func (vectorCodec) PlanEncode(_ *pgtype.Map, _ uint32, format int16, value any) pgtype.EncodePlan {
	if format != pgtype.BinaryFormatCode && format != pgtype.TextFormatCode {
		return nil
	}
	switch value.(type) {
	case qt.Vector, *qt.Vector, qt.Null[qt.Vector], *qt.Null[qt.Vector], []float32, *[]float32, string, *string:
		return vectorEncodePlan{format: format}
	}
	return nil
}

type vectorEncodePlan struct{ format int16 }

func (p vectorEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	vals, isNull, err := extractVectorFloats(value)
	if err != nil {
		return nil, err
	}
	if isNull {
		return nil, nil
	}
	if len(vals) == 0 {
		return nil, errors.New("pgxexec: vector must have at least 1 dimension")
	}
	if len(vals) > pgvectorMaxDim {
		return nil, fmt.Errorf("pgxexec: vector cannot have more than %d dimensions (got %d)", pgvectorMaxDim, len(vals))
	}
	for i, f := range vals {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return nil, fmt.Errorf("pgxexec: vector element %d: non-finite value is not allowed in vector", i)
		}
	}
	if p.format == pgtype.TextFormatCode {
		s, err := qt.Vector(vals).Value()
		if err != nil {
			return nil, err
		}
		return append(buf, s.(string)...), nil
	}
	// pgvector binary wire format: uint16 dim, uint16 unused (0), float32[dim] big-endian.
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(vals)))
	buf = binary.BigEndian.AppendUint16(buf, 0)
	for _, f := range vals {
		buf = binary.BigEndian.AppendUint32(buf, math.Float32bits(f))
	}
	return buf, nil
}

func extractVectorFloats(value any) ([]float32, bool, error) {
	switch v := value.(type) {
	case nil:
		return nil, true, nil
	case qt.Vector:
		if v == nil {
			return nil, true, nil
		}
		return v, false, nil
	case *qt.Vector:
		if v == nil || *v == nil {
			return nil, true, nil
		}
		return *v, false, nil
	case qt.Null[qt.Vector]:
		if !v.Valid || v.V == nil {
			return nil, true, nil
		}
		return v.V, false, nil
	case *qt.Null[qt.Vector]:
		if v == nil || !v.Valid || v.V == nil {
			return nil, true, nil
		}
		return v.V, false, nil
	case []float32:
		if v == nil {
			return nil, true, nil
		}
		return v, false, nil
	case *[]float32:
		if v == nil || *v == nil {
			return nil, true, nil
		}
		return *v, false, nil
	case string:
		var vec qt.Vector
		if err := vec.Scan(v); err != nil {
			return nil, false, err
		}
		return vec, false, nil
	case *string:
		if v == nil {
			return nil, true, nil
		}
		var vec qt.Vector
		if err := vec.Scan(*v); err != nil {
			return nil, false, err
		}
		return vec, false, nil
	default:
		return nil, false, fmt.Errorf("pgxexec: cannot encode %T as vector", value)
	}
}

func (vectorCodec) PlanScan(_ *pgtype.Map, _ uint32, format int16, target any) pgtype.ScanPlan {
	if format != pgtype.BinaryFormatCode && format != pgtype.TextFormatCode {
		return nil
	}
	switch target.(type) {
	case *qt.Vector, *qt.Null[qt.Vector], *[]float32, *string, sql.Scanner:
		return vectorScanPlan{format: format}
	}
	return nil
}

type vectorScanPlan struct{ format int16 }

func (p vectorScanPlan) Scan(src []byte, target any) error {
	if src == nil {
		switch dst := target.(type) {
		case *qt.Vector:
			*dst = nil
		case *qt.Null[qt.Vector]:
			*dst = qt.Null[qt.Vector]{}
		case *[]float32:
			*dst = nil
		case *string:
			return fmt.Errorf("pgxexec: cannot scan NULL into *string")
		case sql.Scanner:
			return dst.Scan(nil)
		}
		return nil
	}
	vec, err := decodeVector(p.format, src)
	if err != nil {
		return err
	}
	switch dst := target.(type) {
	case *qt.Vector:
		*dst = vec
	case *qt.Null[qt.Vector]:
		*dst = qt.Some(vec)
	case *[]float32:
		*dst = vec
	case *string:
		s, err := vec.Value()
		if err != nil {
			return err
		}
		*dst = s.(string)
	case sql.Scanner:
		s, err := vec.Value()
		if err != nil {
			return err
		}
		return dst.Scan(s)
	}
	return nil
}

func (vectorCodec) DecodeDatabaseSQLValue(_ *pgtype.Map, _ uint32, format int16, src []byte) (driver.Value, error) {
	if src == nil {
		return nil, nil
	}
	vec, err := decodeVector(format, src)
	if err != nil {
		return nil, err
	}
	return vec.Value()
}

func (vectorCodec) DecodeValue(_ *pgtype.Map, _ uint32, format int16, src []byte) (any, error) {
	if src == nil {
		return nil, nil
	}
	return decodeVector(format, src)
}

func decodeVector(format int16, src []byte) (qt.Vector, error) {
	if format == pgtype.TextFormatCode {
		var vec qt.Vector
		if err := vec.Scan(src); err != nil {
			return nil, err
		}
		return vec, nil
	}
	if format != pgtype.BinaryFormatCode {
		return nil, fmt.Errorf("pgxexec: unsupported vector format %d", format)
	}
	if len(src) < 4 {
		return nil, fmt.Errorf("pgxexec: vector binary payload too short (%d bytes)", len(src))
	}
	dim := int(binary.BigEndian.Uint16(src[0:2]))
	unused := binary.BigEndian.Uint16(src[2:4])
	if unused != 0 {
		return nil, fmt.Errorf("pgxexec: vector binary non-zero unused header %d", unused)
	}
	if dim < 1 || dim > pgvectorMaxDim {
		return nil, fmt.Errorf("pgxexec: vector binary dimension %d out of range", dim)
	}
	if len(src) != 4+4*dim {
		return nil, fmt.Errorf("pgxexec: vector binary length %d does not match %d dimensions", len(src), dim)
	}
	out := make(qt.Vector, dim)
	for i := range dim {
		f := math.Float32frombits(binary.BigEndian.Uint32(src[4+4*i : 8+4*i]))
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return nil, fmt.Errorf("pgxexec: vector element %d: non-finite binary value not allowed", i)
		}
		out[i] = f
	}
	return out, nil
}

// RegisterVectorType registers pgvector's vector (and optional vector[]) OIDs
// with binary+text support on m. LoadTypes calls this automatically when the
// vector extension is installed; use this when working with raw pgx maps.
func RegisterVectorType(m *pgtype.Map, oid, arrayOID uint32) {
	if m == nil || oid == 0 {
		return
	}
	registerVectorWithArray(m, "vector", oid, arrayOID)
}

func registerVectorWithArray(m *pgtype.Map, name string, oid, arrayOID uint32) {
	el, ok := m.TypeForOID(oid)
	if !ok {
		el = &pgtype.Type{Name: name, OID: oid, Codec: vectorCodec{}}
		m.RegisterType(el)
		m.RegisterDefaultPgType(qt.Vector{}, name)
	}
	if arrayOID != 0 {
		registerArray(m, name, el, arrayOID)
		m.RegisterDefaultPgType([]qt.Vector{}, "_"+name)
	}
}

// ---------------------------------------------------------------------------
// halfvecCodec
// ---------------------------------------------------------------------------

// halfvecCodec encodes and decodes pgvector's `halfvec` type in both binary
// and text formats (IEEE 754 binary16 on the wire, float32 slice in Go).
type halfvecCodec struct{}

func (halfvecCodec) FormatSupported(format int16) bool {
	return format == pgtype.BinaryFormatCode || format == pgtype.TextFormatCode
}

func (halfvecCodec) PreferredFormat() int16 { return pgtype.BinaryFormatCode }

func (halfvecCodec) PlanEncode(_ *pgtype.Map, _ uint32, format int16, value any) pgtype.EncodePlan {
	if format != pgtype.BinaryFormatCode && format != pgtype.TextFormatCode {
		return nil
	}
	switch value.(type) {
	case qt.HalfVector, *qt.HalfVector, qt.Null[qt.HalfVector], *qt.Null[qt.HalfVector], []float32, *[]float32, string, *string:
		return halfvecEncodePlan{format: format}
	}
	return nil
}

type halfvecEncodePlan struct{ format int16 }

func (p halfvecEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	vals, isNull, err := extractHalfVectorFloats(value)
	if err != nil {
		return nil, err
	}
	if isNull {
		return nil, nil
	}
	if len(vals) == 0 {
		return nil, errors.New("pgxexec: halfvec must have at least 1 dimension")
	}
	if len(vals) > pgvectorMaxDim {
		return nil, fmt.Errorf("pgxexec: halfvec cannot have more than %d dimensions (got %d)", pgvectorMaxDim, len(vals))
	}
	for i, f := range vals {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return nil, fmt.Errorf("pgxexec: halfvec element %d: non-finite value is not allowed in halfvec", i)
		}
	}
	if p.format == pgtype.TextFormatCode {
		s, err := qt.HalfVector(vals).Value()
		if err != nil {
			return nil, err
		}
		return append(buf, s.(string)...), nil
	}
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(vals)))
	buf = binary.BigEndian.AppendUint16(buf, 0)
	for i, f := range vals {
		h, err := float32ToFloat16(f)
		if err != nil {
			return nil, fmt.Errorf("pgxexec: halfvec element %d: %w", i, err)
		}
		buf = binary.BigEndian.AppendUint16(buf, h)
	}
	return buf, nil
}

func extractHalfVectorFloats(value any) ([]float32, bool, error) {
	switch v := value.(type) {
	case nil:
		return nil, true, nil
	case qt.HalfVector:
		if v == nil {
			return nil, true, nil
		}
		return v, false, nil
	case *qt.HalfVector:
		if v == nil || *v == nil {
			return nil, true, nil
		}
		return *v, false, nil
	case qt.Null[qt.HalfVector]:
		if !v.Valid || v.V == nil {
			return nil, true, nil
		}
		return v.V, false, nil
	case *qt.Null[qt.HalfVector]:
		if v == nil || !v.Valid || v.V == nil {
			return nil, true, nil
		}
		return v.V, false, nil
	case []float32, *[]float32, string, *string:
		return extractVectorFloats(v)
	default:
		return nil, false, fmt.Errorf("pgxexec: cannot encode %T as halfvec", value)
	}
}

func (halfvecCodec) PlanScan(_ *pgtype.Map, _ uint32, format int16, target any) pgtype.ScanPlan {
	if format != pgtype.BinaryFormatCode && format != pgtype.TextFormatCode {
		return nil
	}
	switch target.(type) {
	case *qt.HalfVector, *qt.Null[qt.HalfVector], *[]float32, *string, sql.Scanner:
		return halfvecScanPlan{format: format}
	}
	return nil
}

type halfvecScanPlan struct{ format int16 }

func (p halfvecScanPlan) Scan(src []byte, target any) error {
	if src == nil {
		switch dst := target.(type) {
		case *qt.HalfVector:
			*dst = nil
		case *qt.Null[qt.HalfVector]:
			*dst = qt.Null[qt.HalfVector]{}
		case *[]float32:
			*dst = nil
		case *string:
			return fmt.Errorf("pgxexec: cannot scan NULL into *string")
		case sql.Scanner:
			return dst.Scan(nil)
		}
		return nil
	}
	vec, err := decodeHalfVector(p.format, src)
	if err != nil {
		return err
	}
	switch dst := target.(type) {
	case *qt.HalfVector:
		*dst = vec
	case *qt.Null[qt.HalfVector]:
		*dst = qt.Some(vec)
	case *[]float32:
		*dst = vec
	case *string:
		s, err := vec.Value()
		if err != nil {
			return err
		}
		*dst = s.(string)
	case sql.Scanner:
		s, err := vec.Value()
		if err != nil {
			return err
		}
		return dst.Scan(s)
	}
	return nil
}

func (halfvecCodec) DecodeDatabaseSQLValue(_ *pgtype.Map, _ uint32, format int16, src []byte) (driver.Value, error) {
	if src == nil {
		return nil, nil
	}
	vec, err := decodeHalfVector(format, src)
	if err != nil {
		return nil, err
	}
	return vec.Value()
}

func (halfvecCodec) DecodeValue(_ *pgtype.Map, _ uint32, format int16, src []byte) (any, error) {
	if src == nil {
		return nil, nil
	}
	return decodeHalfVector(format, src)
}

func decodeHalfVector(format int16, src []byte) (qt.HalfVector, error) {
	if format == pgtype.TextFormatCode {
		var vec qt.HalfVector
		if err := vec.Scan(src); err != nil {
			return nil, err
		}
		return vec, nil
	}
	if format != pgtype.BinaryFormatCode {
		return nil, fmt.Errorf("pgxexec: unsupported halfvec format %d", format)
	}
	if len(src) < 4 {
		return nil, fmt.Errorf("pgxexec: halfvec binary payload too short (%d bytes)", len(src))
	}
	dim := int(binary.BigEndian.Uint16(src[0:2]))
	unused := binary.BigEndian.Uint16(src[2:4])
	if unused != 0 {
		return nil, fmt.Errorf("pgxexec: halfvec binary non-zero unused header %d", unused)
	}
	if dim < 1 || dim > pgvectorMaxDim {
		return nil, fmt.Errorf("pgxexec: halfvec binary dimension %d out of range", dim)
	}
	if len(src) != 4+2*dim {
		return nil, fmt.Errorf("pgxexec: halfvec binary length %d does not match %d dimensions", len(src), dim)
	}
	out := make(qt.HalfVector, dim)
	for i := range dim {
		f, err := float16ToFloat32(binary.BigEndian.Uint16(src[4+2*i : 6+2*i]))
		if err != nil {
			return nil, fmt.Errorf("pgxexec: halfvec element %d: %w", i, err)
		}
		out[i] = f
	}
	return out, nil
}

func float32ToFloat16(f float32) (uint16, error) {
	if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
		return 0, errors.New("non-finite value is not allowed in halfvec")
	}
	b := math.Float32bits(f)
	sign := uint16((b >> 16) & 0x8000)
	exp := int((b>>23)&0xff) - 127
	mant := b & 0x7fffff
	if exp > 15 {
		return 0, fmt.Errorf("value %v out of halfvec range", f)
	}
	if exp < -25 {
		return sign, nil
	}
	if exp < -14 {
		sig := uint32(0x800000) | mant
		shift := uint(-1 - exp)
		rem := sig & ((uint32(1) << shift) - 1)
		half := uint32(1) << (shift - 1)
		q := sig >> shift
		if rem > half || (rem == half && (q&1) != 0) {
			q++
		}
		return sign | uint16(q), nil
	}
	q := mant >> 13
	rem := mant & 0x1fff
	if rem > 0x1000 || (rem == 0x1000 && (q&1) != 0) {
		q++
		if q == 0x400 {
			q = 0
			exp++
			if exp > 15 {
				return 0, fmt.Errorf("value %v out of halfvec range", f)
			}
		}
	}
	return sign | uint16((exp+15)<<10) | uint16(q), nil
}

func float16ToFloat32(h uint16) (float32, error) {
	sign := uint32(h&0x8000) << 16
	exp := uint32((h >> 10) & 0x1f)
	mant := uint32(h & 0x03ff)
	switch exp {
	case 0:
		if mant == 0 {
			return math.Float32frombits(sign), nil
		}
		exp32 := uint32(127 - 14)
		for (mant & 0x0400) == 0 {
			mant <<= 1
			exp32--
		}
		mant &= 0x03ff
		return math.Float32frombits(sign | (exp32 << 23) | (mant << 13)), nil
	case 0x1f:
		return 0, errors.New("non-finite binary value not allowed")
	default:
		return math.Float32frombits(sign | ((exp - 15 + 127) << 23) | (mant << 13)), nil
	}
}

// RegisterHalfVectorType registers pgvector's halfvec (and optional halfvec[]) OIDs
// with binary+text support on m. LoadTypes calls this automatically when installed.
func RegisterHalfVectorType(m *pgtype.Map, oid, arrayOID uint32) {
	if m == nil || oid == 0 {
		return
	}
	registerHalfVectorWithArray(m, "halfvec", oid, arrayOID)
}

func registerHalfVectorWithArray(m *pgtype.Map, name string, oid, arrayOID uint32) {
	el, ok := m.TypeForOID(oid)
	if !ok {
		el = &pgtype.Type{Name: name, OID: oid, Codec: halfvecCodec{}}
		m.RegisterType(el)
		m.RegisterDefaultPgType(qt.HalfVector{}, name)
	}
	if arrayOID != 0 {
		registerArray(m, name, el, arrayOID)
		m.RegisterDefaultPgType([]qt.HalfVector{}, "_"+name)
	}
}

// ---------------------------------------------------------------------------
// sparsevecCodec
// ---------------------------------------------------------------------------

// sparsevecCodec encodes and decodes pgvector's `sparsevec` type in both binary
// and text formats (text form "{1:0.5,3:2}/5", binary 0-based indices).
type sparsevecCodec struct{}

type sparseElem struct {
	idx int32
	val float32
}

func (sparsevecCodec) FormatSupported(format int16) bool {
	return format == pgtype.BinaryFormatCode || format == pgtype.TextFormatCode
}

func (sparsevecCodec) PreferredFormat() int16 { return pgtype.BinaryFormatCode }

func (sparsevecCodec) PlanEncode(_ *pgtype.Map, _ uint32, format int16, value any) pgtype.EncodePlan {
	if format != pgtype.BinaryFormatCode && format != pgtype.TextFormatCode {
		return nil
	}
	switch value.(type) {
	case qt.SparseVector, *qt.SparseVector, qt.Null[qt.SparseVector], *qt.Null[qt.SparseVector], string, *string:
		return sparsevecEncodePlan{format: format}
	}
	return nil
}

type sparsevecEncodePlan struct{ format int16 }

func (p sparsevecEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	dim, elems, isNull, err := extractSparseVector(value)
	if err != nil {
		return nil, err
	}
	if isNull {
		return nil, nil
	}
	if p.format == pgtype.TextFormatCode {
		return append(buf, formatSparseVector(dim, elems)...), nil
	}
	buf = binary.BigEndian.AppendUint32(buf, uint32(dim))
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(elems)))
	buf = binary.BigEndian.AppendUint32(buf, 0)
	for _, e := range elems {
		buf = binary.BigEndian.AppendUint32(buf, uint32(e.idx))
	}
	for _, e := range elems {
		buf = binary.BigEndian.AppendUint32(buf, math.Float32bits(e.val))
	}
	return buf, nil
}

func extractSparseVector(value any) (int32, []sparseElem, bool, error) {
	var raw string
	switch v := value.(type) {
	case nil:
		return 0, nil, true, nil
	case qt.SparseVector:
		raw = string(v)
	case *qt.SparseVector:
		if v == nil {
			return 0, nil, true, nil
		}
		raw = string(*v)
	case qt.Null[qt.SparseVector]:
		if !v.Valid {
			return 0, nil, true, nil
		}
		raw = string(v.V)
	case *qt.Null[qt.SparseVector]:
		if v == nil || !v.Valid {
			return 0, nil, true, nil
		}
		raw = string(v.V)
	case string:
		raw = v
	case *string:
		if v == nil {
			return 0, nil, true, nil
		}
		raw = *v
	default:
		return 0, nil, false, fmt.Errorf("pgxexec: cannot encode %T as sparsevec", value)
	}
	dim, elems, err := parseSparseVector(raw)
	if err != nil {
		return 0, nil, false, err
	}
	return dim, elems, false, nil
}

func parseSparseVector(s string) (int32, []sparseElem, error) {
	t := strings.TrimSpace(s)
	slash := strings.LastIndexByte(t, '/')
	if slash < 2 || t[0] != '{' {
		return 0, nil, fmt.Errorf("pgxexec: sparsevec: expected {..}/dim, got %q", s)
	}
	body := strings.TrimSpace(t[:slash])
	if len(body) < 2 || body[len(body)-1] != '}' {
		return 0, nil, fmt.Errorf("pgxexec: sparsevec: expected {..}/dim, got %q", s)
	}
	dim64, err := strconv.ParseInt(strings.TrimSpace(t[slash+1:]), 10, 64)
	if err != nil || dim64 < 1 || dim64 > sparsevecMaxDim {
		return 0, nil, fmt.Errorf("pgxexec: sparsevec dimension %q out of range 1..%d", t[slash+1:], sparsevecMaxDim)
	}
	dim := int32(dim64)
	inner := strings.TrimSpace(body[1 : len(body)-1])
	if inner == "" {
		return dim, nil, nil
	}
	parts := strings.Split(inner, ",")
	elems := make([]sparseElem, 0, len(parts))
	for _, raw := range parts {
		colon := strings.IndexByte(raw, ':')
		if colon < 0 || strings.IndexByte(raw[colon+1:], ':') >= 0 {
			return 0, nil, fmt.Errorf("pgxexec: sparsevec entry %q must be index:value", raw)
		}
		idx64, err := strconv.ParseInt(strings.TrimSpace(raw[:colon]), 10, 64)
		if err != nil || idx64 < 1 || idx64 > int64(dim) {
			return 0, nil, fmt.Errorf("pgxexec: sparsevec index %q out of bounds 1..%d", strings.TrimSpace(raw[:colon]), dim)
		}
		valStr := strings.TrimSpace(raw[colon+1:])
		if valStr == "" || strings.ContainsRune(valStr, '_') {
			return 0, nil, fmt.Errorf("pgxexec: sparsevec value %q invalid", valStr)
		}
		cand := valStr
		hexBody := strings.TrimPrefix(strings.TrimPrefix(valStr, "+"), "-")
		if (strings.HasPrefix(hexBody, "0x") || strings.HasPrefix(hexBody, "0X")) && !strings.ContainsAny(hexBody, "pP") {
			cand += "p0"
		}
		f, err := strconv.ParseFloat(cand, 32)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, nil, fmt.Errorf("pgxexec: sparsevec value %q invalid or non-finite", valStr)
		}
		elems = append(elems, sparseElem{idx: int32(idx64 - 1), val: float32(f)})
	}
	slices.SortFunc(elems, func(a, b sparseElem) int {
		if a.idx < b.idx {
			return -1
		}
		if a.idx > b.idx {
			return 1
		}
		return 0
	})
	kept := elems[:0]
	for i, e := range elems {
		if i > 0 && e.idx == elems[i-1].idx {
			return 0, nil, fmt.Errorf("pgxexec: duplicate sparsevec index %d", e.idx+1)
		}
		if e.val != 0 {
			kept = append(kept, e)
		}
	}
	if len(kept) > sparsevecMaxNNZ {
		return 0, nil, fmt.Errorf("pgxexec: sparsevec cannot have more than %d non-zero elements (got %d)", sparsevecMaxNNZ, len(kept))
	}
	return dim, kept, nil
}

func formatSparseVector(dim int32, elems []sparseElem) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, e := range elems {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(int64(e.idx)+1, 10))
		b.WriteByte(':')
		b.WriteString(strconv.FormatFloat(float64(e.val), 'g', -1, 32))
	}
	b.WriteString("}/")
	b.WriteString(strconv.FormatInt(int64(dim), 10))
	return b.String()
}

func (sparsevecCodec) PlanScan(_ *pgtype.Map, _ uint32, format int16, target any) pgtype.ScanPlan {
	if format != pgtype.BinaryFormatCode && format != pgtype.TextFormatCode {
		return nil
	}
	switch target.(type) {
	case *qt.SparseVector, *qt.Null[qt.SparseVector], *string, sql.Scanner:
		return sparsevecScanPlan{format: format}
	}
	return nil
}

type sparsevecScanPlan struct{ format int16 }

func (p sparsevecScanPlan) Scan(src []byte, target any) error {
	if src == nil {
		switch dst := target.(type) {
		case *qt.SparseVector:
			return errors.New("pgxexec: cannot scan NULL into qt.SparseVector (use qt.Null[qt.SparseVector])")
		case *qt.Null[qt.SparseVector]:
			*dst = qt.Null[qt.SparseVector]{}
		case *string:
			return errors.New("pgxexec: cannot scan NULL into *string")
		case sql.Scanner:
			return dst.Scan(nil)
		}
		return nil
	}
	sv, err := decodeSparseVector(p.format, src)
	if err != nil {
		return err
	}
	switch dst := target.(type) {
	case *qt.SparseVector:
		*dst = sv
	case *qt.Null[qt.SparseVector]:
		*dst = qt.Some(sv)
	case *string:
		*dst = string(sv)
	case sql.Scanner:
		return dst.Scan(string(sv))
	}
	return nil
}

func (sparsevecCodec) DecodeDatabaseSQLValue(_ *pgtype.Map, _ uint32, format int16, src []byte) (driver.Value, error) {
	if src == nil {
		return nil, nil
	}
	sv, err := decodeSparseVector(format, src)
	if err != nil {
		return nil, err
	}
	return string(sv), nil
}

func (sparsevecCodec) DecodeValue(_ *pgtype.Map, _ uint32, format int16, src []byte) (any, error) {
	if src == nil {
		return nil, nil
	}
	return decodeSparseVector(format, src)
}

func decodeSparseVector(format int16, src []byte) (qt.SparseVector, error) {
	if format == pgtype.TextFormatCode {
		dim, elems, err := parseSparseVector(string(src))
		if err != nil {
			return "", err
		}
		return qt.SparseVector(formatSparseVector(dim, elems)), nil
	}
	if format != pgtype.BinaryFormatCode {
		return "", fmt.Errorf("pgxexec: unsupported sparsevec format %d", format)
	}
	if len(src) < 12 {
		return "", fmt.Errorf("pgxexec: sparsevec binary payload too short (%d bytes)", len(src))
	}
	dim := int32(binary.BigEndian.Uint32(src[0:4]))
	nnz := int32(binary.BigEndian.Uint32(src[4:8]))
	unused := int32(binary.BigEndian.Uint32(src[8:12]))
	if unused != 0 {
		return "", fmt.Errorf("pgxexec: sparsevec binary non-zero unused header %d", unused)
	}
	if dim < 1 || dim > sparsevecMaxDim {
		return "", fmt.Errorf("pgxexec: sparsevec binary dimension %d out of range", dim)
	}
	if nnz < 0 || nnz > sparsevecMaxNNZ || nnz > dim {
		return "", fmt.Errorf("pgxexec: sparsevec binary nnz %d out of range", nnz)
	}
	if len(src) != 12+8*int(nnz) {
		return "", fmt.Errorf("pgxexec: sparsevec binary length %d does not match nnz %d", len(src), nnz)
	}
	elems := make([]sparseElem, nnz)
	valsOff := 12 + 4*int(nnz)
	prevIdx := int32(-1)
	for i := range int(nnz) {
		idx := int32(binary.BigEndian.Uint32(src[12+4*i : 16+4*i]))
		if idx <= prevIdx || idx >= dim {
			return "", fmt.Errorf("pgxexec: sparsevec binary index %d invalid or out of order", idx)
		}
		prevIdx = idx
		f := math.Float32frombits(binary.BigEndian.Uint32(src[valsOff+4*i : valsOff+4+4*i]))
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return "", fmt.Errorf("pgxexec: sparsevec element %d: non-finite binary value not allowed", i)
		}
		elems[i] = sparseElem{idx: idx, val: f}
	}
	return qt.SparseVector(formatSparseVector(dim, elems)), nil
}

// RegisterSparseVectorType registers pgvector's sparsevec (and optional
// sparsevec[]) OIDs with binary+text support on m. LoadTypes calls this
// automatically when installed.
func RegisterSparseVectorType(m *pgtype.Map, oid, arrayOID uint32) {
	if m == nil || oid == 0 {
		return
	}
	registerSparseVectorWithArray(m, "sparsevec", oid, arrayOID)
}

func registerSparseVectorWithArray(m *pgtype.Map, name string, oid, arrayOID uint32) {
	el, ok := m.TypeForOID(oid)
	if !ok {
		el = &pgtype.Type{Name: name, OID: oid, Codec: sparsevecCodec{}}
		m.RegisterType(el)
		m.RegisterDefaultPgType(qt.SparseVector(""), name)
	}
	if arrayOID != 0 {
		registerArray(m, name, el, arrayOID)
		m.RegisterDefaultPgType([]qt.SparseVector{}, "_"+name)
	}
}
