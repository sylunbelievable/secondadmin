package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
)

type parameter struct {
	name, location string
	field          reflect.StructField
}

type binding struct {
	params   []parameter
	body     reflect.Type
	indices  [][]int
	required []string
}

func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "" {
		return f.Name
	}
	return name
}

func fields(t reflect.Type) []reflect.StructField {
	var out []reflect.StructField
	for _, f := range reflect.VisibleFields(t) {
		if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("json") == "" {
			continue
		}
		if len(f.Index) > 1 {
			parent := t.Field(f.Index[0])
			if parent.Type.Kind() != reflect.Struct || parent.Tag.Get("json") != "" {
				continue
			}
		}
		if f.IsExported() {
			out = append(out, f)
		}
	}
	return out
}

// Compile a JSON-only projection once. Body fields can never overwrite a URL parameter.
func describe(t reflect.Type, path string) (binding, error) {
	var b binding
	if t.Kind() != reflect.Struct {
		return b, fmt.Errorf("input %v must be a struct", t)
	}
	var body []reflect.StructField
	bound := map[string]bool{}
	for _, f := range fields(t) {
		loc, name := "path", f.Tag.Get("path")
		if name == "" {
			loc, name = "query", f.Tag.Get("query")
		}
		if name != "" {
			if loc == "path" && !strings.Contains(path, "{"+name+"}") {
				return b, fmt.Errorf("missing path parameter %q", name)
			}
			key := loc + ":" + name
			if bound[key] {
				return b, fmt.Errorf("duplicate %s parameter %q", loc, name)
			}
			bound[key] = true
			b.params = append(b.params, parameter{name, loc, f})
			continue
		}
		if jsonName(f) == "-" {
			continue
		}
		if f.Tag.Get("required") == "true" {
			b.required = append(b.required, jsonName(f))
		}
		b.indices = append(b.indices, f.Index)
		f.Anonymous = false
		body = append(body, f)
	}
	for _, part := range strings.Split(path, "/") {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") && !bound["path:"+part[1:len(part)-1]] {
			return b, fmt.Errorf("unbound parameter %s", part)
		}
	}
	if len(body) > 0 {
		b.body = reflect.StructOf(body)
	}
	return b, nil
}

func (b binding) decode(r *http.Request, dst reflect.Value) error {
	q := r.URL.Query()
	for _, p := range b.params {
		s := r.PathValue(p.name)
		if p.location == "query" {
			if !q.Has(p.name) && p.field.Tag.Get("required") != "true" {
				continue
			}
			s = q.Get(p.name)
		}
		if s == "" || !parseParam(dst.FieldByIndex(p.field.Index), s) {
			code := "INVALID_" + strings.ToUpper(p.location) + "_PARAM"
			if p.field.Type.Kind() == reflect.Uint64 {
				code = "INVALID_PATH_PARAM"
			}
			return apperr.BadRequest(code, "invalid parameter "+p.name)
		}
	}
	if b.body == nil {
		return nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return apperr.PayloadTooLarge("")
		}
		return invalidJSON()
	}
	body := reflect.New(b.body)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(body.Interface()); err != nil || dec.Decode(new(any)) != io.EOF || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return invalidJSON()
	}
	if len(b.required) > 0 {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return invalidJSON()
		}
		for _, name := range b.required {
			if v := obj[name]; v == nil || string(v) == "null" {
				return apperr.BadRequest("INVALID_JSON", "missing required field "+name)
			}
		}
	}
	for i, index := range b.indices {
		dst.FieldByIndex(index).Set(body.Elem().Field(i))
	}
	return nil
}

func invalidJSON() error { return apperr.BadRequest("INVALID_JSON", "invalid JSON body") }
func parseParam(v reflect.Value, s string) bool {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return parseParam(v.Elem(), s)
	case reflect.String:
		v.SetString(s)
	case reflect.Uint64:
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil || n == 0 {
			return false
		}
		v.SetUint(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32:
		n, err := strconv.ParseUint(s, 10, v.Type().Bits())
		if err != nil {
			return false
		}
		v.SetUint(n)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(s, 10, v.Type().Bits())
		if err != nil {
			return false
		}
		v.SetInt(n)
	case reflect.Bool:
		n, err := strconv.ParseBool(s)
		if err != nil {
			return false
		}
		v.SetBool(n)
	default:
		return false
	}
	return true
}
