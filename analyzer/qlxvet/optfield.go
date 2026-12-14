package qlxvet

import (
	"go/ast"
	"go/types"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

var reJSONTag = regexp.MustCompile(`(^|\s)json:"([^"]*)"`)

// optOmitZero is V031: a struct field of type qt.Opt[qt.Null[T]] whose json tag
// lacks omitzero. An unset Opt has no JSON form of its own: without omitzero
// the field would marshal as null, which reads back as an explicit NULL, so a
// "leave it alone" would turn into "set it to NULL". qt.Opt refuses to do
// that: marshaling an unset Opt[Null[T]] returns qt.ErrUnsetOptNull. The
// analyzer says so before the first request does.
//
// Only Opt[Null[T]] is reported. A plain Opt[T] marshals null when unset, and
// null decodes into it as "not set", so it round-trips; omitzero is still the
// better tag there (the key is left out), but it is not a defect.
func (c *checker) optOmitZero(st *ast.StructType) {
	if st.Fields == nil {
		return
	}
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			continue // embedded: not a JSON member of its own
		}
		tv, ok := c.pass.TypesInfo.Types[f.Type]
		if !ok || !isOptOfNull(tv.Type) {
			continue
		}
		tag := ""
		if f.Tag != nil {
			if s, err := strconv.Unquote(f.Tag.Value); err == nil {
				tag = s
			}
		}
		rawTag := reflect.StructTag(tag).Get("json")
		if rawTag == "-" {
			continue // json:"-": not marshaled
		}
		name, opts, _ := strings.Cut(rawTag, ",")
		if hasOption(opts, "omitzero") {
			continue
		}
		var exported []string
		for _, n := range f.Names {
			if n.IsExported() {
				exported = append(exported, n.Name)
			}
		}
		if len(exported) == 0 {
			continue
		}
		who := strings.Join(exported, ", ")
		wantVal := rawTag + ",omitzero"
		if rawTag == "" {
			wantVal = jsonKey(name, exported[0]) + ",omitzero"
		}
		fixes := buildOmitZeroFixes(f, tag)
		c.reportRich(f, "V031",
			who+" is a qt.Opt[qt.Null[T]] without omitzero in its json tag: unset, it marshals as null, which reads back as an explicit NULL, so qt refuses to marshal it (qt.ErrUnsetOptNull); tag it `json:\""+wantVal+"\"`",
			nil, fixes)
	}
}

func buildOmitZeroFixes(f *ast.Field, tag string) []analysis.SuggestedFix {
	if f.Tag == nil {
		return []analysis.SuggestedFix{{
			Message: "add json:\",omitzero\" tag",
			TextEdits: []analysis.TextEdit{{
				Pos:     f.Type.End(),
				End:     f.Type.End(),
				NewText: []byte(" `json:\",omitzero\"`"),
			}},
		}}
	}
	raw := f.Tag.Value
	var updated string
	if m := reJSONTag.FindStringSubmatchIndex(tag); m != nil {
		updated = tag[:m[5]] + ",omitzero" + tag[m[5]:]
	} else if strings.TrimSpace(tag) == "" {
		updated = `json:",omitzero"`
	} else {
		updated = tag + ` json:",omitzero"`
	}
	var quoted string
	if len(raw) > 0 && raw[0] == '`' && !strings.ContainsRune(updated, '`') {
		quoted = "`" + updated + "`"
	} else {
		quoted = strconv.Quote(updated)
	}
	return []analysis.SuggestedFix{{
		Message: "add omitzero to json tag",
		TextEdits: []analysis.TextEdit{{
			Pos:     f.Tag.Pos(),
			End:     f.Tag.End(),
			NewText: []byte(quoted),
		}},
	}}
}

func jsonKey(name, goName string) string {
	if name == "" {
		return goName
	}
	return name
}

func hasOption(opts, want string) bool {
	for _, o := range strings.Split(opts, ",") {
		if o == want {
			return true
		}
	}
	return false
}

// isOptOfNull reports whether t is qt.Opt[qt.Null[T]].
func isOptOfNull(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != qtPath || n.Obj().Name() != "Opt" {
		return false
	}
	ta := n.TypeArgs()
	if ta == nil || ta.Len() != 1 {
		return false
	}
	_, null := isNullType(types.Unalias(ta.At(0)))
	return null
}
