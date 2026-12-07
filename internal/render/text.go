package render

import (
	"reflect"

	"github.com/kawasima/chroniclr/internal/plain"
)

// What a record holds is shown as package plain writes it: a field its
// type tags render:"text" by plain.Text, and any other by plain.Line, so
// a field nobody thought about is one line. Names of files are written by
// Word.

// readable returns a copy of v, records and what holds them, with every
// string written as its field's shape says. Rendering starts from it, so
// no string reaches the output another way.
func readable[T any](v T) T {
	src := reflect.ValueOf(&v).Elem()
	dst := reflect.New(src.Type()).Elem()
	copyReadable(dst, src, false)
	return dst.Interface().(T)
}

func copyReadable(dst, src reflect.Value, text bool) {
	switch src.Kind() {
	case reflect.Pointer:
		if !src.IsNil() {
			p := reflect.New(src.Type().Elem())
			copyReadable(p.Elem(), src.Elem(), text)
			dst.Set(p)
		}
	case reflect.Struct:
		dst.Set(src)
		for i := range src.NumField() {
			if f := src.Type().Field(i); f.IsExported() {
				copyReadable(dst.Field(i), src.Field(i), f.Tag.Get("render") == "text")
			}
		}
	case reflect.Slice:
		if !src.IsNil() {
			s := reflect.MakeSlice(src.Type(), src.Len(), src.Len())
			for i := range src.Len() {
				copyReadable(s.Index(i), src.Index(i), text)
			}
			dst.Set(s)
		}
	case reflect.Map:
		if !src.IsNil() {
			m := reflect.MakeMapWithSize(src.Type(), src.Len())
			for it := src.MapRange(); it.Next(); {
				k, e := reflect.New(src.Type().Key()).Elem(), reflect.New(src.Type().Elem()).Elem()
				copyReadable(k, it.Key(), false)
				copyReadable(e, it.Value(), false)
				m.SetMapIndex(k, e)
			}
			dst.Set(m)
		}
	case reflect.String:
		if text {
			dst.SetString(plain.Text(src.String()))
		} else {
			dst.SetString(plain.Line(src.String()))
		}
	default:
		dst.Set(src)
	}
}
