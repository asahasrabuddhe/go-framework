// Package dot reads and writes nested maps by dot path, such as "user.name".
package dot

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Get returns the value at path in data, a map or a slice, and whether it
// exists. Each dot starts a segment, as validation's paths do, so a key
// with a dot in it can't answer for the nested field validation checks. A
// numeric segment indexes a slice.
func Get(data any, path string) (any, bool) {
	current := data
	for segment := range strings.SplitSeq(path, ".") {
		switch node := current.(type) {
		case map[string]any:
			value, ok := node[segment]
			if !ok {
				return nil, false
			}
			current = value
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(node) {
				return nil, false
			}
			current = node[index]
		default:
			return nil, false
		}
	}

	return current, true
}

// Set stores value at path, creating the maps along the way. A value in the
// way that isn't a map is replaced.
func Set(data map[string]any, path string, value any) {
	segments := strings.Split(path, ".")
	for _, segment := range segments[:len(segments)-1] {
		next, ok := data[segment].(map[string]any)
		if !ok {
			next = map[string]any{}
			data[segment] = next
		}
		data = next
	}
	data[segments[len(segments)-1]] = value
}

// Forget removes the value at path, descending through maps and concrete slice
// indices (such as "cards.0.number"). Removing a leaf slice index clears that
// slot to nil so later indices do not shift.
func Forget(data map[string]any, path string) {
	if data == nil || path == "" {
		return
	}
	forget(data, strings.Split(path, "."), false)
}

// ForgetPattern removes every value matching pattern, descending through maps
// and slices with support for "*" wildcard segments (such as "cards.*.number"
// or "cards.*").
func ForgetPattern(data map[string]any, pattern string) {
	if data == nil || pattern == "" {
		return
	}
	forget(data, strings.Split(pattern, "."), true)
}

func forget(node any, segments []string, wildcard bool) any {
	if len(segments) == 0 {
		return node
	}
	seg, rest := segments[0], segments[1:]

	switch cur := node.(type) {
	case map[string]any:
		if len(rest) == 0 {
			if wildcard && seg == "*" {
				clear(cur)
			} else {
				delete(cur, seg)
			}
			return cur
		}
		if wildcard && seg == "*" {
			for k, v := range cur {
				cur[k] = forget(v, rest, wildcard)
			}
			return cur
		}
		if next, ok := cur[seg]; ok {
			cur[seg] = forget(next, rest, wildcard)
		}
		return cur

	case []any:
		if len(rest) == 0 {
			if wildcard && seg == "*" {
				return []any{}
			}
			if idx, ok := sliceIndex(seg, len(cur)); ok {
				cur[idx] = nil
			}
			return cur
		}
		if wildcard && seg == "*" {
			for i, v := range cur {
				cur[i] = forget(v, rest, wildcard)
			}
			return cur
		}
		if idx, ok := sliceIndex(seg, len(cur)); ok {
			cur[idx] = forget(cur[idx], rest, wildcard)
		}
		return cur
	}

	return node
}

func sliceIndex(segment string, length int) (int, bool) {
	idx, err := strconv.Atoi(segment)
	if err != nil || idx < 0 || idx >= length || strconv.Itoa(idx) != segment {
		return 0, false
	}

	return idx, true
}

// Clone copies data deeply, so a change to the copy leaves data alone.
func Clone(data map[string]any) map[string]any {
	clone := make(map[string]any, len(data))
	for key, value := range data {
		clone[key] = cloneValue(value)
	}

	return clone
}

func cloneValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return Clone(value)
	case []any:
		clone := make([]any, len(value))
		for i, item := range value {
			clone[i] = cloneValue(item)
		}
		return clone
	default:
		return value
	}
}

// Name returns the segment that names a struct field in a path: its json
// tag, or its Go name without one, so an embedded Tags []string is "Tags".
// An embedded struct or struct pointer without a tag has the name "", since
// its fields belong to the struct around it. Name reports false for a field
// tagged "-", one that isn't exported, or an untagged anonymous embedded
// interface.
func Name(field reflect.StructField) (string, bool) {
	tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if !field.IsExported() || tag == "-" {
		return "", false
	}
	if tag != "" {
		return tag, true
	}

	if field.Anonymous && field.Type.Kind() == reflect.Interface {
		return "", false
	}
	t := field.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if field.Anonymous && t.Kind() == reflect.Struct {
		return "", true
	}

	return field.Name, true
}

// A Field is a struct field that input names. Its Index leads to it from
// the struct, through the embedded structs that hold it.
type Field struct {
	Name string
	reflect.StructField
}

type structMeta struct {
	fields       []Field
	byName       map[string]int
	duplicate    string
	hasDuplicate bool
}

var structCache sync.Map // reflect.Type -> *structMeta

func metaFor(t reflect.Type) *structMeta {
	if cached, ok := structCache.Load(t); ok {
		return cached.(*structMeta)
	}
	meta := computeStructMeta(t)
	actual, _ := structCache.LoadOrStore(t, meta)

	return actual.(*structMeta)
}

func computeStructMeta(t reflect.Type) *structMeta {
	type embedded struct {
		typ   reflect.Type
		index []int
		count int
	}

	var fields []Field
	var duplicate string
	hasDuplicate := false
	hidden := map[string]bool{}
	visited := map[reflect.Type]bool{}
	for level := []embedded{{typ: t, count: 1}}; len(level) > 0; {
		var next []embedded
		nextPos := map[reflect.Type]int{}
		var found []Field
		named := map[string]int{}
		for _, at := range level {
			if visited[at.typ] {
				continue
			}
			for i := range at.typ.NumField() {
				field := at.typ.Field(i)
				name, ok := Name(field)
				switch {
				case !ok:
				case name == "":
					inner := field.Type
					if inner.Kind() == reflect.Pointer {
						inner = inner.Elem()
					}
					if pos, exists := nextPos[inner]; exists {
						if next[pos].count < 2 {
							next[pos].count = 2
						}
					} else {
						nextPos[inner] = len(next)
						index := append(slices.Clip(at.index), i)
						next = append(next, embedded{typ: inner, index: index, count: at.count})
					}
				case !hidden[name]:
					if named[name] == 0 {
						field.Index = append(slices.Clip(at.index), i)
						found = append(found, Field{Name: name, StructField: field})
					}
					named[name] += at.count
				}
			}
		}
		for _, at := range level {
			visited[at.typ] = true
		}
		for _, field := range found {
			if named[field.Name] == 1 {
				fields = append(fields, field)
			} else if !hasDuplicate {
				duplicate = field.Name
				hasDuplicate = true
			}
			hidden[field.Name] = true
		}
		level = next
	}

	fields = slices.Clip(fields)
	byName := make(map[string]int, len(fields))
	for i, field := range fields {
		byName[field.Name] = i
	}

	return &structMeta{
		fields:       fields,
		byName:       byName,
		duplicate:    duplicate,
		hasDuplicate: hasDuplicate,
	}
}

// Fields returns the fields of the struct t that input names, as
// encoding/json picks them: a field hides any field of the same name deeper
// in an embedded struct, and two fields of one name at the same depth hide
// each other. Go's selectors read the same field, so form.Page is the field
// that input binds and rules measure.
//
// The returned slice is cached and shared; callers must not modify it.
func Fields(t reflect.Type) []Field {
	return metaFor(t).fields
}

// FieldByName returns the named input field of struct type t in O(1) time.
func FieldByName(t reflect.Type, name string) (Field, bool) {
	m := metaFor(t)
	if idx, ok := m.byName[name]; ok {
		return m.fields[idx], true
	}

	return Field{}, false
}

// DuplicateName returns the first JSON field name claimed by more than one
// field at the same embedding depth in struct type t, which [Fields] drops as
// ambiguous.
func DuplicateName(t reflect.Type) (string, bool) {
	m := metaFor(t)

	return m.duplicate, m.hasDuplicate
}

// ValidTransform reports whether tag is a supported field transform tag value.
func ValidTransform(tag string) bool {
	return tag == "lowercase" || tag == "uppercase"
}

// ApplyTransform returns text transformed according to a struct field's
// transform tag ("lowercase" or "uppercase"), or text unchanged when tag is
// empty.
func ApplyTransform(text, tag string) string {
	switch tag {
	case "lowercase":
		return strings.ToLower(text)
	case "uppercase":
		return strings.ToUpper(text)
	default:
		return text
	}
}

// Sometimes reports whether t is a validation.Sometimes, which binds its
// input to its Value field and records in its Present field whether the
// input has the field. The validation package imports this one, so the type
// is found by its package and name.
func Sometimes(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == "go.laravel.com/validation" && strings.HasPrefix(t.Name(), "Sometimes[")
}

var checkedSometimes sync.Map // reflect.Type -> struct{}

// RuleSkipResolve reports whether rule is a built-in rule with no unresolved
// sibling field pointer, so validation.For can skip calling ResolveField.
// Package validation/rule sets it.
var RuleSkipResolve func(rule any) bool

// CheckSometimes panics if validation.Sometimes[T] appears anywhere reachable
// from t other than as a direct named struct field (such as a pointer, slice,
// array, map element, anonymous embed, top-level type, or nested Sometimes).
func CheckSometimes(t reflect.Type) {
	if t == nil {
		return
	}
	if _, ok := checkedSometimes.Load(t); ok {
		return
	}
	checkSometimes(t, false, map[reflect.Type]bool{})
	checkedSometimes.Store(t, struct{}{})
}

func checkSometimes(t reflect.Type, allow bool, seen map[reflect.Type]bool) {
	if t == nil {
		return
	}
	if Sometimes(t) {
		if !allow {
			panic(fmt.Sprintf("validation: %s can only be used as a direct struct field", t))
		}
		checkSometimes(t.Field(0).Type, false, seen)
		return
	}
	if seen[t] {
		return
	}
	seen[t] = true

	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		checkSometimes(t.Elem(), false, seen)
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			checkSometimes(t.Elem(), false, seen)
		}
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			if name, ok := Name(f); ok && name == "" {
				checkSometimes(f.Type, false, seen)
			}
		}
		for _, field := range Fields(t) {
			checkSometimes(field.Type, true, seen)
		}
	}
}
