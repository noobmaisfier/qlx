// Package catalog reads the PostgreSQL system catalogs into a schema model
// and serializes it as schema.lock. The server is the only source of truth:
// there is no DDL parser here, so nothing can fall behind the grammar.
package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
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

// TableDrift lists column, constraint, primary-key, kind and updatability
// differences between two versions of the same table (locked vs live).
func TableDrift(lock, live Table) []string {
	var diffs []string
	if lock.Kind != live.Kind {
		diffs = append(diffs, fmt.Sprintf("kind %s -> %s", lock.Kind, live.Kind))
	}
	if lock.Updatable != live.Updatable {
		diffs = append(diffs, fmt.Sprintf("updatable %d -> %d", lock.Updatable, live.Updatable))
	}
	if !slices.Equal(lock.PrimaryKey, live.PrimaryKey) {
		diffs = append(diffs, fmt.Sprintf("primary_key %v -> %v", lock.PrimaryKey, live.PrimaryKey))
	}
	lockCols := make(map[string]Column, len(lock.Columns))
	for _, c := range lock.Columns {
		lockCols[c.Name] = c
	}
	liveCols := make(map[string]Column, len(live.Columns))
	for _, c := range live.Columns {
		liveCols[c.Name] = c
	}
	var colNames []string
	for name := range lockCols {
		colNames = append(colNames, name)
	}
	for name := range liveCols {
		if _, ok := lockCols[name]; !ok {
			colNames = append(colNames, name)
		}
	}
	sort.Strings(colNames)
	orderSame := len(lock.Columns) == len(live.Columns)
	if orderSame {
		for i := range lock.Columns {
			if lock.Columns[i].Name != live.Columns[i].Name {
				orderSame = false
				break
			}
		}
	}
	for _, name := range colNames {
		a, okA := lockCols[name]
		b, okB := liveCols[name]
		switch {
		case !okB:
			diffs = append(diffs, fmt.Sprintf("column %q removed", name))
		case !okA:
			diffs = append(diffs, fmt.Sprintf("column %q added (%s)", name, b.TypeName))
		default:
			var ch []string
			if a.TypeName != b.TypeName {
				ch = append(ch, fmt.Sprintf("type %s -> %s", a.TypeName, b.TypeName))
			}
			if a.NotNull != b.NotNull {
				ch = append(ch, fmt.Sprintf("not_null %t -> %t", a.NotNull, b.NotNull))
			}
			if a.HasDefault != b.HasDefault {
				ch = append(ch, fmt.Sprintf("has_default %t -> %t", a.HasDefault, b.HasDefault))
			}
			if a.Identity != b.Identity {
				ch = append(ch, fmt.Sprintf("identity %q -> %q", a.Identity, b.Identity))
			}
			if a.Generated != b.Generated {
				ch = append(ch, fmt.Sprintf("generated %q -> %q", a.Generated, b.Generated))
			}
			if a.Updatable != b.Updatable {
				ch = append(ch, fmt.Sprintf("updatable %t -> %t", a.Updatable, b.Updatable))
			}
			if len(ch) > 0 {
				diffs = append(diffs, fmt.Sprintf("column %q (%s)", name, strings.Join(ch, ", ")))
			}
		}
	}
	if !orderSame && len(lock.Columns) == len(live.Columns) && len(diffs) == 0 {
		diffs = append(diffs, "column order changed")
	}
	lockCons := make(map[string]Constraint, len(lock.Constraints))
	for _, c := range lock.Constraints {
		lockCons[c.Name] = c
	}
	liveCons := make(map[string]Constraint, len(live.Constraints))
	for _, c := range live.Constraints {
		liveCons[c.Name] = c
	}
	var conNames []string
	for name := range lockCons {
		conNames = append(conNames, name)
	}
	for name := range liveCons {
		if _, ok := lockCons[name]; !ok {
			conNames = append(conNames, name)
		}
	}
	sort.Strings(conNames)
	for _, name := range conNames {
		a, okA := lockCons[name]
		b, okB := liveCons[name]
		switch {
		case !okB:
			diffs = append(diffs, fmt.Sprintf("constraint %q removed", name))
		case !okA:
			diffs = append(diffs, fmt.Sprintf("constraint %q added", name))
		case a.Type != b.Type || !slices.Equal(a.Columns, b.Columns) ||
			a.RefSchema != b.RefSchema || a.RefTable != b.RefTable || !slices.Equal(a.RefColumns, b.RefColumns):
			diffs = append(diffs, fmt.Sprintf("constraint %q changed", name))
		}
	}
	return diffs
}

// EnumDrift lists the enums whose labels differ between a lock schema and
// a live schema, keyed by schema-qualified enum name. Table fingerprints
// cover the labels of enums used by columns through their whole type graph
// (domain base, array element, range/multirange subtype, composite field),
// but an enum reachable only from a function signature moves no
// fingerprint, so verify compares the label lists themselves.
// It compares lock -> live only: an enum that exists in the database but not
// in the lock is not reported here, the caller adds that reverse presence
// check (cmdVerify does, for tables and — via SchemaEnumNames, which lists
// every enum in the requested schemas, reachable or not — for enums alike).
// Labels compare in recorded (enumsortorder) sequence. A lock enum whose
// OID has no entry in the lock's Types is reported (as an unnamed oid):
// it carries labels the comparison cannot key by name, and silently
// skipping it would let those labels drift unseen.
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
			bad = append(bad, fmt.Sprintf("oid %d: enum in schema.lock has no type entry", e.TypeOID))
			continue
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
	// An enum with no labels in the lock (no Enums row — loadSQL groups
	// pg_enum, so an empty enum has none) whose type entry the live
	// schema lists with labels has gained its first label unseen; and a
	// lock enum type the live schema no longer lists at all is missing.
	liveTypeNames := make(map[string]bool, len(liveNames))
	for _, n := range liveNames {
		liveTypeNames[n] = true
	}
	lockRecorded := make(map[string]bool, len(lock.Enums))
	for _, e := range lock.Enums {
		if n, ok := lockNames[e.TypeOID]; ok {
			lockRecorded[n] = true
		}
	}
	for _, ty := range lock.Types {
		if ty.Kind != "e" {
			continue
		}
		name := FingerprintKey(ty.Schema, ty.Name)
		if lockRecorded[name] {
			continue // compared label-for-label above
		}
		if !liveTypeNames[name] {
			bad = append(bad, name+": enum missing from the database")
			continue
		}
		if labels, ok := have[name]; ok && len(labels) > 0 {
			bad = append(bad, name+": enum labels changed")
		}
	}
	sort.Strings(bad)
	return bad
}

// FuncDrift lists user functions whose identity or generated-relevant
// signature differs between a lock schema and a live schema, in both
// directions. Functions move no table fingerprint, so verify compares
// them directly: identity is schema, name and argument type names;
// the compared form adds kind, return type, modes, strictness,
// volatility, set-returning, variadic/defaults facts and argument
// names. Types resolve through each side's own Types by name, never by
// OID, so a recreated type (new OID, same qualified name) is not drift.
// The function body is not stored in either schema and is not compared.
func FuncDrift(lock, live *Schema) []string {
	canon := func(s *Schema) map[string]string {
		out := make(map[string]string, len(s.Funcs))
		lp := func(b *strings.Builder, v string) {
			fmt.Fprintf(b, "%d:%s;", len(v), v)
		}
		for _, f := range s.Funcs {
			typeName := func(oid uint32) string {
				if oid == 0 {
					return ""
				}
				if t, ok := s.TypeByOID(oid); ok {
					return FingerprintKey(t.Schema, t.Name)
				}
				return fmt.Sprintf("#%d", oid)
			}
			// PostgreSQL identifies overloads by (schema, name, proargtypes),
			// i.e. IN/INOUT/VARIADIC arguments (ArgTypes), never AllArgTypes
			// (which includes OUT/TABLE parameters). Two overloads such as
			// g(int, OUT text) and g(int, text) coexist and must not
			// collide on id; AllArgTypes and ArgModes stay in body so any
			// change to OUT/TABLE parameters is still reported as changed.
			var id, body strings.Builder
			lp(&id, FingerprintKey(f.Schema, f.Name))
			lp(&id, fmt.Sprintf("%d", len(f.ArgTypes)))
			for _, oid := range f.ArgTypes {
				lp(&id, typeName(oid))
			}
			argOIDs := f.AllArgTypes
			if len(argOIDs) == 0 {
				argOIDs = f.ArgTypes
			}
			lp(&body, f.Kind)
			lp(&body, typeName(f.ReturnType))
			lp(&body, typeName(f.VariadicType))
			for i, oid := range argOIDs {
				lp(&body, typeName(oid))
				mode := "i"
				if i < len(f.ArgModes) && f.ArgModes[i] != "" {
					mode = f.ArgModes[i]
				}
				lp(&body, mode)
			}
			for _, n := range f.ArgNames {
				lp(&body, n)
			}
			fmt.Fprintf(&body, "%t;%t;%t;%s;%t;%t;%d;", f.ReturnsSet, f.Strict, f.HasVariadic, f.Volatility, f.HasDefaults, len(argOIDs) > 0 && f.Defaults > 0, f.Defaults)
			out[id.String()] = body.String()
		}
		return out
	}
	locked := canon(lock)
	have := canon(live)
	var bad []string
	for id, want := range locked {
		got, ok := have[id]
		switch {
		case !ok:
			bad = append(bad, id+": function missing from the database")
		case got != want:
			bad = append(bad, id+": function changed")
		}
	}
	for id := range have {
		if _, ok := locked[id]; !ok {
			bad = append(bad, id+": function not in schema.lock")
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
	// Sort by the injective fingerprint key, not "schema.table": the
	// concatenation reads the same for ("a.b", "c") and ("a", "b.c"), so
	// two distinct relations compared equal and their relative order was
	// whatever the input happened to be. For ordinary (dot-free) names
	// the key is exactly "schema.table", so the order is unchanged.
	sort.Slice(s.Tables, func(i, j int) bool {
		a, b := s.Tables[i], s.Tables[j]
		return FingerprintKey(a.Schema, a.Name) < FingerprintKey(b.Schema, b.Name)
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
		ka := fmt.Sprintf("%s.%v", FingerprintKey(a.Schema, a.Name), a.ArgTypes)
		kb := fmt.Sprintf("%s.%v", FingerprintKey(b.Schema, b.Name), b.ArgTypes)
		return ka < kb
	})
}

// Lock renders the canonical schema.lock: sorted, indented JSON that ends in a
// hash of everything before it. Equal schemas give byte-equal files.
func (s *Schema) Lock() ([]byte, error) {
	cp := *s
	cp.Schemas = slices.Clone(s.Schemas)
	cp.Tables = make([]Table, len(s.Tables))
	for i, t := range s.Tables {
		t.Columns = slices.Clone(t.Columns)
		t.Constraints = slices.Clone(t.Constraints)
		cp.Tables[i] = t
	}
	cp.Types = slices.Clone(s.Types)
	cp.Enums = slices.Clone(s.Enums)
	cp.Funcs = slices.Clone(s.Funcs)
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
