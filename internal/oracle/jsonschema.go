//go:build pengoracle

package oracle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Schema is a compiled JSON Schema (draft 2020-12 subset).
//
// It supports exactly the keywords that rs/schema/peng-migrate.schema.json
// and corpus/schema/*.schema.json use: type, required, properties,
// additionalProperties (a boolean), enum, const, pattern, items, minItems,
// maxItems, minimum, minProperties, maxProperties, $ref to #/$defs/...,
// anyOf, oneOf, allOf, not and if/then/else, plus the annotations $schema,
// $id, $defs, title and description. Any other keyword is a compile
// error, so a schema cannot silently outgrow the validator.
type Schema struct {
	root map[string]any
	defs map[string]any
	re   map[string]*regexp.Regexp
}

// annotations are keywords that do not constrain an instance.
var annotations = map[string]bool{"$schema": true, "$id": true, "$defs": true, "title": true, "description": true}

// assertions are the keywords the validator implements.
var assertions = map[string]bool{
	"type": true, "required": true, "properties": true, "additionalProperties": true,
	"enum": true, "const": true, "pattern": true, "items": true, "minItems": true,
	"maxItems": true, "minimum": true, "minProperties": true, "maxProperties": true,
	"$ref": true, "anyOf": true, "oneOf": true, "allOf": true, "not": true,
	"if": true, "then": true, "else": true,
}

// CompileSchema parses and checks a schema document.
func CompileSchema(data []byte) (*Schema, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("schema: root is not an object")
	}
	s := &Schema{root: root, defs: map[string]any{}, re: map[string]*regexp.Regexp{}}
	if d, ok := root["$defs"]; ok {
		defs, ok := d.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("schema: $defs is not an object")
		}
		s.defs = defs
	}
	if err := s.check(root, "#"); err != nil {
		return nil, err
	}
	for name, d := range s.defs {
		if err := s.check(d, "#/$defs/"+name); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// check verifies one (sub)schema: known keywords with well-formed values.
func (s *Schema) check(v any, at string) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("schema %s: a schema must be an object", at)
	}
	keys := sortedKeys(m)
	for _, k := range keys {
		val := m[k]
		where := at + "/" + k
		switch {
		case annotations[k]:
			if k == "$defs" && at != "#" {
				return fmt.Errorf("schema %s: $defs only at the root", where)
			}
		case !assertions[k]:
			return fmt.Errorf("schema %s: unsupported keyword %q", at, k)
		}
		switch k {
		case "type":
			if _, err := typeList(val); err != nil {
				return fmt.Errorf("schema %s: %w", where, err)
			}
		case "required":
			if _, err := stringList(val); err != nil {
				return fmt.Errorf("schema %s: %w", where, err)
			}
		case "properties":
			props, ok := val.(map[string]any)
			if !ok {
				return fmt.Errorf("schema %s: not an object", where)
			}
			for _, p := range sortedKeys(props) {
				if err := s.check(props[p], where+"/"+p); err != nil {
					return err
				}
			}
		case "additionalProperties":
			if _, ok := val.(bool); !ok {
				return fmt.Errorf("schema %s: only a boolean is supported", where)
			}
		case "enum":
			if _, ok := val.([]any); !ok {
				return fmt.Errorf("schema %s: not an array", where)
			}
		case "pattern":
			p, ok := val.(string)
			if !ok {
				return fmt.Errorf("schema %s: not a string", where)
			}
			re, err := regexp.Compile(p)
			if err != nil {
				return fmt.Errorf("schema %s: %w", where, err)
			}
			s.re[p] = re
		case "items", "not", "if", "then", "else":
			if err := s.check(val, where); err != nil {
				return err
			}
		case "minItems", "maxItems", "minProperties", "maxProperties":
			if _, err := nonNegInt(val); err != nil {
				return fmt.Errorf("schema %s: %w", where, err)
			}
		case "minimum":
			if _, ok := val.(json.Number); !ok {
				return fmt.Errorf("schema %s: not a number", where)
			}
		case "$ref":
			r, ok := val.(string)
			if !ok {
				return fmt.Errorf("schema %s: not a string", where)
			}
			if _, err := s.resolve(r); err != nil {
				return fmt.Errorf("schema %s: %w", where, err)
			}
		case "anyOf", "oneOf", "allOf":
			list, ok := val.([]any)
			if !ok || len(list) == 0 {
				return fmt.Errorf("schema %s: not a non-empty array", where)
			}
			for i, sub := range list {
				if err := s.check(sub, where+"/"+strconv.Itoa(i)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// resolve returns the schema a $ref names. Only "#/$defs/<name>" is
// supported.
func (s *Schema) resolve(ref string) (any, error) {
	name, ok := strings.CutPrefix(ref, "#/$defs/")
	if !ok || strings.Contains(name, "/") {
		return nil, fmt.Errorf("unsupported $ref %q (only #/$defs/<name>)", ref)
	}
	d, ok := s.defs[name]
	if !ok {
		return nil, fmt.Errorf("$ref %q: no such definition", ref)
	}
	return d, nil
}

// ValidateJSON validates a JSON document against the schema.
func (s *Schema) ValidateJSON(data []byte) error {
	v, err := decodeJSON(data)
	if err != nil {
		return err
	}
	return s.Validate(v)
}

// Validate validates a decoded instance (as decodeJSON produces it:
// numbers are json.Number) against the schema.
func (s *Schema) Validate(instance any) error {
	return s.validate(s.root, instance, "")
}

// ValidateRef validates a decoded instance against one of the schema's
// definitions, given as "#/$defs/<name>".
func (s *Schema) ValidateRef(ref string, instance any) error {
	d, err := s.resolve(ref)
	if err != nil {
		return err
	}
	return s.validate(d, instance, "")
}

func (s *Schema) validate(schema, v any, at string) error {
	m := schema.(map[string]any)
	loc := at
	if loc == "" {
		loc = "/"
	}
	for _, k := range sortedKeys(m) {
		kv := m[k]
		switch k {
		case "type":
			types, _ := typeList(kv)
			if !hasType(v, types) {
				return fmt.Errorf("%s: %s is not of type %s", loc, jsonKind(v), strings.Join(types, "|"))
			}
		case "required":
			obj, ok := v.(map[string]any)
			if !ok {
				continue
			}
			names, _ := stringList(kv)
			for _, n := range names {
				if _, ok := obj[n]; !ok {
					return fmt.Errorf("%s: missing required property %q", loc, n)
				}
			}
		case "properties":
			obj, ok := v.(map[string]any)
			if !ok {
				continue
			}
			props := kv.(map[string]any)
			for _, p := range sortedKeys(props) {
				if pv, ok := obj[p]; ok {
					if err := s.validate(props[p], pv, at+"/"+p); err != nil {
						return err
					}
				}
			}
		case "additionalProperties":
			obj, ok := v.(map[string]any)
			if !ok || kv.(bool) {
				continue
			}
			props, _ := m["properties"].(map[string]any)
			for _, p := range sortedKeys(obj) {
				if _, ok := props[p]; !ok {
					return fmt.Errorf("%s: property %q is not allowed", loc, p)
				}
			}
		case "enum":
			found := false
			for _, e := range kv.([]any) {
				if jsonEqual(e, v) {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("%s: value %s is not in the enum", loc, compact(v))
			}
		case "const":
			if !jsonEqual(kv, v) {
				return fmt.Errorf("%s: value %s is not %s", loc, compact(v), compact(kv))
			}
		case "pattern":
			str, ok := v.(string)
			if !ok {
				continue
			}
			if !s.re[kv.(string)].MatchString(str) {
				return fmt.Errorf("%s: %q does not match pattern %q", loc, str, kv)
			}
		case "items":
			arr, ok := v.([]any)
			if !ok {
				continue
			}
			for i, e := range arr {
				if err := s.validate(kv, e, at+"/"+strconv.Itoa(i)); err != nil {
					return err
				}
			}
		case "minItems", "maxItems":
			arr, ok := v.([]any)
			if !ok {
				continue
			}
			n, _ := nonNegInt(kv)
			if (k == "minItems" && len(arr) < n) || (k == "maxItems" && len(arr) > n) {
				return fmt.Errorf("%s: %d items violates %s %d", loc, len(arr), k, n)
			}
		case "minProperties", "maxProperties":
			obj, ok := v.(map[string]any)
			if !ok {
				continue
			}
			n, _ := nonNegInt(kv)
			if (k == "minProperties" && len(obj) < n) || (k == "maxProperties" && len(obj) > n) {
				return fmt.Errorf("%s: %d properties violates %s %d", loc, len(obj), k, n)
			}
		case "minimum":
			num, ok := v.(json.Number)
			if !ok {
				continue
			}
			if numRat(num).Cmp(numRat(kv.(json.Number))) < 0 {
				return fmt.Errorf("%s: %s is less than the minimum %s", loc, num, kv)
			}
		case "$ref":
			d, _ := s.resolve(kv.(string))
			if err := s.validate(d, v, at); err != nil {
				return err
			}
		case "allOf":
			for _, sub := range kv.([]any) {
				if err := s.validate(sub, v, at); err != nil {
					return err
				}
			}
		case "anyOf", "oneOf":
			var errs []string
			passed := 0
			for _, sub := range kv.([]any) {
				if err := s.validate(sub, v, at); err != nil {
					errs = append(errs, err.Error())
				} else {
					passed++
				}
			}
			if passed == 0 {
				return fmt.Errorf("%s: matches no branch of %s: [%s]", loc, k, strings.Join(errs, "; "))
			}
			if k == "oneOf" && passed > 1 {
				return fmt.Errorf("%s: matches %d branches of oneOf, want exactly 1", loc, passed)
			}
		case "not":
			if s.validate(kv, v, at) == nil {
				return fmt.Errorf("%s: matches a schema it must not match (%s)", loc, compact(kv))
			}
		case "if":
			branch := "else"
			if s.validate(kv, v, at) == nil {
				branch = "then"
			}
			if sub, ok := m[branch]; ok {
				if err := s.validate(sub, v, at); err != nil {
					return fmt.Errorf("%s: if/%s: %w", loc, branch, err)
				}
			}
		}
	}
	return nil
}

// decodeJSON decodes one JSON value, keeping numbers as json.Number.
func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("trailing data after the JSON value")
	}
	return v, nil
}

var schemaTypes = map[string]bool{"null": true, "boolean": true, "object": true, "array": true, "number": true, "string": true, "integer": true}

func typeList(v any) ([]string, error) {
	var out []string
	switch t := v.(type) {
	case string:
		out = []string{t}
	case []any:
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("type list has a non-string")
			}
			out = append(out, s)
		}
	default:
		return nil, fmt.Errorf("type must be a string or an array")
	}
	for _, t := range out {
		if !schemaTypes[t] {
			return nil, fmt.Errorf("unknown type %q", t)
		}
	}
	return out, nil
}

func stringList(v any) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("not an array")
	}
	out := make([]string, len(list))
	for i, e := range list {
		s, ok := e.(string)
		if !ok {
			return nil, fmt.Errorf("item %d is not a string", i)
		}
		out[i] = s
	}
	return out, nil
}

func nonNegInt(v any) (int, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("not a number")
	}
	i, err := strconv.Atoi(n.String())
	if err != nil || i < 0 {
		return 0, fmt.Errorf("not a non-negative integer: %s", n)
	}
	return i, nil
}

func jsonKind(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case json.Number:
		if numRat(x).IsInt() {
			return "integer"
		}
		return "number"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func hasType(v any, types []string) bool {
	kind := jsonKind(v)
	for _, t := range types {
		if t == kind || (t == "number" && kind == "integer") {
			return true
		}
	}
	return false
}

// numRat is the exact value of a JSON number.
func numRat(n json.Number) *big.Rat {
	r, ok := new(big.Rat).SetString(n.String())
	if !ok {
		return new(big.Rat)
	}
	return r
}

// jsonEqual is JSON value equality: numbers compare by value, objects
// by their members, arrays element-wise.
func jsonEqual(a, b any) bool {
	switch x := a.(type) {
	case json.Number:
		y, ok := b.(json.Number)
		return ok && numRat(x).Cmp(numRat(y)) == 0
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !jsonEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, xv := range x {
			yv, ok := y[k]
			if !ok || !jsonEqual(xv, yv) {
				return false
			}
		}
		return true
	default:
		return a == b
	}
}

func compact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
