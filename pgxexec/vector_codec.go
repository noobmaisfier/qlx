package pgxexec

import (
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

const pgvectorMaxDim = 16000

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
