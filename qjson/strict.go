package qjson

import (
	"bytes"
	"encoding"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unsafe"
)

// Strict decoding of values wrapped by a type with its own UnmarshalJSON.
//
// encoding/json hands such a method the raw bytes, and the method decodes them
// with a decoder of its own: DisallowUnknownFields does not reach it. A body
// like {"settings":{"theme_typo":1}} would then pass for a qt.JSONB[Settings]
// field. After a successful decode, checkNested walks the JSON and the
// destination type together and refuses any key the destination does not
// declare, however deep, under the path of the offending key ("settings.theme_typo").
//
// A wrapper tells the walker what it holds through two optional methods, so
// this package needs no import of qt:
//
//	JSONInner() reflect.Type  // a transparent wrapper: Opt, Null, JSONB
//	JSONKeys() []string       // an object with a closed set of keys: Range
//
// Either method may be declared on a pointer receiver.
//
// Any other type with its own UnmarshalJSON or UnmarshalText is opaque and is
// not looked into, like json.RawMessage or an `any` field.

type shaper interface{ JSONInner() reflect.Type }
type keyed interface{ JSONKeys() []string }

var (
	shaperType = reflect.TypeOf((*shaper)(nil)).Elem()
	keyedType  = reflect.TypeOf((*keyed)(nil)).Elem()
	textType   = reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()
)

var needsWalkCache sync.Map // reflect.Type -> bool

// needsWalk reports whether the type tree under t holds a wrapper, so a plain
// DTO never pays for the second pass.
func needsWalk(t reflect.Type) bool {
	if v, ok := needsWalkCache.Load(t); ok {
		return v.(bool)
	}
	r := computeNeedsWalk(t, map[reflect.Type]bool{})
	needsWalkCache.Store(t, r)
	return r
}

func computeNeedsWalk(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	if isWrapper(t) {
		return true
	}
	if opaque(t) {
		return false
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return computeNeedsWalk(t.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() && !f.Anonymous {
				continue
			}
			if JSONName(f) == "" && f.Tag.Get("json") == "-" {
				continue
			}
			if computeNeedsWalk(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

func isWrapper(t reflect.Type) bool {
	// JSONInner/JSONKeys may sit on the pointer receiver: a *T wrapper is
	// then a wrapper too, even though T itself does not implement them.
	pt := reflect.PointerTo(t)
	return t.Implements(shaperType) || t.Implements(keyedType) ||
		pt.Implements(shaperType) || pt.Implements(keyedType)
}

// shaperOf returns a JSONInner implementation for t, instantiating *T when
// the method is on the pointer receiver.
func shaperOf(t reflect.Type) (shaper, bool) {
	if s, ok := reflect.Zero(t).Interface().(shaper); ok {
		return s, true
	}
	if s, ok := reflect.New(t).Interface().(shaper); ok {
		return s, true
	}
	return nil, false
}

// keyedOf is shaperOf for JSONKeys.
func keyedOf(t reflect.Type) (keyed, bool) {
	if k, ok := reflect.Zero(t).Interface().(keyed); ok {
		return k, true
	}
	if k, ok := reflect.New(t).Interface().(keyed); ok {
		return k, true
	}
	return nil, false
}

// opaque reports whether t decodes itself and is not a known wrapper.
func opaque(t reflect.Type) bool {
	if isWrapper(t) {
		return false
	}
	pt := reflect.PointerTo(t)
	return pt.Implements(unmarshalerType) || pt.Implements(textType) ||
		t.Implements(unmarshalerType) || t.Implements(textType)
}

// checkNested returns an unknown_field *Error for the first key, at any depth,
// that the destination type does not declare. dst is the pointer given to
// DecodeInto; data has already been decoded into it without error.
func checkNested(data []byte, dst any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return nil
	}
	t := rv.Type().Elem()
	if !needsWalk(t) {
		return nil
	}
	if path, bad := walk(bytes.TrimSpace(data), t, ""); bad {
		return &Error{Code: CodeUnknownField, Field: path, Msg: "unknown field"}
	}
	return nil
}

// allocateUnexportedEmbedPointers allocates every nil anonymous embedded
// pointer to a struct of an unexported type reachable from dst without
// allocating a named pointer or following a slice, map or interface (the
// decoder creates those elements itself, beyond reach here). encoding/json
// must set such a field to decode the embed's promoted fields, but the
// field is read-only to reflect ("cannot set embedded pointer to
// unexported struct type", and a panic on the error path's re-decode), so
// a valid body failed as invalid_json. The allocation is the same
// unsafe-alias technique queryFieldValue uses for DecodeQuery: dst is a
// pointer to a struct, so the field's storage is addressable even though
// the field itself cannot be set. Exported embeds are left alone (the
// decoder allocates them, and only when a promoted field is present);
// an embed the body never mentions ends up allocated-but-zero instead
// of nil. A type already on the path stops the walk, so a recursive
// embed allocates once, not forever.
func allocateUnexportedEmbedPointers(dst any) {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return
	}
	if opaque(rv.Type().Elem()) {
		return // a custom UnmarshalJSON owns the destination's fields
	}
	allocateEmbedPointersSeen(rv.Elem(), map[reflect.Type]bool{})
}

func allocateEmbedPointersSeen(v reflect.Value, seen map[reflect.Type]bool) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct || !v.CanAddr() {
		return
	}
	t := v.Type()
	if seen[t] {
		return
	}
	seen[t] = true
	defer delete(seen, t)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Tag.Get("json") == "-" {
			continue
		}
		fv := v.Field(i)
		if f.Anonymous {
			et := f.Type
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() != reflect.Struct {
				continue
			}
			if f.Type.Kind() == reflect.Pointer {
				if fv.IsNil() {
					if f.IsExported() {
						continue
					}
					nv := reflect.New(et)
					switch {
					case fv.CanSet():
						fv.Set(nv)
					case fv.CanAddr():
						reflect.NewAt(f.Type, unsafe.Pointer(fv.UnsafeAddr())).Elem().Set(nv)
					default:
						continue
					}
				}
				if !opaque(et) {
					allocateEmbedPointersSeen(fv, seen)
				}
				continue
			}
			if !opaque(et) {
				allocateEmbedPointersSeen(fv, seen)
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		switch f.Type.Kind() {
		case reflect.Struct:
			if !opaque(f.Type) {
				allocateEmbedPointersSeen(fv, seen)
			}
		case reflect.Pointer:
			if f.Type.Elem().Kind() == reflect.Struct && !fv.IsNil() && !opaque(f.Type.Elem()) {
				allocateEmbedPointersSeen(fv, seen)
			}
		}
	}
}

// walk returns the path of the first unknown key under raw, if any.
func walk(raw []byte, t reflect.Type, path string) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", false
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if s, ok := shaperOf(t); ok {
		inner := s.JSONInner()
		if inner == nil {
			return "", false
		}
		return walk(raw, inner, path)
	}
	if k, ok := keyedOf(t); ok {
		keys := k.JSONKeys()
		ms, ok := members(raw)
		if !ok {
			return "", false
		}
		for _, m := range ms {
			if !hasKeyFold(keys, m.key) {
				return join(path, m.key), true
			}
		}
		return "", false
	}
	if opaque(t) {
		return "", false
	}
	switch t.Kind() {
	case reflect.Struct:
		fields := structFields(t)
		ms, ok := members(raw)
		if !ok {
			return "", false
		}
		for _, m := range ms {
			ft, found := lookupField(fields, m.key)
			if !found {
				return join(path, m.key), true
			}
			if p, bad := walk(m.val, ft, join(path, m.key)); bad {
				return p, true
			}
		}
	case reflect.Map:
		// Visit the values whatever the key kind: members reports the
		// JSON object keys as strings even for map[int]T, and an unknown
		// key inside a wrapped value must not slip through just
		// because the map's keys are not strings.
		ms, ok := members(raw)
		if !ok {
			return "", false
		}
		for _, m := range ms {
			if p, bad := walk(m.val, t.Elem(), join(path, m.key)); bad {
				return p, true
			}
		}
	case reflect.Slice, reflect.Array:
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return "", false
		}
		for i, it := range items {
			if p, bad := walk(it, t.Elem(), path+"["+strconv.Itoa(i)+"]"); bad {
				return p, true
			}
		}
	}
	return "", false
}

type member struct {
	key string
	val json.RawMessage
}

// members lists the keys of a JSON object in document order.
func members(raw []byte) ([]member, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	var out []member
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		k, ok := tok.(string)
		if !ok {
			return nil, false
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		out = append(out, member{k, v})
	}
	return out, true
}

type fieldInfo struct {
	name string
	typ  reflect.Type
}

var fieldsCache sync.Map // reflect.Type -> []fieldInfo

type structCand struct {
	name   string
	typ    reflect.Type
	tagged bool
}

// structFields lists the JSON names a struct accepts, flattening embedded
// structs that have no json name using encoding/json's breadth-first
// dominance rules (shallower fields shadow deeper ones).
func structFields(t reflect.Type) []fieldInfo {
	if v, ok := fieldsCache.Load(t); ok {
		return v.([]fieldInfo)
	}
	byName := map[string][]structCand{}
	var order []string
	seenType := map[reflect.Type]bool{}
	current := []reflect.Type{t}
	for len(current) > 0 {
		var next []reflect.Type
		level := map[string][]structCand{}
		for _, st := range current {
			if seenType[st] {
				continue
			}
			seenType[st] = true
			for i := 0; i < st.NumField(); i++ {
				f := st.Field(i)
				if f.Anonymous {
					ft := f.Type
					if ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if !f.IsExported() && ft.Kind() != reflect.Struct {
						// encoding/json ignores embedded fields of
						// unexported non-struct types...
						continue
					}
					// ...but keeps embedded fields of unexported struct
					// types: their exported fields may be promoted, and a
					// json tag turns the field itself into a named one.
				} else if !f.IsExported() {
					continue
				}
				tag := f.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				if f.Anonymous && name == "" {
					ft := f.Type
					if ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if ft.Kind() == reflect.Struct && !opaque(ft) && !isWrapper(ft) {
						next = append(next, ft)
						continue
					}
				}
				tagged := name != ""
				if !tagged {
					name = f.Name
				}
				if _, shadowed := byName[name]; shadowed {
					continue
				}
				if _, seenAtLevel := level[name]; !seenAtLevel {
					order = append(order, name)
				}
				level[name] = append(level[name], structCand{name, f.Type, tagged})
			}
		}
		for name, cs := range level {
			byName[name] = cs
		}
		current = next
	}
	var out []fieldInfo
	for _, name := range order {
		if f, ok := dominantCandidate(byName[name]); ok {
			out = append(out, fieldInfo{f.name, f.typ})
		}
	}
	fieldsCache.Store(t, out)
	return out
}

func dominantCandidate(cs []structCand) (structCand, bool) {
	if len(cs) == 1 {
		return cs[0], true
	}
	var tagged []structCand
	for _, c := range cs {
		if c.tagged {
			tagged = append(tagged, c)
		}
	}
	if len(tagged) == 1 {
		return tagged[0], true
	}
	return structCand{}, false
}

// lookupField matches a key like encoding/json: exact first, then
// case-insensitively.
func lookupField(fs []fieldInfo, key string) (reflect.Type, bool) {
	for _, f := range fs {
		if f.name == key {
			return f.typ, true
		}
	}
	for _, f := range fs {
		if strings.EqualFold(f.name, key) {
			return f.typ, true
		}
	}
	return nil, false
}

func hasKeyFold(keys []string, k string) bool {
	for _, x := range keys {
		if strings.EqualFold(x, k) {
			return true
		}
	}
	return false
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}
