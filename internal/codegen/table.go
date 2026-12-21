package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/noobmaisfier/qlx/internal/catalog"
	"github.com/noobmaisfier/qlx/internal/fpkey"
)

type colGen struct {
	col      catalog.Column
	field    string
	typ      goType
	nullable bool
	goT      string // Go type of values: "int64", "qt.Null[string]"
	settable bool   // may appear in INSERT/UPDATE
	required bool   // INSERT must set it
}

type tableGen struct {
	t       catalog.Table
	sym     string // table symbol, "Users"
	tname   string // type name, "UsersT"
	row     string // row type, "User"
	cols    []colGen
	usedFld map[string]bool
	// fkMethod maps a constraint index to the FK method name planned for
	// it in newTableGen (absent when no method is emitted for it).
	fkMethod map[int]string
	m        *mapper
	all      map[string]*tableGen // every generated table, for foreign keys
}

// Names that a column field must not take: the generated types (or the
// embedded qlx.TableRef) have these methods or this embedded field name,
// and a field of the same name would not compile. "Only" is TableRef.Only,
// so a column called only becomes OnlyCol (like TableSampleCol) and the
// method stays reachable as UsersT.Only().
var reservedField = map[string]bool{"As": true, "Assignments": true, "All": true, "Only": true, "ReturningAll": true, "ScanTargets": true, "TableSample": true, "TableRef": true}

// columnField names the Go field of one column, marking used: camelCase,
// a reserved name takes a "Col" suffix, and a collapse takes a number.
func columnField(name string, used map[string]bool) string {
	f := camel(name)
	if reservedField[f] {
		f += "Col"
	}
	base := f
	for i := 2; used[f]; i++ {
		f = base + itoa(i)
	}
	used[f] = true
	return f
}

// tableFieldNames is the column-field naming of a table that is not being
// generated here (a foreign key's target), computed purely from its
// columns exactly as newTableGen names them.
func tableFieldNames(t catalog.Table) map[string]string {
	used := map[string]bool{}
	out := map[string]string{}
	for _, c := range t.Columns {
		out[c.Name] = columnField(c.Name, used)
	}
	return out
}

func newTableGen(m *mapper, nm *namer, t catalog.Table, multiSchema bool, jsonTypes map[string]string) *tableGen {
	g := &tableGen{t: t, m: m, usedFld: map[string]bool{}}
	// The table symbol and its row type are claimed for one relation
	// group: for a singular name ("user") the row's natural name is the
	// table symbol itself, and stepping over that own name to UserRow is
	// by construction, not a rename — takeOwned reports only a name held
	// by another owner, so the row warning below (and the symbol one)
	// fire only on a real conflict (e.g. "users" rows against the
	// "user" table's symbol).
	owner := "relation:" + fpkey.Key(t.Schema, t.Name)
	base := nm.local(t.Schema, t.Name)
	nm.claimTable(base, t.Schema, t.Name)
	var renamed bool
	g.sym, renamed = nm.takeOwned(base, camel(t.Schema), owner)
	if renamed {
		m.warn(fmt.Sprintf("table %s.%s is called %s in Go, not %s: that name is taken by an enum, one of its values, or another object. "+
			"The name changes again if the other object goes away: rename one of them to settle it", t.Schema, t.Name, g.sym, base))
	}
	g.tname = nm.take(g.sym+"T", "")
	row := nm.localSingular(t.Schema, t.Name)
	g.row, renamed = nm.takeOwned(row, "Row", owner)
	if renamed {
		m.warn(fmt.Sprintf("table %s.%s's row type is called %s in Go, not %s: that name is taken by another object. "+
			"The name changes again if the other object goes away: rename one of them to settle it", t.Schema, t.Name, g.row, row))
	}
	for _, c := range t.Columns {
		cg := colGen{col: c}
		cg.typ = m.resolve(c.TypeOID)
		if info := m.idFor(nm, t, c.Name, 0); info != nil {
			cg.typ = idGoType(info, m.intName(c.TypeOID))
		}
		cg.nullable = !c.NotNull && !m.notNull[t.Schema+"."+t.Name+"."+c.Name]
		if cg.typ.fam == famJSON {
			for _, k := range []string{t.Schema + "." + t.Name + "." + c.Name, t.Name + "." + c.Name} {
				if ty, ok := jsonTypes[k]; ok {
					expr, imps, quals, ok := m.resolveTypeRefQ(ty)
					if !ok {
						expr, imps, quals = ty, nil, nil
					}
					cg.typ.expr, cg.typ.imports, cg.typ.quals = "qt.JSONB["+expr+"]", imps, quals
					break
				}
			}
		}
		cg.goT = cg.typ.expr
		if cg.nullable && cg.typ.nullOK && cg.typ.fam != famArray {
			cg.goT = "qt.Null[" + cg.typ.expr + "]"
		}
		cg.field = columnField(c.Name, g.usedFld)
		cg.settable = c.Generated == "" && !t.ReadOnly() && c.Identity != "a" && (t.Kind != "v" || c.Updatable)
		cg.required = cg.settable && c.NotNull && !c.HasDefault && c.Identity == ""
		g.cols = append(g.cols, cg)
	}
	g.planForeignKeys(nm)
	return g
}

// planForeignKeys names the FK method of every foreign key that
// emitForeignKeys will emit (target table generated, every paired column
// present on both sides), and refuses a name that collides with a column
// field or an earlier FK method. Planning here — the path Generate and
// Names share — is what makes Names refuse exactly what Generate refuses:
// a renamed FKX2 would change meaning when the colliding constraint or
// column appears or disappears, so the schema is refused (via the namer's
// err) and the user renames one of the colliding objects. The name is
// receiver-scoped, so — unlike package-level constraint symbols — it is
// not taken from the global namer: the same method name on another table
// is fine.
func (g *tableGen) planForeignKeys(nm *namer) {
	g.fkMethod = map[int]string{}
	own := map[string]bool{}
	for _, c := range g.cols {
		own[c.col.Name] = true
	}
	for i, k := range g.t.Constraints {
		if k.Type != "f" || len(k.Columns) == 0 || len(k.Columns) != len(k.RefColumns) {
			continue
		}
		if g.m == nil || g.m.s == nil || g.m.exclude[k.RefSchema+"."+k.RefTable] || g.m.exclude[k.RefTable] {
			continue
		}
		var ref *catalog.Table
		for j := range g.m.s.Tables {
			if g.m.s.Tables[j].Schema == k.RefSchema && g.m.s.Tables[j].Name == k.RefTable {
				ref = &g.m.s.Tables[j]
				break
			}
		}
		if ref == nil {
			continue
		}
		refFields := tableFieldNames(*ref)
		ok := true
		for j, c := range k.Columns {
			if !own[c] {
				ok = false
				break
			}
			if _, found := refFields[k.RefColumns[j]]; !found {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		method := "FK" + camel(k.Name)
		if g.usedFld[method] {
			if nm != nil && nm.err == nil {
				nm.err = fmt.Errorf("table %s.%s: foreign key %s would generate method %s, which collides with a column field or an earlier foreign key method; rename the constraint or the column", g.t.Schema, g.t.Name, k.Name, method)
			}
			continue
		}
		g.usedFld[method] = true
		g.fkMethod[i] = method
	}
}

// dbTag is the struct tag db:"name". A name with a backquote cannot sit in a
// raw string, so the tag is then written as an interpreted string.
func dbTag(name string) string {
	tag := "db:" + strconv.Quote(name)
	if strings.Contains(tag, "`") {
		return strconv.Quote(tag)
	}
	return "`" + tag + "`"
}

// colType is the column symbol type: the family decides the operators.
func (c colGen) colType() (typ string, ctor string) {
	t := c.typ
	switch t.fam {
	case famNum:
		return "qlx.NumCol[" + c.goT + "]", "qlx.NewNumCol[" + c.goT + "]"
	case famText:
		return "qlx.TextCol[" + c.goT + "]", "qlx.NewTextCol[" + c.goT + "]"
	case famTime:
		return "qlx.TimeCol[" + c.goT + "]", "qlx.NewTimeCol[" + c.goT + "]"
	case famDate:
		return "qlx.DateCol[" + c.goT + "]", "qlx.NewDateCol[" + c.goT + "]"
	case famBool:
		if !c.nullable {
			return "qlx.BoolCol", "qlx.NewBoolCol"
		}
	case famArray:
		return "qlx.ArrayCol[" + t.elem + "]", "qlx.NewArrayCol[" + t.elem + "]"
	case famJSON:
		return "qlx.JSONBCol[" + c.goT + "]", "qlx.NewJSONBCol[" + c.goT + "]"
	}
	return "qlx.Col[" + c.goT + "]", "qlx.NewCol[" + c.goT + "]"
}

// assignT is the Go type that To() accepts for the column.
func (c colGen) assignT() string {
	if c.typ.fam == famArray {
		return "[]" + c.typ.elem
	}
	return c.goT
}

func (g *tableGen) emit(f *file, nm *namer) {
	t := g.t
	f.use("github.com/noobmaisfier/qlx", "github.com/noobmaisfier/qlx/qt")
	for _, c := range g.cols {
		f.useType(c.typ)
	}
	kind := map[string]string{"r": "table", "p": "partitioned table", "v": "view", "m": "materialized view", "f": "foreign table"}[t.Kind]
	if kind == "" {
		kind = "relation"
	}

	// ID space, when this table owns one.
	if info := g.m.idInfos[fpkey.Key(t.Schema, t.Name)]; info != nil && info.owner == fpkey.Key(t.Schema, t.Name) {
		f.p("// %s identifies the id space of %s.%s: the key that derives its text form.\ntype %s struct{}\n\n", info.marker, commentName(t.Schema), commentName(t.Name), info.marker)
		f.p("// IDSpace implements qt.IDSpace.\nfunc (%s) IDSpace() string { return %q }\n\n", info.marker, info.space)
		f.p("// %s is the id of a %s.%s row: an integer in the database, an opaque\n// string in JSON, URLs and logs (see qt.ID; set the key with qt.SetIDKey).\ntype %s = qt.ID[%s]\n\n", info.alias, commentName(t.Schema), commentName(t.Name), info.alias, info.marker)
	}

	// Table symbol.
	f.p("// %s is the %s %s.%s. %s.As(\"x\") returns an aliased copy.\n", g.tname, kind, commentName(t.Schema), commentName(t.Name), g.sym)
	f.p("type %s struct {\n\tqlx.TableRef\n", g.tname)
	for _, c := range g.cols {
		typ, _ := c.colType()
		f.p("\t%s %s\n", c.field, typ)
	}
	f.p("}\n\n")

	var req []string
	for _, c := range g.cols {
		if c.required {
			req = append(req, "%q")
			_ = c
		}
	}
	f.p("func new%s(alias string) %s {\n", g.sym, g.tname)
	f.p("\tt := qlx.TableRef{Schema: %q, Name: %q, Alias: alias", t.Schema, t.Name)
	if len(req) > 0 {
		f.p(", Required: []string{")
		first := true
		for _, c := range g.cols {
			if c.required {
				if !first {
					f.p(", ")
				}
				f.p("%q", c.col.Name)
				first = false
			}
		}
		f.p("}")
	}
	if len(t.PrimaryKey) > 0 {
		f.p(", PK: []string{")
		for i, k := range t.PrimaryKey {
			if i > 0 {
				f.p(", ")
			}
			f.p("%q", k)
		}
		f.p("}")
	}
	f.p("}\n\treturn %s{\n\t\tTableRef: t,\n", g.tname)
	for _, c := range g.cols {
		_, ctor := c.colType()
		f.p("\t\t%s: %s(t, %q),\n", c.field, ctor, c.col.Name)
	}
	f.p("\t}\n}\n\n")
	f.p("// %s is the table symbol.\nvar %s = new%s(\"\")\n\n", g.sym, g.sym, g.sym)
	f.p("// As returns the %s under an alias, with every column rebound to it.\nfunc (%s) As(alias string) %s { return new%s(alias) }\n\n", kind, g.tname, g.tname, g.sym)

	// Row.
	f.p("// %s is one row of %s.%s, for scanning by column name.\ntype %s struct {\n", g.row, commentName(t.Schema), commentName(t.Name), g.row)
	for _, c := range g.cols {
		f.p("\t%s %s %s\n", c.field, c.goT, dbTag(c.col.Name))
	}
	f.p("}\n\n")

	// Reflection-free scanning for SELECT and RETURNING of the whole row.
	f.p("// All lists every column in table order, for SELECT; scan the rows into %s.\nfunc (t %s) All() []qlx.Selectable {\n\treturn []qlx.Selectable{", g.row, g.tname)
	for i, c := range g.cols {
		if i > 0 {
			f.p(", ")
		}
		f.p("t.%s", c.field)
	}
	f.p("}\n}\n\n")
	f.p("// ReturningAll lists every column in table order, for RETURNING; scan the rows into %s.\nfunc (t %s) ReturningAll() []qlx.ReturningItem {\n\treturn []qlx.ReturningItem{", g.row, g.tname)
	for i, c := range g.cols {
		if i > 0 {
			f.p(", ")
		}
		f.p("t.%s", c.field)
	}
	f.p("}\n}\n\n")
	f.p("// ScanTargets implements pgxexec.Scannable: pointers to the fields in the\n// order of %s.All(), so rows scan without reflection.\nfunc (r *%s) ScanTargets() []any {\n\treturn []any{", g.tname, g.row)
	for i, c := range g.cols {
		if i > 0 {
			f.p(", ")
		}
		f.p("&r.%s", c.field)
	}
	f.p("}\n}\n\n")

	// Constraint symbols.
	for _, k := range t.Constraints {
		if k.Type != "p" && k.Type != "u" {
			continue
		}
		sym := nm.take(g.sym+camel(k.Name), "")
		f.p("// %s is the %s constraint %s, for ON CONFLICT ON CONSTRAINT.\nvar %s = qlx.Constraint{Name: %q}\n\n",
			sym, map[string]string{"p": "primary key", "u": "unique"}[k.Type], commentName(k.Name), sym, k.Name)
	}

	g.emitForeignKeys(f, nm)

	if t.CanInsert() {
		g.emitInsert(f, nm)
	}
	if t.CanUpdate() {
		g.emitPatch(f, nm)
	}
}

func (g *tableGen) emitInsert(f *file, nm *namer) {
	ins := nm.take(g.row+"Insert", "")
	newIns := nm.take("New"+ins, "")
	f.p("// %s is a row to insert. Build it with %s, which takes the columns\n// that have no default, then chain setters for the rest. For DTOs carrying\n// qt.Opt fields, SQL expressions (ToX), or symmetric bulk inserts, prefer\n// InsertInto(...).Row(...) or qlx.RowValues(...).\ntype %s struct{ as []qlx.Assignment }\n\n", ins, newIns, ins)
	var params []string
	var sets []string
	taken := map[string]bool{}
	for _, c := range g.cols {
		if c.required {
			exprQualifiers(c.assignT(), taken)
		}
	}
	for _, c := range g.cols {
		if c.required {
			p := lowerCamel(c.col.Name)
			for base, i := p, 2; taken[p]; i++ { // two columns can collapse to one name
				p = base + itoa(i)
			}
			taken[p] = true
			params = append(params, p+" "+c.assignT())
			sets = append(sets, g.sym+"."+c.field+".To("+p+")")
		}
	}
	f.p("// %s starts an insert with its required columns.\nfunc %s(%s) %s {\n\treturn %s{as: []qlx.Assignment{%s}}\n}\n\n",
		newIns, newIns, strings.Join(params, ", "), ins, ins, strings.Join(sets, ", "))
	for _, c := range g.cols {
		if !c.settable || c.required {
			continue
		}
		f.p("// %s sets %s.\nfunc (i %s) %s(v %s) %s {\n\ti.as = append(i.as[:len(i.as):len(i.as)], %s.%s.To(v))\n\treturn i\n}\n\n",
			c.field, commentName(c.col.Name), ins, c.field, c.assignT(), ins, g.sym, c.field)
	}
	f.p("// Assignments implements qlx.RowAssigner.\nfunc (i %s) Assignments() []qlx.Assignment { return i.as }\n\n", ins)
}

func (g *tableGen) emitPatch(f *file, nm *namer) {
	pt := nm.take(g.row+"Patch", "")
	f.p("// %s is a partial update: only the fields that are set are written.\ntype %s struct {\n", pt, pt)
	for _, c := range g.cols {
		if c.settable {
			f.p("\t%s qt.Opt[%s]\n", c.field, c.assignT())
		}
	}
	f.p("}\n\n// Assignments implements qlx.RowAssigner.\nfunc (p %s) Assignments() []qlx.Assignment {\n\tvar as []qlx.Assignment\n", pt)
	for _, c := range g.cols {
		if c.settable {
			f.p("\tif p.%s.Set {\n\t\tas = append(as, %s.%s.To(p.%s.V))\n\t}\n", c.field, g.sym, c.field, c.field)
		}
	}
	f.p("\treturn as\n}\n\n")
}

// emitForeignKeys writes one method per foreign key whose target table was
// generated too: Orders.FKCustomer(Customers) returns a qlx.ForeignKey
// bound to the references passed in, so aliased and self joins work. Keys
// whose target is excluded or in another package are skipped.
func (g *tableGen) emitForeignKeys(f *file, nm *namer) {
	fieldOf := func(tg *tableGen, col string) (string, bool) {
		for _, c := range tg.cols {
			if c.col.Name == col {
				return c.field, true
			}
		}
		return "", false
	}
	for i, k := range g.t.Constraints {
		// Method names (and their collisions) were planned in
		// newTableGen; a constraint with no planned method emits none.
		method, planned := g.fkMethod[i]
		if !planned {
			continue
		}
		ref := g.all[fpkey.Key(k.RefSchema, k.RefTable)]
		if ref == nil {
			continue
		}
		var pairs []string
		ok := true
		for j, c := range k.Columns {
			a, ok1 := fieldOf(g, c)
			b, ok2 := fieldOf(ref, k.RefColumns[j])
			if !ok1 || !ok2 {
				ok = false
				break
			}
			pairs = append(pairs, "qlx.FKPair(t."+a+", to."+b+")")
		}
		if !ok {
			continue
		}
		f.p("// %s is the foreign key %s to %s.%s: join with .OnFK(a.%s(b)).\nfunc (t %s) %s(to %s) qlx.ForeignKey {\n\treturn qlx.NewForeignKey(%q, %s)\n}\n\n",
			method, commentName(k.Name), commentName(k.RefSchema), commentName(k.RefTable), method, g.tname, method, ref.tname, k.Name, strings.Join(pairs, ", "))
	}
}
