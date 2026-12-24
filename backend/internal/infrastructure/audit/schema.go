// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
)

// Kind is the JSON type of a snapshot field.
type Kind string

const (
	KindString      Kind = "string"
	KindBoolean     Kind = "boolean"
	KindStringArray Kind = "string_array"
	KindObjectArray Kind = "object_array"
)

// Field describes one field of a closed snapshot object. Every field is required; Nullable lets
// it hold null. Items describes the objects of a KindObjectArray field.
type Field struct {
	Kind     Kind
	Nullable bool
	Enum     []string
	Items    map[string]Field
}

// Schema is a closed snapshot schema: a snapshot must have exactly these fields.
type Schema struct {
	ObjectType domain.AuditObjectType
	Fields     map[string]Field
}

// Validate checks a snapshot against the schema. Errors name the field and rule, never a value.
func (s Schema) Validate(snapshot json.RawMessage) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(snapshot, &object); err != nil || object == nil {
		return fmt.Errorf("%s snapshot must be a JSON object", s.ObjectType)
	}
	return validateObject(string(s.ObjectType), s.Fields, object)
}

func validateObject(path string, fields map[string]Field, object map[string]json.RawMessage) error {
	for _, name := range sortedKeys(object) {
		if _, ok := fields[name]; !ok {
			return fmt.Errorf("%s: field %q is not in the schema", path, name)
		}
	}
	for _, name := range sortedFieldNames(fields) {
		raw, ok := object[name]
		if !ok {
			return fmt.Errorf("%s: required field %q is missing", path, name)
		}
		if err := validateValue(path+"."+name, fields[name], raw); err != nil {
			return err
		}
	}
	return nil
}

func validateValue(path string, field Field, raw json.RawMessage) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if field.Nullable {
			return nil
		}
		return fmt.Errorf("%s must not be null", path)
	}
	switch field.Kind {
	case KindString:
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return fmt.Errorf("%s must be a string", path)
		}
		if len(field.Enum) > 0 && !contains(field.Enum, value) {
			return fmt.Errorf("%s is not an allowed value", path)
		}
	case KindBoolean:
		var value bool
		if json.Unmarshal(raw, &value) != nil {
			return fmt.Errorf("%s must be a boolean", path)
		}
	case KindStringArray:
		// Decode element by element: unmarshalling into []string would turn a null element into "".
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return fmt.Errorf("%s must be an array of strings", path)
		}
		for i, item := range items {
			var value string
			if bytes.Equal(bytes.TrimSpace(item), []byte("null")) || json.Unmarshal(item, &value) != nil {
				return fmt.Errorf("%s[%d] must be a string", path, i)
			}
		}
	case KindObjectArray:
		var items []map[string]json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return fmt.Errorf("%s must be an array of objects", path)
		}
		for i, item := range items {
			if item == nil {
				return fmt.Errorf("%s[%d] must be an object", path, i)
			}
			if err := validateObject(fmt.Sprintf("%s[%d]", path, i), field.Items, item); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("%s has an unknown schema kind", path)
	}
	return nil
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func sortedKeys(object map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedFieldNames(fields map[string]Field) []string {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
