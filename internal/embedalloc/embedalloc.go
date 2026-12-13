// Package embedalloc pre-allocates nil unexported embedded struct pointers
// before encoding/json decodes into an addressable struct value.
package embedalloc

import (
	"reflect"
	"unsafe"
)

type embedVisit struct {
	ptr uintptr
	typ reflect.Type
}

// UnexportedEmbedPointers allocates every nil anonymous embedded pointer to a
// struct of an unexported type reachable under v without allocating a named
// pointer or entering slices, maps, interfaces, or types for which skip(t)
// returns true (e.g. types with custom UnmarshalJSON). Tagged anonymous embeds
// to unexported *inner structs are still allocated when decoding structs so
// valid non-null payloads decode (caller recover handles null if needed).
func UnexportedEmbedPointers(v reflect.Value, skip func(reflect.Type) bool) {
	walk(v, skip, map[embedVisit]bool{}, map[reflect.Type]bool{})
}

func walk(v reflect.Value, skip func(reflect.Type) bool, seen map[embedVisit]bool, activeAnon map[reflect.Type]bool) {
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
	if skip != nil && skip(t) {
		return
	}
	vis := embedVisit{ptr: v.UnsafeAddr(), typ: t}
	if seen[vis] || activeAnon[t] {
		return
	}
	seen[vis] = true
	defer delete(seen, vis)
	activeAnon[t] = true
	defer delete(activeAnon, t)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		fv := v.Field(i)
		if f.Anonymous {
			et := f.Type
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() != reflect.Struct {
				continue
			}
			if f.Type.Kind() == reflect.Pointer {
				if fv.IsNil() {
					if f.IsExported() || activeAnon[et] {
						continue // encoding/json allocates exported embeds itself; avoid allocating recursive anonymous embeds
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
				walk(fv, skip, seen, activeAnon)
				continue
			}
			walk(fv, skip, seen, activeAnon)
			continue
		}
		if !f.IsExported() {
			continue
		}
		switch f.Type.Kind() {
		case reflect.Struct:
			walk(fv, skip, seen, map[reflect.Type]bool{})
		case reflect.Pointer:
			if f.Type.Elem().Kind() == reflect.Struct && !fv.IsNil() {
				walk(fv, skip, seen, map[reflect.Type]bool{})
			}
		}
	}
}
