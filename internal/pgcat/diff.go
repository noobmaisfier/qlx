package pgcat

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Diff lists what changed between two ledgers read from single server
// versions (old, then new): entries added, removed, and functions whose
// result type, volatility or strictness changed. It is the first step of
// reviewing a release: every line is something the Go API may need to follow.
func Diff(old, cur *Ledger) string {
	var b strings.Builder
	section := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		sort.Strings(items)
		fmt.Fprintf(&b, "## %s (%d)\n\n", title, len(items))
		for _, s := range items {
			fmt.Fprintf(&b, "- `%s`\n", s)
		}
		b.WriteString("\n")
	}

	of := map[string]Fn{}
	for _, f := range old.Funcs {
		of[f.shapeKey()] = f
	}
	var added, removed, changed []string
	cf := map[string]bool{}
	for _, f := range cur.Funcs {
		cf[f.shapeKey()] = true
		o, ok := of[f.shapeKey()]
		switch {
		case !ok:
			added = append(added, f.Sig()+" → "+f.Ret+shapeNote(f))
		default:
			if d := fnDelta(o, f); d != "" {
				changed = append(changed, f.Sig()+": "+d)
			}
		}
	}
	for s := range of {
		if !cf[s] {
			removed = append(removed, of[s].Sig()+" → "+of[s].Ret+shapeNote(of[s]))
		}
	}
	section("Functions added", added)
	section("Functions removed", removed)
	section("Functions changed", changed)

	oo := map[string]Op{}
	for _, o := range old.Ops {
		oo[o.shapeKey()] = o
	}
	co := map[string]bool{}
	var oadd, orem, ochanged []string
	for _, o := range cur.Ops {
		k := o.shapeKey()
		co[k] = true
		oldOp, ok := oo[k]
		switch {
		case !ok:
			oadd = append(oadd, strings.TrimSpace(o.Sig())+" → "+o.Ret)
		default:
			if d := opDelta(oldOp, o); d != "" {
				ochanged = append(ochanged, strings.TrimSpace(o.Sig())+": "+d)
			}
		}
	}
	for k, o := range oo {
		if !co[k] {
			orem = append(orem, strings.TrimSpace(o.Sig()))
		}
	}
	section("Operators added", oadd)
	section("Operators removed", orem)
	section("Operators changed", ochanged)

	oc := map[string]Cast{}
	for _, c := range old.Casts {
		oc[c.shapeKey()] = c
	}
	cc := map[string]bool{}
	var cadd, crem, cctx []string
	for _, c := range cur.Casts {
		k := c.shapeKey()
		cc[k] = true
		oldCast, ok := oc[k]
		switch {
		case !ok:
			cadd = append(cadd, c.Sig()+" ("+c.Context+")")
		case oldCast.Context != c.Context:
			cctx = append(cctx, fmt.Sprintf("%s: %s → %s", c.Sig(), oldCast.Context, c.Context))
		}
	}
	for k, c := range oc {
		if !cc[k] {
			crem = append(crem, c.Sig())
		}
	}
	section("Casts added", cadd)
	section("Casts removed", crem)
	section("Cast context changed", cctx)

	if b.Len() == 0 {
		return NoDifferences
	}
	return b.String()
}

// opDelta lists the attributes that changed between two forms of one
// operator: its result type, implementing function and owning schema —
// everything an operator wrapper is generated from besides its signature
// (the version range excluded, as in fnDelta).
func opDelta(o, cur Op) string {
	var d []string
	if o.Ret != cur.Ret {
		d = append(d, fmt.Sprintf("result %s→%s", o.Ret, cur.Ret))
	}
	if o.Proc != cur.Proc {
		d = append(d, fmt.Sprintf("proc %s→%s", o.Proc, cur.Proc))
	}
	if normSchema(o.Schema) != normSchema(cur.Schema) {
		d = append(d, fmt.Sprintf("schema %q→%q", normSchema(o.Schema), normSchema(cur.Schema)))
	}
	return strings.Join(d, ", ")
}

// normSchema canonicalizes the empty schema spelling: Fn.Schema and
// Op.Schema document "" as pg_catalog, so the two spellings of the same
// schema are not a change.
func normSchema(s string) string {
	if s == "" {
		return "pg_catalog"
	}
	return s
}

// fnDelta lists the attributes that changed between two forms of one
// function: the attributes Generate reads when it builds a wrapper, other
// than its identity. Name, argument types and OUT columns are part of
// shapeKey already, and Since/Until — which Generate also reads, for its
// version gates and naming tags — are the entry's version placement, not a
// change of form: Diff compares single-server ledgers (see At, which
// clears the ranges), so they are not reported here. Defaults is reported
// too, as Merge splits on it, though Generate does not read it yet.
func fnDelta(o, f Fn) string {
	var d []string
	if o.Kind != f.Kind {
		d = append(d, fmt.Sprintf("kind %s→%s", o.Kind, f.Kind))
	}
	if o.Ret != f.Ret {
		d = append(d, fmt.Sprintf("result %s→%s", o.Ret, f.Ret))
	}
	if o.Volatility != f.Volatility {
		d = append(d, fmt.Sprintf("volatility %s→%s", o.Volatility, f.Volatility))
	}
	if o.Strict != f.Strict {
		d = append(d, fmt.Sprintf("strict %v→%v", o.Strict, f.Strict))
	}
	if o.RetSet != f.RetSet {
		d = append(d, fmt.Sprintf("set %v→%v", o.RetSet, f.RetSet))
	}
	if normSchema(o.Schema) != normSchema(f.Schema) {
		d = append(d, fmt.Sprintf("schema %q→%q", normSchema(o.Schema), normSchema(f.Schema)))
	}
	if o.Variadic != f.Variadic {
		d = append(d, fmt.Sprintf("variadic %v→%v", o.Variadic, f.Variadic))
	}
	if o.OutModes != f.OutModes {
		d = append(d, fmt.Sprintf("out modes %v→%v", o.OutModes, f.OutModes))
	}
	if !slices.Equal(o.ArgNames, f.ArgNames) {
		d = append(d, fmt.Sprintf("argument names %v→%v", o.ArgNames, f.ArgNames))
	}
	if o.Defaults != f.Defaults {
		d = append(d, fmt.Sprintf("defaults %d→%d", o.Defaults, f.Defaults))
	}
	return strings.Join(d, ", ")
}

// shapeNote adds the column count of a record result, so two shapes of one
// signature read differently in a diff.
func shapeNote(f Fn) string {
	if len(f.Outs) == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d columns)", len(f.Outs))
}

// NoDifferences is what Diff returns for two identical ledgers.
const NoDifferences = "No differences.\n"

// At returns the ledger as one server of the given major would report it:
// the entries whose version range covers major, with the range cleared and
// Versions set to that major. A ledger merged over several majors can then be
// compared with an extraction from a single server.
func (l *Ledger) At(major int) *Ledger {
	in := func(since, until int) bool {
		return (since == 0 || since <= major) && (until == 0 || major < until)
	}
	out := &Ledger{Extension: l.Extension, Schema: l.Schema, Versions: []int{major}}
	for _, f := range l.Funcs {
		if in(f.Since, f.Until) {
			f.Since, f.Until = 0, 0
			out.Funcs = append(out.Funcs, f)
		}
	}
	for _, o := range l.Ops {
		if in(o.Since, o.Until) {
			o.Since, o.Until = 0, 0
			out.Ops = append(out.Ops, o)
		}
	}
	for _, c := range l.Casts {
		if in(c.Since, c.Until) {
			c.Since, c.Until = 0, 0
			out.Casts = append(out.Casts, c)
		}
	}
	return out
}
