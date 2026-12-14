package pgxexec

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

// ltreeBinaryVersion is the 1-byte protocol version prefix PostgreSQL's
// ltree_send / lquery_send / ltxtq_send emit ahead of the UTF-8 text payload.
const ltreeBinaryVersion byte = 1

// ltreeCodec encodes and decodes PostgreSQL's ltree, lquery and ltxtquery types
// in both text and binary formats, enabling binary COPY and binary []qt.LTree /
// []qt.LQuery array parameters via LoadTypes.
type ltreeCodec struct{ name string }

func (ltreeCodec) FormatSupported(format int16) bool {
	return format == pgtype.BinaryFormatCode || format == pgtype.TextFormatCode
}

func (ltreeCodec) PreferredFormat() int16 { return pgtype.BinaryFormatCode }

func (c ltreeCodec) PlanEncode(_ *pgtype.Map, _ uint32, format int16, value any) pgtype.EncodePlan {
	if format != pgtype.BinaryFormatCode && format != pgtype.TextFormatCode {
		return nil
	}
	switch value.(type) {
	case string, *string,
		qt.LTree, *qt.LTree, qt.Null[qt.LTree], *qt.Null[qt.LTree],
		qt.LQuery, *qt.LQuery, qt.Null[qt.LQuery], *qt.Null[qt.LQuery],
		qt.LTxtQuery, *qt.LTxtQuery, qt.Null[qt.LTxtQuery], *qt.Null[qt.LTxtQuery]:
		return ltreeEncodePlan{name: c.name, format: format}
	}
	return nil
}

type ltreeEncodePlan struct {
	name   string
	format int16
}

func (p ltreeEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	s, isNull, err := extractLTreeText(p.name, value)
	if err != nil {
		return nil, err
	}
	if isNull {
		return nil, nil
	}
	if p.format == pgtype.BinaryFormatCode {
		buf = append(buf, ltreeBinaryVersion)
	}
	return append(buf, s...), nil
}

func extractLTreeText(typeName string, value any) (string, bool, error) {
	switch v := value.(type) {
	case nil:
		return "", true, nil
	case string:
		return v, false, nil
	case *string:
		if v == nil {
			return "", true, nil
		}
		return *v, false, nil
	case qt.LTree:
		return string(v), false, nil
	case *qt.LTree:
		if v == nil {
			return "", true, nil
		}
		return string(*v), false, nil
	case qt.Null[qt.LTree]:
		if !v.Valid {
			return "", true, nil
		}
		return string(v.V), false, nil
	case *qt.Null[qt.LTree]:
		if v == nil || !v.Valid {
			return "", true, nil
		}
		return string(v.V), false, nil
	case qt.LQuery:
		return string(v), false, nil
	case *qt.LQuery:
		if v == nil {
			return "", true, nil
		}
		return string(*v), false, nil
	case qt.Null[qt.LQuery]:
		if !v.Valid {
			return "", true, nil
		}
		return string(v.V), false, nil
	case *qt.Null[qt.LQuery]:
		if v == nil || !v.Valid {
			return "", true, nil
		}
		return string(v.V), false, nil
	case qt.LTxtQuery:
		return string(v), false, nil
	case *qt.LTxtQuery:
		if v == nil {
			return "", true, nil
		}
		return string(*v), false, nil
	case qt.Null[qt.LTxtQuery]:
		if !v.Valid {
			return "", true, nil
		}
		return string(v.V), false, nil
	case *qt.Null[qt.LTxtQuery]:
		if v == nil || !v.Valid {
			return "", true, nil
		}
		return string(v.V), false, nil
	default:
		return "", false, fmt.Errorf("pgxexec: cannot encode %T as %s", value, typeName)
	}
}

func (c ltreeCodec) PlanScan(_ *pgtype.Map, _ uint32, format int16, target any) pgtype.ScanPlan {
	if format != pgtype.BinaryFormatCode && format != pgtype.TextFormatCode {
		return nil
	}
	switch target.(type) {
	case *string,
		*qt.LTree, *qt.Null[qt.LTree],
		*qt.LQuery, *qt.Null[qt.LQuery],
		*qt.LTxtQuery, *qt.Null[qt.LTxtQuery],
		sql.Scanner:
		return ltreeScanPlan{name: c.name, format: format}
	}
	return nil
}

type ltreeScanPlan struct {
	name   string
	format int16
}

func (p ltreeScanPlan) Scan(src []byte, target any) error {
	if src == nil {
		switch dst := target.(type) {
		case *qt.Null[qt.LTree]:
			*dst = qt.Null[qt.LTree]{}
		case *qt.Null[qt.LQuery]:
			*dst = qt.Null[qt.LQuery]{}
		case *qt.Null[qt.LTxtQuery]:
			*dst = qt.Null[qt.LTxtQuery]{}
		case *qt.LTree:
			return errors.New("pgxexec: cannot scan NULL into qt.LTree (use qt.Null[qt.LTree])")
		case *qt.LQuery:
			return errors.New("pgxexec: cannot scan NULL into qt.LQuery (use qt.Null[qt.LQuery])")
		case *qt.LTxtQuery:
			return errors.New("pgxexec: cannot scan NULL into qt.LTxtQuery (use qt.Null[qt.LTxtQuery])")
		case *string:
			return errors.New("pgxexec: cannot scan NULL into *string")
		case sql.Scanner:
			return dst.Scan(nil)
		}
		return nil
	}
	s, err := decodeLTreeText(p.name, p.format, src)
	if err != nil {
		return err
	}
	switch dst := target.(type) {
	case *string:
		*dst = s
	case *qt.LTree:
		*dst = qt.LTree(s)
	case *qt.Null[qt.LTree]:
		*dst = qt.Some(qt.LTree(s))
	case *qt.LQuery:
		*dst = qt.LQuery(s)
	case *qt.Null[qt.LQuery]:
		*dst = qt.Some(qt.LQuery(s))
	case *qt.LTxtQuery:
		*dst = qt.LTxtQuery(s)
	case *qt.Null[qt.LTxtQuery]:
		*dst = qt.Some(qt.LTxtQuery(s))
	case sql.Scanner:
		return dst.Scan(s)
	}
	return nil
}

func (c ltreeCodec) DecodeDatabaseSQLValue(_ *pgtype.Map, _ uint32, format int16, src []byte) (driver.Value, error) {
	if src == nil {
		return nil, nil
	}
	return decodeLTreeText(c.name, format, src)
}

func (c ltreeCodec) DecodeValue(_ *pgtype.Map, _ uint32, format int16, src []byte) (any, error) {
	if src == nil {
		return nil, nil
	}
	s, err := decodeLTreeText(c.name, format, src)
	if err != nil {
		return nil, err
	}
	switch c.name {
	case "lquery":
		return qt.LQuery(s), nil
	case "ltxtquery":
		return qt.LTxtQuery(s), nil
	default:
		return qt.LTree(s), nil
	}
}

func decodeLTreeText(typeName string, format int16, src []byte) (string, error) {
	switch format {
	case pgtype.TextFormatCode:
		return string(src), nil
	case pgtype.BinaryFormatCode:
		if len(src) < 1 || src[0] != ltreeBinaryVersion {
			return "", fmt.Errorf("pgxexec: %s binary unsupported version/header %x", typeName, src)
		}
		return string(src[1:]), nil
	default:
		return "", fmt.Errorf("pgxexec: unsupported %s format %d", typeName, format)
	}
}

// RegisterLTreeType registers PostgreSQL's ltree, lquery or ltxtquery type
// (and optional array OID) with binary+text support on m. LoadTypes calls this
// automatically when the ltree extension is installed.
func RegisterLTreeType(m *pgtype.Map, name string, oid, arrayOID uint32) {
	if m == nil || oid == 0 {
		return
	}
	if name == "" {
		name = "ltree"
	}
	registerLTreeWithArray(m, name, oid, arrayOID)
}

func registerLTreeWithArray(m *pgtype.Map, name string, oid, arrayOID uint32) {
	el, ok := m.TypeForOID(oid)
	if !ok {
		el = &pgtype.Type{Name: name, OID: oid, Codec: ltreeCodec{name: name}}
		m.RegisterType(el)
		switch name {
		case "ltree":
			m.RegisterDefaultPgType(qt.LTree(""), name)
		case "lquery":
			m.RegisterDefaultPgType(qt.LQuery(""), name)
		case "ltxtquery":
			m.RegisterDefaultPgType(qt.LTxtQuery(""), name)
		}
	}
	if arrayOID != 0 {
		registerArray(m, name, el, arrayOID)
		switch name {
		case "ltree":
			m.RegisterDefaultPgType([]qt.LTree{}, "_"+name)
		case "lquery":
			m.RegisterDefaultPgType([]qt.LQuery{}, "_"+name)
		case "ltxtquery":
			m.RegisterDefaultPgType([]qt.LTxtQuery{}, "_"+name)
		}
	}
}
