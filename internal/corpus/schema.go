//go:build pengoracle

package corpus

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"sort"
)

// Schema is a JSON Schema (draft 2020-12) restricted to the keywords
// corpus/schema/*.json use. A keyword it does not know is an error when
// the schema is compiled, so a schema change cannot go unchecked.
type Schema struct {
	root any
}

// annotationKeywords carry no validation.
var annotationKeywords = map[string]bool{"$schema": true, "$id": true, "title": true, "description": true}

// validationKeywords are the keywords Validate implements.
var validationKeywords = map[string]bool{
	"type": true, "required": true, "additionalProperties": true, "properties": true,
	"pattern": true, "enum": true, "const": true, "items": true, "minItems": true,
	"maxItems": true, "oneOf": true, "minimum": true, "minProperties": true, "maxProperties": true,
}

// CompileSchema parses a schema document and checks it uses only known
// keywords.
func CompileSchema(data []byte) (*Schema, error) {
	v, err := Decode(data)
	if err != nil {
		return nil, err
	}
	if err := checkKeywords("#", v); err != nil {
		return nil, err
	}
	return &Schema{root: v}, nil
}

func checkKeywords(path string, s any) error {
	m, ok := s.(map[string]any)
	if !ok {
		if _, isBool := s.(bool); isBool {
			return nil
		}
		return fmt.Errorf("schema %s: not an object", path)
	}
	for k, v := range m {
		switch {
		case annotationKeywords[k]:
		case !validationKeywords[k]:
			return fmt.Errorf("schema %s: unsupported keyword %q", path, k)
		case k == "properties":
			props, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("schema %s/properties: not an object", path)
			}
			for name, p := range props {
				if err := checkKeywords(path+"/properties/"+name, p); err != nil {
					return err
				}
			}
		case k == "items" || k == "additionalProperties":
			if err := checkKeywords(path+"/"+k, v); err != nil {
				return err
			}
		case k == "oneOf":
			list, ok := v.([]any)
			if !ok {
				return fmt.Errorf("schema %s/oneOf: not an array", path)
			}
			for i, p := range list {
				if err := checkKeywords(fmt.Sprintf("%s/oneOf/%d", path, i), p); err != nil {
					return err
				}
			}
		case k == "pattern":
			p, ok := v.(string)
			if !ok {
				return fmt.Errorf("schema %s/pattern: not a string", path)
			}
			if _, err := regexp.Compile(p); err != nil {
				return fmt.Errorf("schema %s/pattern: %w", path, err)
			}
		}
	}
	return nil
}

// Validate checks a decoded JSON value against the schema and returns
// the first violation found, with its JSON path.
func (s *Schema) Validate(v any) error {
	return validate("$", s.root, v)
}

func validate(path string, schema, v any) error {
	if b, ok := schema.(bool); ok {
		if !b {
			return fmt.Errorf("%s: not allowed", path)
		}
		return nil
	}
	m := schema.(map[string]any)
	if t, ok := m["type"].(string); ok && !hasType(v, t) {
		return fmt.Errorf("%s: want type %s, got %s", path, t, show(v))
	}
	if c, ok := m["const"]; ok && !Equal(c, v) {
		return fmt.Errorf("%s: want %s, got %s", path, show(c), show(v))
	}
	if list, ok := m["enum"].([]any); ok {
		found := false
		for _, e := range list {
			if Equal(e, v) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s: %s is not one of %s", path, show(v), show(list))
		}
	}
	if p, ok := m["pattern"].(string); ok {
		if str, isStr := v.(string); isStr && !regexp.MustCompile(p).MatchString(str) {
			return fmt.Errorf("%s: %q does not match %s", path, str, p)
		}
	}
	if min, ok := m["minimum"].(json.Number); ok {
		if n, isNum := v.(json.Number); isNum && compareNumbers(n, min) < 0 {
			return fmt.Errorf("%s: %s is less than %s", path, n, min)
		}
	}
	if obj, isObj := v.(map[string]any); isObj {
		if err := validateObject(path, m, obj); err != nil {
			return err
		}
	}
	if arr, isArr := v.([]any); isArr {
		if n, ok := m["minItems"].(json.Number); ok && compareNumbers(json.Number(fmt.Sprint(len(arr))), n) < 0 {
			return fmt.Errorf("%s: %d items, want at least %s", path, len(arr), n)
		}
		if n, ok := m["maxItems"].(json.Number); ok && compareNumbers(json.Number(fmt.Sprint(len(arr))), n) > 0 {
			return fmt.Errorf("%s: %d items, want at most %s", path, len(arr), n)
		}
		if items, ok := m["items"]; ok {
			for i, e := range arr {
				if err := validate(fmt.Sprintf("%s[%d]", path, i), items, e); err != nil {
					return err
				}
			}
		}
	}
	if list, ok := m["oneOf"].([]any); ok {
		var matched int
		var errs []string
		for _, sub := range list {
			if err := validate(path, sub, v); err == nil {
				matched++
			} else {
				errs = append(errs, err.Error())
			}
		}
		if matched != 1 {
			return fmt.Errorf("%s: matches %d of the oneOf alternatives, want exactly 1 (%v)", path, matched, errs)
		}
	}
	return nil
}

func validateObject(path string, m map[string]any, obj map[string]any) error {
	if req, ok := m["required"].([]any); ok {
		for _, r := range req {
			if _, present := obj[r.(string)]; !present {
				return fmt.Errorf("%s: missing required %q", path, r)
			}
		}
	}
	if n, ok := m["minProperties"].(json.Number); ok && compareNumbers(json.Number(fmt.Sprint(len(obj))), n) < 0 {
		return fmt.Errorf("%s: %d properties, want at least %s", path, len(obj), n)
	}
	if n, ok := m["maxProperties"].(json.Number); ok && compareNumbers(json.Number(fmt.Sprint(len(obj))), n) > 0 {
		return fmt.Errorf("%s: %d properties, want at most %s", path, len(obj), n)
	}
	props, _ := m["properties"].(map[string]any)
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if sub, ok := props[k]; ok {
			if err := validate(path+"."+k, sub, obj[k]); err != nil {
				return err
			}
			continue
		}
		if ap, ok := m["additionalProperties"]; ok {
			if err := validate(path+"."+k, ap, obj[k]); err != nil {
				return fmt.Errorf("%s.%s: additional property not allowed", path, k)
			}
		}
	}
	return nil
}

func hasType(v any, t string) bool {
	switch t {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	case "number":
		_, ok := v.(json.Number)
		return ok
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		_, err := canonicalInt(string(n))
		return err == nil
	}
	return false
}

func compareNumbers(a, b json.Number) int {
	x, _, errA := big.ParseFloat(string(a), 10, 256, big.ToNearestEven)
	y, _, errB := big.ParseFloat(string(b), 10, 256, big.ToNearestEven)
	if errA != nil || errB != nil {
		return 0
	}
	return x.Cmp(y)
}
