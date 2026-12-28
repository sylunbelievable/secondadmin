package httpapi

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/wire"
)

type OpenAPIInfo struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

type object map[string]any
type schemas map[string]object

// schemaName 将 Go 反射类型名（含泛型参数路径）规范化为符合 OpenAPI 3.1 规范的组件键名。
func schemaName(t reflect.Type) string {
	raw := t.Name()
	if raw == "" {
		return ""
	}
	if !strings.ContainsAny(raw, "[]/*, ") {
		return raw
	}
	cleaned := strings.ReplaceAll(raw, "github.com/sylunbelievable/secondadmin/server/internal/modules/", "")
	cleaned = strings.ReplaceAll(cleaned, "github.com/sylunbelievable/secondadmin/server/internal/", "")
	var b strings.Builder
	prevUnderscore := false
	for _, r := range cleaned {
		valid := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-'
		if valid {
			b.WriteRune(r)
			prevUnderscore = false
			continue
		}
		if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func ref(name string) object { return object{"$ref": "#/components/schemas/" + name} }
func (s schemas) schema(t reflect.Type, quoted bool) object {
	if t == reflect.TypeFor[time.Time]() {
		return object{"type": "string", "format": "date-time"}
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return object{}
	}
	if t.Kind() == reflect.Pointer {
		return object{"anyOf": []object{s.schema(t.Elem(), quoted), {"type": "null"}}}
	}
	if quoted {
		return object{"type": "string"}
	}
	switch t.Kind() {
	case reflect.Struct:
		name := schemaName(t)
		if name == "" {
			return s.structure(t, false)
		}
		if _, ok := s[name]; !ok {
			s[name] = nil
			s[name] = s.structure(t, false)
		}
		return ref(name)
	case reflect.Map:
		return object{"type": "object", "additionalProperties": s.schema(t.Elem(), false)}
	case reflect.Array, reflect.Slice:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return object{"type": "string", "contentEncoding": "base64"}
		}
		return object{"type": "array", "items": s.schema(t.Elem(), false)}
	case reflect.Bool:
		return object{"type": "boolean"}
	case reflect.String:
		return object{"type": "string"}
	case reflect.Float32, reflect.Float64:
		return object{"type": "number"}
	case reflect.Interface:
		return object{}
	default:
		return object{"type": "integer"}
	}
}

func (s schemas) structure(t reflect.Type, input bool) object {
	props := object{}
	var required []string
	for _, f := range fields(t) {
		name := jsonName(f)
		if name == "-" {
			continue
		}
		tag := f.Tag.Get("json") + ","
		props[name] = s.schema(f.Type, strings.Contains(tag, ",string,"))
		if f.Tag.Get("required") == "true" || !input && !strings.Contains(tag, ",omitempty,") {
			required = append(required, name)
		}
	}
	schema := object{"type": "object", "properties": props}
	if input {
		schema["additionalProperties"] = false
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func content(schema object) object { return object{"application/json": object{"schema": schema}} }
func (r *Registry) OpenAPI31(info OpenAPIInfo) ([]byte, error) {
	paths := map[string]object{}
	s := schemas{}
	failure := s.schema(reflect.TypeFor[wire.Failure](), false)
	for _, c := range r.operations {
		responses := object{}
		for _, status := range []string{"400", "401", "403", "404", "405", "409", "413", "429", "500", "503"} {
			responses[status] = object{"description": "Request failed", "content": content(failure)}
		}
		ok := object{"description": "Success"}
		if c.SuccessStatus != 204 {
			ok["content"] = content(object{"type": "object", "required": []string{"code", "requestId", "data"}, "properties": object{
				"code": object{"type": "string", "const": "OK"}, "requestId": object{"type": "string"}, "data": s.schema(c.output, false),
			}})
		}
		responses[strconv.Itoa(c.SuccessStatus)] = ok
		security := []object{}
		if c.Access != AccessPublic {
			security = []object{{"bearerAuth": []string{}}, {"cookieAuth": []string{}}}
		}
		op := object{"operationId": c.ID, "summary": c.Summary, "description": c.Description, "security": security, "responses": responses}
		if len(c.Tags) > 0 {
			op["tags"] = c.Tags
		}
		var params []object
		for _, p := range c.input.params {
			schema := s.schema(p.field.Type, false)
			if p.field.Type.Kind() == reflect.Uint64 {
				schema["minimum"] = 1
			}
			params = append(params, object{"name": p.name, "in": p.location, "required": p.location == "path" || p.field.Tag.Get("required") == "true", "schema": schema})
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if c.input.body != nil {
			op["requestBody"] = object{"required": true, "content": content(s.structure(c.input.body, true))}
		}
		if paths[c.Path] == nil {
			paths[c.Path] = object{}
		}
		paths[c.Path][strings.ToLower(c.Method)] = op
	}
	doc := object{"openapi": "3.1.0", "info": info, "paths": paths, "components": object{
		"schemas": s, "securitySchemes": object{"bearerAuth": object{"type": "http", "scheme": "bearer"}, "cookieAuth": object{"type": "apiKey", "in": "cookie", "name": "session"}}}}
	return json.MarshalIndent(doc, "", "  ")
}
