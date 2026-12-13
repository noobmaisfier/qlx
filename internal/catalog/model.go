// Package catalog reads the PostgreSQL system catalogs into a schema model
// and serializes it as schema.lock. The server is the only source of truth:
// there is no DDL parser here, so nothing can fall behind the grammar.
package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

// Column is one table column.
type Column struct {
	Num        int    `json:"num"`
	Name       string `json:"name"`
	TypeOID    uint32 `json:"type_oid"`
	TypeName   string `json:"type_name"`
	NotNull    bool   `json:"not_null"` // NOT VALID not-null constraints count as nullable
	HasDefault bool   `json:"has_default"`
	Identity   string `json:"identity"`  // "", "a" (ALWAYS), "d" (BY DEFAULT)
	Generated  string `json:"generated"` // "", "s" (stored), "v" (virtual, PostgreSQL 18)
	// Updatable is set on view columns only: pg_column_is_updatable(view, column,
	// true), so an INSERT or UPDATE through the view may assign it.
	Updatable bool `json:"updatable,omitempty"`
}

// Constraint is a primary key, unique, foreign key or exclusion constraint.
type Constraint struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"` // p, u, f, x
	Columns    []string `json:"columns"`
	RefSchema  string   `json:"ref_schema,omitempty"`
	RefTable   string   `json:"ref_table,omitempty"`
	RefColumns []string `json:"ref_columns,omitempty"`
}

// Table is a table, partitioned table, view, materialized view or foreign table.
type Table struct {
	Schema      string       `json:"schema"`
	Name        string       `json:"name"`
	Kind        string       `json:"kind"` // r, p, v, m, f
	Columns     []Column     `json:"columns"`
	PrimaryKey  []string     `json:"primary_key"`
	Constraints []Constraint `json:"constraints"`
	Fingerprint string       `json:"fingerprint"`
	// Updatable is set on views only: pg_relation_is_updatable(view, true), the
	// events an automatically updatable view (or one with INSTEAD OF triggers)
	// accepts: 4 UPDATE, 8 INSERT, 16 DELETE. A materialized view never is.
	Updatable int `json:"updatable,omitempty"`
}

// CanInsert reports whether rows can be inserted into the relation: a table, or
// a view that accepts INSERT.
func (t Table) CanInsert() bool {
	if t.Kind == "v" {
		return t.Updatable&8 != 0
	}
	return t.Kind != "m"
}

// CanUpdate reports whether rows can be updated: a table, or a view that
// accepts UPDATE.
func (t Table) CanUpdate() bool {
	if t.Kind == "v" {
		return t.Updatable&4 != 0
	}
	return t.Kind != "m"
}

// ReadOnly reports whether the relation can be neither inserted into nor
// updated: a materialized view, or a view that is not updatable.
func (t Table) ReadOnly() bool { return !t.CanInsert() && !t.CanUpdate() }

// Type is a pg_type row reachable from the included tables and functions.
// OIDs are the server's internal identity for joins within one database; the
// fingerprint never hashes them, it hashes the resolved schema-qualified
// names (and each type's kind/state) instead, so a lock verifies against a
// database where the same objects have different OIDs.
type Type struct {
	OID          uint32 `json:"oid"`
	Schema       string `json:"schema"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`     // typtype: b base, d domain, e enum, r range, m multirange, c composite
	Category     string `json:"category"` // typcategory: A array, ...
	Elem         uint32 `json:"elem"`
	Base         uint32 `json:"base"`          // domain base type
	RangeSubtype uint32 `json:"range_subtype"` // for ranges
	MultiOf      uint32 `json:"multi_of"`      // for multiranges: the range type
	Extension    string `json:"extension,omitempty"`
}

// Enum lists the labels of an enum type in sort order.
type Enum struct {
	TypeOID uint32   `json:"type_oid"`
	Labels  []string `json:"labels"`
}

// Func is a user-defined function or procedure.
type Func struct {
	Schema      string   `json:"schema"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"` // f function, p procedure
	ArgTypes    []uint32 `json:"arg_types"`
	ArgNames    []string `json:"arg_names"`
	ArgModes    []string `json:"arg_modes"` // empty when all IN
	ReturnType  uint32   `json:"return_type"`
	ReturnsSet  bool     `json:"returns_set"`
	Strict      bool     `json:"strict"`
	Volatility  string   `json:"volatility"` // i, s, v
	HasVariadic bool     `json:"has_variadic"`
	HasDefaults bool     `json:"has_defaults"`
	// AllArgTypes lists every argument, IN and OUT, in order (proallargtypes);
	// ArgNames and ArgModes follow the same order. Empty when all are IN, then
	// ArgTypes is the whole list.
	AllArgTypes []uint32 `json:"all_arg_types,omitempty"`
	// Defaults is how many trailing IN arguments have a default (pronargdefaults).
	Defaults int `json:"defaults,omitempty"`
	// VariadicType is the element type of the VARIADIC argument, 0 when none.
	VariadicType uint32 `json:"variadic_type,omitempty"`
}

// Schema is the whole model; it is what schema.lock stores.
type Schema struct {
	Version int `json:"server_version_num"`
	// FingerprintVersion selects the fingerprint algorithm (see
	// FingerprintSQL in load.go). Omitempty keeps a
	// pre-versioning lock (version 0 here) byte-identical when re-hashed, so
	// ParseLock can still verify old locks; ParseLock then marks them 1.
	FingerprintVersion int      `json:"fingerprint_version,omitempty"`
	Schemas            []string `json:"schemas"`
	Tables             []Table  `json:"tables"`
	Types              []Type   `json:"types"`
	Enums              []Enum   `json:"enums"`
	Funcs              []Func   `json:"funcs"`
	Hash               string   `json:"hash"`
}

// Major is the PostgreSQL major version the schema was read from.
func (s *Schema) Major() int { return s.Version / 10000 }

// TypeByOID looks a type up.
func (s *Schema) TypeByOID(oid uint32) (Type, bool) {
	for _, t := range s.Types {
		if t.OID == oid {
			return t, true
		}
	}
	return Type{}, false
}

// EnumDrift lists the enums whose labels differ between a lock schema and
// a live schema, keyed by schema-qualified enum name. Table fingerprints
// cover the labels of enums used by columns through their whole type graph
// (domain base, array element, range/multirange subtype, composite field),
// but an enum reachable only from a function signature moves no
// fingerprint, so verify compares the label lists themselves.
// It compares lock -> live only: an enum that exists in the database but not
// in the lock is not reported here, the caller adds that reverse presence
// check (cmdVerify does, for tables and enums alike). Labels compare in
// recorded (enumsortorder) sequence.
func EnumDrift(lock, live *Schema) []string {
	nameOf := func(s *Schema) map[uint32]string {
		m := make(map[uint32]string, len(s.Types))
		for _, t := range s.Types {
			m[t.OID] = FingerprintKey(t.Schema, t.Name)
		}
		return m
	}
	liveNames := nameOf(live)
	have := make(map[string][]string, len(live.Enums))
	for _, e := range live.Enums {
		if name, ok := liveNames[e.TypeOID]; ok {
			have[name] = e.Labels
		}
	}
	lockNames := nameOf(lock)
	var bad []string
	for _, e := range lock.Enums {
		name, ok := lockNames[e.TypeOID]
		if !ok {
			continue // unnamed in the lock's types: nothing to key the drift on
		}
		got, ok := have[name]
		switch {
		case !ok:
			bad = append(bad, name+": enum missing from the database")
		case len(got) != len(e.Labels):
			bad = append(bad, name+": enum labels changed")
		default:
			for i := range got {
				if got[i] != e.Labels[i] {
					bad = append(bad, name+": enum labels changed")
					break
				}
			}
		}
	}
	sort.Strings(bad)
	return bad
}

// EnumByOID returns the labels of an enum type.
func (s *Schema) EnumByOID(oid uint32) (Enum, bool) {
	for _, e := range s.Enums {
		if e.TypeOID == oid {
			return e, true
		}
	}
	return Enum{}, false
}

// Normalize sorts everything into a canonical order so output is stable.
func (s *Schema) Normalize() {
	sort.Strings(s.Schemas)
	sort.Slice(s.Tables, func(i, j int) bool {
		a, b := s.Tables[i], s.Tables[j]
		return a.Schema+"."+a.Name < b.Schema+"."+b.Name
	})
	for i := range s.Tables {
		t := &s.Tables[i]
		sort.Slice(t.Columns, func(a, b int) bool { return t.Columns[a].Num < t.Columns[b].Num })
		sort.Slice(t.Constraints, func(a, b int) bool { return t.Constraints[a].Name < t.Constraints[b].Name })
	}
	sort.Slice(s.Types, func(i, j int) bool { return s.Types[i].OID < s.Types[j].OID })
	sort.Slice(s.Enums, func(i, j int) bool { return s.Enums[i].TypeOID < s.Enums[j].TypeOID })
	sort.Slice(s.Funcs, func(i, j int) bool {
		a, b := s.Funcs[i], s.Funcs[j]
		ka := fmt.Sprintf("%s.%s.%v", a.Schema, a.Name, a.ArgTypes)
		kb := fmt.Sprintf("%s.%s.%v", b.Schema, b.Name, b.ArgTypes)
		return ka < kb
	})
}

// Lock renders the canonical schema.lock: sorted, indented JSON that ends in a
// hash of everything before it. Equal schemas give byte-equal files.
func (s *Schema) Lock() ([]byte, error) {
	cp := *s
	cp.Normalize()
	cp.Hash = ""
	body, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	cp.Hash = hex.EncodeToString(sum[:])
	out, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// ParseLock reads a schema.lock and verifies its hash.
func ParseLock(data []byte) (*Schema, error) {
	var s Schema
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("schema.lock: %w", err)
	}
	want := s.Hash
	canon, err := s.Lock()
	if err != nil {
		return nil, err
	}
	var back Schema
	_ = json.Unmarshal(canon, &back)
	if back.Hash != want {
		return nil, fmt.Errorf("schema.lock: hash mismatch (edited by hand?): file says %s, content hashes to %s", want, back.Hash)
	}
	// A lock written before fingerprint versioning has no fingerprint_version
	// field (0): its fingerprints were computed with the old algorithm. The
	// hash above was validated with the field as-is (0 is omitted by
	// omitempty, so the canonical body matches the old lock byte for byte);
	// only now mark it version 1 in memory, so codegen can refuse it and
	// force a clean live regeneration instead of emitting an unverifiable
	// Spec.
	if s.FingerprintVersion == 0 {
		s.FingerprintVersion = 1
	}
	return &s, nil
}

// Seal computes the schema's hash and returns the canonical lock file together
// with the schema as ParseLock would read it back (Hash filled in).
//
// A hand-built schema has version 0 (no fingerprint_version field): sealing
// it as-is would produce a lock ParseLock marks legacy v1, which codegen
// then refuses — while the original in-memory schema (version 0) generates
// fine. So a version-0 schema is stamped with the current version on a
// shallow copy before marshaling (the caller's schema is not mutated), and
// the sealed copy round-trips as the current version.
func Seal(s *Schema) ([]byte, *Schema, error) {
	src := s
	if s.FingerprintVersion == 0 {
		cp := *s
		cp.FingerprintVersion = FingerprintVersionCurrent
		src = &cp
	}
	lock, err := src.Lock()
	if err != nil {
		return nil, nil, err
	}
	back, err := ParseLock(lock)
	if err != nil {
		return nil, nil, err
	}
	return lock, back, nil
}
