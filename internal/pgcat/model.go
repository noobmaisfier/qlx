// Package pgcat reads PostgreSQL's built-in functions, operators and casts
// into a ledger, merges ledgers from several server versions so each entry
// knows the version it first appeared in, and measures what the Go API covers.
package pgcat

import (
	"encoding/json"
	"fmt"
	"sort"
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

// shapeKey is the identity Diff compares across ledgers: the function's name,
// argument types and output columns. Every field is length-prefixed, so no
// name can shift a field boundary: ("b:c", "d") and ("b", "c:d") are
// different shapes. It deliberately ignores the attributes Generate also
// reads (result, volatility, strictness...) so a change there shows up as a
// change of one entry; Merge uses the stricter mergeKey.
func (f Fn) shapeKey() string {
	var b strings.Builder
	field := func(s string) { fmt.Fprintf(&b, "%d:%s", len(s), s) }
	field(f.Name)
	fmt.Fprintf(&b, "(%d", len(f.Args))
	for _, a := range f.Args {
		field(a)
	}
	b.WriteString(")")
	fmt.Fprintf(&b, "→%d", len(f.Outs))
	for _, o := range f.Outs {
		field(o.Name)
		field(o.Type)
	}
	return b.String()
}

// mergeKey is the identity Merge groups versions by: shapeKey plus every
// attribute a wrapper is generated from (result type and kind, set-returning
// shape, strictness, volatility, variadic/out modes and owning schema),
// length-prefixed so no name bytes can shift a field boundary. Without
// them, a function whose result or strictness changed between majors was
// merged into its first-seen form and the change was lost silently (in
// whichever order the ledgers were merged); with them it splits into one
// entry per attribute set, each with its own version range, exactly like
// record shapes — and Generate already tells same-signature shapes apart
// by version tag. On a ledger whose same-signature entries differ only in
// OUT columns (the real pgcat.json) the extra fields are equal within each
// signature group, so the split — and the merged result — are unchanged.
func (f Fn) mergeKey() string {
	var b strings.Builder
	field := func(s string) {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	field(f.Sig())
	field(f.Ret)
	field(f.Kind)
	field(f.Volatility)
	field(f.Schema)
	for _, v := range []bool{f.RetSet, f.Strict, f.Variadic, f.OutModes} {
		if v {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
	}
	for _, o := range f.Outs {
		field(o.Name)
		field(o.Type)
	}
	return b.String()
}

// mergeKey is an operator's Merge identity: its signature plus the result
// type, implementing function and owning schema a wrapper is generated
// from, for the same reason as Fn.mergeKey.
func (o Op) mergeKey() string {
	var b strings.Builder
	for _, s := range []string{o.Sig(), o.Ret, o.Proc, o.Schema} {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	return b.String()
}

// mergeKey is a cast's Merge identity: its signature plus its context.
func (c Cast) mergeKey() string {
	var b strings.Builder
	for _, s := range []string{c.Sig(), c.Context} {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	return b.String()
}

// Out is one output column of a function with OUT, INOUT or TABLE arguments.
type Out struct {
	Name string `json:"name"`
	Type string `json:"type"` // pg_type.typname
}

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

// Normalize sorts the ledger into a canonical order.
func (l *Ledger) Normalize() {
	sort.Ints(l.Versions)
	sort.SliceStable(l.Funcs, func(i, j int) bool {
		a, b := l.Funcs[i], l.Funcs[j]
		if a.Sig() != b.Sig() {
			return a.Sig() < b.Sig()
		}
		if a.mergeKey() != b.mergeKey() {
			return a.mergeKey() < b.mergeKey()
		}
		if a.Since != b.Since {
			return a.Since < b.Since
		}
		return a.Until < b.Until
	})
	sort.SliceStable(l.Ops, func(i, j int) bool {
		a, b := l.Ops[i], l.Ops[j]
		if a.Sig() != b.Sig() {
			return a.Sig() < b.Sig()
		}
		if a.mergeKey() != b.mergeKey() {
			return a.mergeKey() < b.mergeKey()
		}
		if a.Since != b.Since {
			return a.Since < b.Since
		}
		return a.Until < b.Until
	})
	sort.SliceStable(l.Casts, func(i, j int) bool {
		a, b := l.Casts[i], l.Casts[j]
		if a.Sig() != b.Sig() {
			return a.Sig() < b.Sig()
		}
		if a.mergeKey() != b.mergeKey() {
			return a.mergeKey() < b.mergeKey()
		}
		if a.Since != b.Since {
			return a.Since < b.Since
		}
		return a.Until < b.Until
	})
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
// contiguous run of present versions (here {0,17} and {19,0}). The runs
// carry the same signature and are told apart by their ranges, exactly
// like record shapes; merging the result again re-derives the same runs
// (or joins them, when the missing ledger arrives).
//
// Entries are grouped by mergeKey, not by signature alone: a function (or
// operator, or cast) whose result, kind, strictness, volatility or schema
// changed between majors splits into one entry per attribute set, each
// with its own range, instead of silently keeping the first-seen form.
//
// All ledgers must describe the same extension (or all the built-in
// catalog): mixing two extension identities records an error on the result
// (see Err) that Marshal refuses to write.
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
		} else if out.err == nil && l.Extension != out.Extension {
			out.err = fmt.Errorf("pgcat merge: ledgers of different extensions: %q and %q", out.Extension, l.Extension)
			out.Extension, out.Schema = "", ""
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
	// shape of its signature only when exactly one shape covers every version
	// the entry exists in: a shape from another major would give it columns it
	// never had.
	shapes := map[string][]fnShape{}
	for _, l := range ledgers {
		for _, f := range l.Funcs {
			if len(f.Outs) > 0 {
				shapes[f.Sig()] = append(shapes[f.Sig()], fnShape{f.Since, f.Until, f.Outs})
			}
		}
	}
	for _, l := range ledgers {
		for i := range l.Funcs {
			f := l.Funcs[i]
			if len(f.Outs) == 0 && (f.OutModes || f.Ret == "record") {
				if o, ok := shapeFor(shapes[f.Sig()], presence(l, f.Since, f.Until)); ok {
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
