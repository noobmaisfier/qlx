// Package pgcat reads PostgreSQL's built-in functions, operators and casts
// into a ledger, merges ledgers from several server versions so each entry
// knows the version it first appeared in, and measures what the Go API covers.
package pgcat

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Fn is a pg_catalog function (or aggregate or window function).
type Fn struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"` // f function, a aggregate, w window
	Args       []string `json:"args"` // type names (pg_type.typname)
	ArgNames   []string `json:"arg_names,omitempty"`
	Ret        string   `json:"ret"`
	RetSet     bool     `json:"ret_set,omitempty"`
	Strict     bool     `json:"strict,omitempty"`
	Volatility string   `json:"volatility"` // i, s, v
	Variadic   bool     `json:"variadic,omitempty"`
	Defaults   int      `json:"defaults,omitempty"`
	OutModes   bool     `json:"out_modes,omitempty"` // has OUT / INOUT / TABLE arguments
	Outs       []Out    `json:"outs,omitempty"`      // OUT / INOUT / TABLE columns, in order
	Since      int      `json:"since,omitempty"`     // first major version seen; 0 = all versions read
	Until      int      `json:"until,omitempty"`     // first merged major that no longer has it; 0 = still there
	Schema     string   `json:"schema,omitempty"`    // owning schema; empty means pg_catalog
}

// shapeKey is the identity Diff compares across ledgers: the function's
// owning schema ("" and pg_catalog are one schema), name, argument types
// and output columns. The schema, name, both list counts and every
// argument and output name/type are length-prefixed fields, so no value or
// count can shift a field boundary: ("b:c", "d") and ("b", "c:d") are
// different shapes, and a count cannot merge into the following field's
// length. It deliberately ignores the other attributes Generate reads
// (result, volatility, strictness, argument names, version range...) so a
// change there shows up as a change of one entry; Merge uses the stricter
// mergeKey.
func (f Fn) shapeKey() string {
	var b strings.Builder
	field := func(s string) { fmt.Fprintf(&b, "%d:%s", len(s), s) }
	field(normSchema(f.Schema))
	field(f.Name)
	field(strconv.Itoa(len(f.Args)))
	for _, a := range f.Args {
		field(a)
	}
	field(strconv.Itoa(len(f.Outs)))
	for _, o := range f.Outs {
		field(o.Name)
		field(o.Type)
	}
	return b.String()
}

// mergeKey is the identity Merge groups versions by: shapeKey plus every
// attribute a wrapper is generated from (result type and kind, set-returning
// shape, strictness, volatility, variadic/out modes, owning schema,
// argument names and argument defaults), length-prefixed so no name bytes
// can shift a field boundary. The name and each argument are encoded
// separately, not via Sig(): Sig() joins arguments with commas, so
// ("a,b") and ("a", "b") would collide there, and likewise for operators
// and casts below. List counts are length-prefixed fields too, so a count
// cannot merge into the next field's length. Without the attributes, a
// function whose result or strictness changed between majors was merged
// into its first-seen form and the change was lost silently (in whichever
// order the ledgers were merged); with them it splits into one entry per
// attribute set, each with its own version range, exactly like record
// shapes — and Generate already tells same-signature shapes apart by
// version tag. On the real pgcat.json the added fields split nothing
// further: entries whose ArgNames differ already differ in OUT columns
// (TestMergeCurrentLedgerIsIdempotent). The changed tie-break encoding
// may reorder same-signature entries in Normalize; the ledger on disk is
// rewritten in that order with the same entry set.
func (f Fn) mergeKey() string {
	var b strings.Builder
	field := func(s string) {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	field(f.Name)
	field(strconv.Itoa(len(f.Args)))
	for _, a := range f.Args {
		field(a)
	}
	field(f.Ret)
	field(f.Kind)
	field(f.Volatility)
	field(normSchema(f.Schema))
	for _, v := range []bool{f.RetSet, f.Strict, f.Variadic, f.OutModes} {
		if v {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
	}
	field(strconv.Itoa(len(f.Outs)))
	for _, o := range f.Outs {
		field(o.Name)
		field(o.Type)
	}
	field(strconv.Itoa(len(f.ArgNames)))
	for _, a := range f.ArgNames {
		field(a)
	}
	field(strconv.Itoa(f.Defaults))
	return b.String()
}

// shapeKey is an operator's injective Diff identity: name and left/right
// operand types encoded with lengths so distinct signatures never collide,
// while leaving Schema out so opDelta still reports an operator's schema
// change as changed rather than removed+added.
func (o Op) shapeKey() string {
	var b strings.Builder
	for _, s := range []string{o.Name, o.Left, o.Right} {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	return b.String()
}

// mergeKey is an operator's Merge identity: its name, left and right types
// encoded separately (not via the space-joined Sig(), whose parts could
// shift into each other) plus the result type, implementing function and
// owning schema a wrapper is generated from, for the same reason as
// Fn.mergeKey.
func (o Op) mergeKey() string {
	var b strings.Builder
	for _, s := range []string{o.Name, o.Left, o.Right, o.Ret, o.Proc, normSchema(o.Schema)} {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	return b.String()
}

// shapeKey is a cast's injective Diff identity (source and target types
// encoded separately).
func (c Cast) shapeKey() string {
	var b strings.Builder
	for _, s := range []string{c.From, c.To} {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	return b.String()
}

// mergeKey is a cast's Merge identity: its source and target types encoded
// separately (not via the "->"-joined Sig()) plus its context.
func (c Cast) mergeKey() string {
	var b strings.Builder
	for _, s := range []string{c.From, c.To, c.Context} {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	return b.String()
}

// Out is one output column of a function with OUT, INOUT or TABLE arguments.
type Out struct {
	Name string `json:"name"`
	Type string `json:"type"` // pg_type.typname
}

// fnShapeID indexes known OUT shapes by signature and owning schema: the
// same signature in pg_catalog and in an extension (or in two schemas) may
// have different columns, and a shape must never be adopted across schemas.
type fnShapeID struct {
	sig, schema string
}

func shapeID(f Fn) fnShapeID { return fnShapeID{f.Sig(), normSchema(f.Schema)} }

// fnShape is one known form of a function's OUT columns and the version range
// it exists in.
type fnShape struct {
	since, until int
	outs         []Out
}

func coversVersion(since, until, v int) bool {
	return (since == 0 || since <= v) && (until == 0 || v < until)
}

func sameOuts(a, b []Out) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// shapeFor returns the one known shape that covers every version in vs. It
// reports false when a version has no shape or two versions disagree: adopting
// either form would claim columns the server may not have.
func shapeFor(shapes []fnShape, vs []int) ([]Out, bool) {
	if len(vs) == 0 {
		return nil, false
	}
	var chosen []Out
	for _, v := range vs {
		var at []Out
		for _, s := range shapes {
			if !coversVersion(s.since, s.until, v) {
				continue
			}
			if at != nil && !sameOuts(at, s.outs) {
				return nil, false
			}
			at = s.outs
		}
		if at == nil {
			return nil, false
		}
		if chosen != nil && !sameOuts(chosen, at) {
			return nil, false
		}
		chosen = at
	}
	return chosen, true
}

// Sig is the identity of a function: name and argument types.
func (f Fn) Sig() string { return f.Name + "(" + strings.Join(f.Args, ",") + ")" }

// Op is a pg_catalog operator.
type Op struct {
	Name   string `json:"name"`
	Left   string `json:"left,omitempty"` // "" for a prefix operator
	Right  string `json:"right"`
	Ret    string `json:"ret"`
	Proc   string `json:"proc"`
	Since  int    `json:"since,omitempty"`
	Until  int    `json:"until,omitempty"`
	Schema string `json:"schema,omitempty"` // owning schema; empty means pg_catalog
}

// Sig is the identity of an operator.
func (o Op) Sig() string { return o.Left + " " + o.Name + " " + o.Right }

// Cast is a pg_cast entry.
type Cast struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Context string `json:"context"` // i implicit, a assignment, e explicit
	Since   int    `json:"since,omitempty"`
	Until   int    `json:"until,omitempty"`
}

// Sig is the identity of a cast.
func (c Cast) Sig() string { return c.From + "->" + c.To }

// Ledger is the content of a pgcat file.
type Ledger struct {
	// Extension names the extension this ledger describes ("" for the
	// built-in catalog); Schema is where the extension installed itself.
	Extension string `json:"extension,omitempty"`
	Schema    string `json:"schema,omitempty"`
	Versions  []int  `json:"versions"` // server majors merged into this ledger
	Funcs     []Fn   `json:"funcs"`
	Ops       []Op   `json:"ops"`
	Casts     []Cast `json:"casts"`

	// err records a conflict Merge found but cannot return: Merge keeps its
	// signature for existing callers, so it stores the error here and Marshal
	// refuses to write the ledger while it is set.
	err error
}

// Err reports a conflict recorded by Merge, such as two different extension
// identities in one merge.
func (l *Ledger) Err() error { return l.err }

// normalizeSort stably sorts one entry list by signature, then mergeKey,
// then version range: the shared comparator behind Normalize.
func normalizeSort[T any](s []T, sig func(T) string, key func(T) string, since func(T) int, until func(T) int) {
	slices.SortStableFunc(s, func(a, b T) int {
		if c := cmp.Compare(sig(a), sig(b)); c != 0 {
			return c
		}
		if c := cmp.Compare(key(a), key(b)); c != 0 {
			return c
		}
		if c := cmp.Compare(since(a), since(b)); c != 0 {
			return c
		}
		return cmp.Compare(until(a), until(b))
	})
}

// Normalize sorts the ledger into a canonical order.
func (l *Ledger) Normalize() {
	sort.Ints(l.Versions)
	normalizeSort(l.Funcs, Fn.Sig, Fn.mergeKey, func(f Fn) int { return f.Since }, func(f Fn) int { return f.Until })
	normalizeSort(l.Ops, Op.Sig, Op.mergeKey, func(o Op) int { return o.Since }, func(o Op) int { return o.Until })
	normalizeSort(l.Casts, Cast.Sig, Cast.mergeKey, func(c Cast) int { return c.Since }, func(c Cast) int { return c.Until })
}

// Marshal renders the canonical JSON. It refuses a ledger whose Merge
// recorded a conflict (two extension identities), so the mixed ledger is
// never written.
func (l *Ledger) Marshal() ([]byte, error) {
	if l.err != nil {
		return nil, l.err
	}
	l.Normalize()
	b, err := json.MarshalIndent(l, "", " ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Parse reads a ledger.
func Parse(data []byte) (*Ledger, error) {
	var l Ledger
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("pgcat ledger: %w", err)
	}
	return &l, nil
}

// Merge combines ledgers read from different server versions. For every entry
// it records where the entry lives:
//
//	Since  the lowest merged version that has it, or 0 when the lowest merged
//	       version does too (so adding an older server later rewrites nothing);
//	Until  the first merged version above its last appearance that lacks it,
//	       or 0 when the newest merged version still has it.
//
// An entry is "present in version v" when some input ledger lists v among its
// Versions and the entry's own Since/Until (a merged ledger can be merged
// again) include v. Until can only be as precise as the versions you merge:
// with ledgers for 16, 18 and 19, a function that left in 17 is reported as
// removed in 18, so extract every major you target.
//
// A Since/Until pair is one contiguous range, so an entry present in 16
// and 19 but absent in 18 cannot be one entry: Merge emits one entry per
// contiguous run of present versions (for ledgers 16/17/18/19 merged,
// {0,18} and {19,0}; with only 16 and 19 merged, {0,19} and {19,0}). The
// runs carry the same signature and are told apart by their ranges,
// exactly like record shapes; merging the result again re-derives the
// same runs (or joins them, when the missing ledger arrives).
//
// Entries are grouped by mergeKey, not by signature alone: a function (or
// operator, or cast) whose result, kind, strictness, volatility or schema
// changed between majors splits into one entry per attribute set, each
// with its own range, instead of silently keeping the first-seen form.
//
// All ledgers must describe the same extension in the same schema (or all
// the built-in catalog): mixing two extension identities — different names,
// or the same name installed under different schemas — records an error on
// the result (see Err) that Marshal refuses to write.
func Merge(ledgers ...*Ledger) *Ledger {
	out := &Ledger{}
	have := map[int]bool{}
	for i, l := range ledgers {
		// One ledger describes one extension (or the built-in catalog): two
		// identities cannot be merged into one file without mislabelling the
		// entries of one of them. Record the conflict; Marshal reports it.
		if l.err != nil && out.err == nil {
			out.err = l.err
		}
		if i == 0 {
			out.Extension, out.Schema = l.Extension, l.Schema
		} else if out.err == nil && (l.Extension != out.Extension ||
			(out.Schema != "" && l.Schema != "" && l.Schema != out.Schema)) {
			// An empty Schema on either side is "unknown" (ledgers from
			// before the field existed), not a conflicting schema.
			out.err = fmt.Errorf("pgcat merge: ledgers of different extensions: %q (schema %q) and %q (schema %q)", out.Extension, out.Schema, l.Extension, l.Schema)
			out.Extension, out.Schema = "", ""
		} else if out.err == nil && out.Schema == "" {
			out.Schema = l.Schema
		}
		for _, v := range l.Versions {
			have[v] = true
		}
	}
	for v := range have {
		out.Versions = append(out.Versions, v)
	}
	sort.Ints(out.Versions)

	// presence lists the versions of l in which an entry with this own
	// since/until exists.
	presence := func(l *Ledger, since, until int) []int {
		var vs []int
		for _, v := range l.Versions {
			if v >= since && (until == 0 || v < until) {
				vs = append(vs, v)
			}
		}
		return vs
	}
	// runs gives one [since, until] pair per maximal run of consecutive
	// (in the merged version list) present versions. A hole yields two
	// entries instead of one range that falsely covers it. An entry
	// present in none of the merged versions yields no runs and is
	// dropped by the caller: its own range covers none of its ledger's
	// versions, which an extraction or a previously merged ledger never
	// produces — inventing a span for it would claim presence the entry
	// itself denies.
	runs := func(present map[int]bool) [][2]int {
		var outRuns [][2]int
		for i := 0; i < len(out.Versions); {
			if !present[out.Versions[i]] {
				i++
				continue
			}
			j := i
			for j+1 < len(out.Versions) && present[out.Versions[j+1]] {
				j++
			}
			since, until := 0, 0
			if i > 0 {
				since = out.Versions[i]
			}
			if j+1 < len(out.Versions) {
				until = out.Versions[j+1]
			}
			outRuns = append(outRuns, [2]int{since, until})
			i = j + 1
		}
		return outRuns
	}

	fn, fnP := map[string]*Fn{}, map[string]map[int]bool{}
	op, opP := map[string]*Op{}, map[string]map[int]bool{}
	cs, csP := map[string]*Cast{}, map[string]map[int]bool{}
	add := func(m map[string]map[int]bool, sig string, vs []int) {
		if m[sig] == nil {
			m[sig] = map[int]bool{}
		}
		for _, v := range vs {
			m[sig][v] = true
		}
	}
	// An entry read before OUT columns were recorded (no Outs) adopts a known
	// shape of its signature and schema only when exactly one shape covers
	// every version the entry exists in: a shape from another major (or from
	// another schema's function of the same signature) would give it columns
	// it never had.
	shapes := map[fnShapeID][]fnShape{}
	for _, l := range ledgers {
		for _, f := range l.Funcs {
			if len(f.Outs) > 0 {
				shapes[shapeID(f)] = append(shapes[shapeID(f)], fnShape{f.Since, f.Until, f.Outs})
			}
		}
	}
	for _, l := range ledgers {
		for i := range l.Funcs {
			f := l.Funcs[i]
			if len(f.Outs) == 0 && (f.OutModes || f.Ret == "record") {
				if o, ok := shapeFor(shapes[shapeID(f)], presence(l, f.Since, f.Until)); ok {
					f.Outs = o
				}
			}
			k := f.mergeKey()
			add(fnP, k, presence(l, f.Since, f.Until))
			if _, ok := fn[k]; !ok {
				fn[k] = &f
			}
		}
		for i := range l.Ops {
			o := l.Ops[i]
			add(opP, o.mergeKey(), presence(l, o.Since, o.Until))
			if _, ok := op[o.mergeKey()]; !ok {
				op[o.mergeKey()] = &o
			}
		}
		for i := range l.Casts {
			c := l.Casts[i]
			add(csP, c.mergeKey(), presence(l, c.Since, c.Until))
			if _, ok := cs[c.mergeKey()]; !ok {
				cs[c.mergeKey()] = &c
			}
		}
	}
	if len(out.Versions) == 0 {
		return out
	}
	for s, f := range fn {
		for _, r := range runs(fnP[s]) {
			nf := *f
			nf.Since, nf.Until = r[0], r[1]
			out.Funcs = append(out.Funcs, nf)
		}
	}
	for s, o := range op {
		for _, r := range runs(opP[s]) {
			no := *o
			no.Since, no.Until = r[0], r[1]
			out.Ops = append(out.Ops, no)
		}
	}
	for s, c := range cs {
		for _, r := range runs(csP[s]) {
			nc := *c
			nc.Since, nc.Until = r[0], r[1]
			out.Casts = append(out.Casts, nc)
		}
	}
	out.Normalize()
	return out
}
