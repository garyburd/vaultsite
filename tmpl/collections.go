package tmpl

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/garyburd/vaultsite/content"
)

// item provides field access for collection queries. Page implements item;
// string-keyed maps are also accepted by the collection functions.
type item interface {
	// Field returns a named value. Missing fields return ok false and are treated as nil.
	Field(name string) (value any, ok bool)
}

// Template pipelines cannot express type parameters. Reflection preserves
// the input slice type so filtered pages still work with page-specific queries.
type collections struct{}

// builtinPrefix starts the names of computed page fields, such as "$date".
const builtinPrefix = "$"

// builtinFields holds the computed page fields by name, without builtinPrefix.
var builtinFields = map[string]func(*content.Note) (value any, ok bool){
	"path":        func(n *content.Note) (any, bool) { return n.Path, true },
	"url":         func(n *content.Note) (any, bool) { return n.URL, true },
	"title":       func(n *content.Note) (any, bool) { return n.Title, true },
	"description": func(n *content.Note) (any, bool) { return n.Description, true },
	"date":        func(n *content.Note) (any, bool) { return n.Date, !n.Date.IsZero() },
	"updated":     func(n *content.Note) (any, bool) { return n.Updated, !n.Updated.IsZero() },
	"tags":        func(n *content.Note) (any, bool) { return n.Tags, true },
	"unlisted":    func(n *content.Note) (any, bool) { return n.Unlisted, true },
}

func checkField(fn, name string) error {
	if b, ok := strings.CutPrefix(name, builtinPrefix); ok && builtinFields[b] == nil {
		return fmt.Errorf("%s: unknown built-in field %q", fn, name)
	}
	return nil
}

type mapItem struct{ m reflect.Value }

func (i mapItem) Field(name string) (any, bool) {
	if strings.HasPrefix(name, builtinPrefix) {
		return nil, false
	}
	v := i.m.MapIndex(reflect.ValueOf(name).Convert(i.m.Type().Key()))
	if !v.IsValid() {
		return nil, false
	}
	return v.Interface(), true
}

func itemOf(fn string, v reflect.Value) (item, error) {
	for v.Kind() == reflect.Interface && !v.IsNil() {
		v = v.Elem()
	}
	if v.IsValid() && v.CanInterface() {
		if it, ok := v.Interface().(item); ok {
			return it, nil
		}
	}
	if v.Kind() == reflect.Map && v.Type().Key().Kind() == reflect.String {
		return mapItem{v}, nil
	}
	if !v.IsValid() || v.Kind() == reflect.Interface {
		return nil, fmt.Errorf("%s: a list item is nil; items must be pages or maps", fn)
	}
	return nil, fmt.Errorf("%s: a list item is a %s; items must be pages or maps", fn, v.Type())
}

// listOf returns list as a slice value. A nil list is an empty one.
func listOf(fn string, list any) (reflect.Value, error) {
	v := reflect.ValueOf(list)
	if !v.IsValid() {
		return reflect.ValueOf([]any(nil)), nil
	}
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return v, fmt.Errorf("%s: the last argument is a %s, not a list", fn, v.Type())
	}
	return v, nil
}

// field reads a field of an item; an absent field is nil.
func field(it item, name string) any {
	v, ok := it.Field(name)
	if !ok {
		return nil
	}
	return v
}

type kind int

const (
	kindNil kind = iota
	kindString
	kindNumber
	kindTime
	kindBool
	kindOther // a list, a map, or anything else that has no order
)

func (k kind) String() string {
	return [...]string{"nil", "a string", "a number", "a time", "a bool", "a list or map"}[k]
}

// kindOf returns the kind of a value from scalarOf.
func kindOf(v any) kind {
	switch v.(type) {
	case nil:
		return kindNil
	case string:
		return kindString
	case int64, float64:
		return kindNumber
	case time.Time:
		return kindTime
	case bool:
		return kindBool
	}
	return kindOther
}

// unordered stands for a value of kindOther.
type unordered struct{}

// scalarOf returns v as nil, a string, an int64, a float64, a time.Time, a
// bool, or unordered{}. An integer too large for int64 becomes a float64.
func scalarOf(v any) any {
	switch v.(type) {
	case nil, string, bool, time.Time:
		return v
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if u := rv.Uint(); u > math.MaxInt64 {
			return float64(u)
		}
		return int64(rv.Uint())
	case reflect.Float32, reflect.Float64:
		return rv.Float()
	case reflect.String:
		return rv.String()
	case reflect.Bool:
		return rv.Bool()
	}
	return unordered{}
}

// order compares two values from scalarOf of the same kind, which is not
// kindNil or kindOther.
func order(a, b any) int {
	switch a := a.(type) {
	case string:
		return strings.Compare(a, b.(string))
	case int64:
		if b, ok := b.(int64); ok {
			return cmp.Compare(a, b)
		}
		return cmp.Compare(float64(a), b.(float64))
	case float64:
		if b, ok := b.(int64); ok {
			return cmp.Compare(a, float64(b))
		}
		return cmp.Compare(a, b.(float64))
	case time.Time:
		return a.Compare(b.(time.Time))
	case bool:
		switch b := b.(bool); {
		case a == b:
			return 0
		case !a:
			return -1
		}
		return 1
	}
	return 0
}

// operands converts item and arg with scalarOf, parsing a string arg when item
// is a time. Nil, unordered, or mismatched kinds return ok false.
func operands(item, arg any) (a, b any, ok bool, err error) {
	a, b = scalarOf(item), scalarOf(arg)
	if _, isTime := a.(time.Time); isTime {
		if s, isString := b.(string); isString {
			t, err := content.ParseDate(s)
			if err != nil {
				return a, b, false, err
			}
			b = t
		}
	}
	k := kindOf(a)
	if k == kindNil || k == kindOther || k != kindOf(b) {
		return a, b, false, nil
	}
	return a, b, true, nil
}

func equal(item, arg any) (bool, error) {
	a, b, ok, err := operands(item, arg)
	if err != nil || !ok {
		return false, err
	}
	return order(a, b) == 0, nil
}

func elements(v any) ([]any, bool) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) {
		return nil, false
	}
	out := make([]any, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out, true
}

// match applies one operator. The item's value is always the left operand.
func match(item any, op string, arg any) (bool, error) {
	switch op {
	case "==", "!=":
		eq, err := equal(item, arg)
		return eq == (op == "=="), err

	case "<", "<=", ">", ">=":
		a, b, ok, err := operands(item, arg)
		if err != nil || !ok {
			return false, err
		}
		if _, isBool := a.(bool); isBool {
			return false, nil
		}
		c := order(a, b)
		switch op {
		case "<":
			return c < 0, nil
		case "<=":
			return c <= 0, nil
		case ">":
			return c > 0, nil
		}
		return c >= 0, nil

	case "in", "not in":
		list, ok := elements(arg)
		if !ok {
			return false, fmt.Errorf("the %q operator needs a list; use collections.Slice", op)
		}
		found := false
		for _, e := range list {
			eq, err := equal(item, e)
			if err != nil {
				return false, err
			}
			found = found || eq
		}
		return found == (op == "in"), nil

	case "contains":
		if list, ok := elements(item); ok {
			for _, e := range list {
				if eq, err := equal(e, arg); err != nil {
					return false, err
				} else if eq {
					return true, nil
				}
			}
			return false, nil
		}
		s, ok1 := item.(string)
		sub, ok2 := arg.(string)
		return ok1 && ok2 && strings.Contains(s, sub), nil

	case "exists":
		want, ok := arg.(bool)
		if !ok {
			return false, errors.New(`the "exists" operator needs true or false`)
		}
		return (item != nil) == want, nil
	}
	return false, fmt.Errorf("unknown operator %q", op)
}

// Where returns matching items in input order, preserving the slice type.
func (collections) Where(name, op string, arg, list any) (any, error) {
	const fn = "collections.Where"
	if err := checkField(fn, name); err != nil {
		return nil, err
	}
	lv, err := listOf(fn, list)
	if err != nil {
		return nil, err
	}
	// Validate arguments even when the input list is empty.
	if _, err := match(nil, op, arg); err != nil {
		return nil, fmt.Errorf("%s: %v", fn, err)
	}
	out := reflect.MakeSlice(reflect.SliceOf(lv.Type().Elem()), 0, lv.Len())
	for i := 0; i < lv.Len(); i++ {
		it, err := itemOf(fn, lv.Index(i))
		if err != nil {
			return nil, err
		}
		ok, err := match(field(it, name), op, arg)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", fn, err)
		}
		if ok {
			out = reflect.Append(out, lv.Index(i))
		}
	}
	return out.Interface(), nil
}

func describe(v reflect.Value, index int) string {
	if v.CanInterface() {
		if s, ok := v.Interface().(fmt.Stringer); ok {
			return s.String()
		}
	}
	return fmt.Sprintf("item %d", index+1)
}

// Sort returns a sorted copy of its last argument, ordered by the preceding fields.
// Prefix a field with "-" for descending order. Equal items retain input order;
// nil sorts last in either direction. Each field must have one sortable kind.
func (collections) Sort(args ...any) (any, error) {
	const fn = "collections.Sort"
	if len(args) < 2 {
		return nil, fmt.Errorf("%s: needs at least one field and a list", fn)
	}
	lv, err := listOf(fn, args[len(args)-1])
	if err != nil {
		return nil, err
	}
	type key struct {
		name string
		desc bool
	}
	var keys []key
	for _, a := range args[:len(args)-1] {
		s, ok := a.(string)
		if !ok {
			return nil, fmt.Errorf("%s: a field name is a %T, not a string", fn, a)
		}
		k := key{name: s}
		if rest, ok := strings.CutPrefix(s, "-"); ok {
			k = key{name: rest, desc: true}
		}
		if err := checkField(fn, k.name); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}

	n := lv.Len()
	values := make([][]any, n)
	for i := range n {
		it, err := itemOf(fn, lv.Index(i))
		if err != nil {
			return nil, err
		}
		values[i] = make([]any, len(keys))
		for j, k := range keys {
			values[i][j] = scalarOf(field(it, k.name))
		}
	}
	for j, k := range keys {
		first := -1
		for i := range n {
			switch got := kindOf(values[i][j]); {
			case got == kindNil:
			case got == kindOther:
				return nil, fmt.Errorf("%s: field %q of %s is a list or map, which has no order", fn, k.name, describe(lv.Index(i), i))
			case first < 0:
				first = i
			case kindOf(values[first][j]) != got:
				return nil, fmt.Errorf("%s: field %q is %v in %s and %v in %s", fn, k.name,
					kindOf(values[first][j]), describe(lv.Index(first), first), got, describe(lv.Index(i), i))
			}
		}
	}

	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(x, y int) int {
		a, b := values[x], values[y]
		for j, k := range keys {
			switch {
			case a[j] == nil && b[j] == nil:
				continue
			case a[j] == nil:
				return 1
			case b[j] == nil:
				return -1
			}
			c := order(a[j], b[j])
			if c == 0 {
				continue
			}
			if k.desc {
				return -c
			}
			return c
		}
		return 0
	})
	out := reflect.MakeSlice(reflect.SliceOf(lv.Type().Elem()), n, n)
	for i, j := range idx {
		out.Index(i).Set(lv.Index(j))
	}
	return out.Interface(), nil
}

// First returns up to n items. A negative n is an error.
func (collections) First(n int, list any) (any, error) {
	const fn = "collections.First"
	if n < 0 {
		return nil, fmt.Errorf("%s: the count is %d; it cannot be negative", fn, n)
	}
	lv, err := listOf(fn, list)
	if err != nil {
		return nil, err
	}
	if n > lv.Len() {
		n = lv.Len()
	}
	out := reflect.MakeSlice(reflect.SliceOf(lv.Type().Elem()), n, n)
	reflect.Copy(out, lv)
	return out.Interface(), nil
}

// Slice returns its arguments as a list.
func (collections) Slice(values ...any) []any {
	return values
}

// Map accepts alternating string keys and values; missing values or duplicate keys fail.
func (collections) Map(pairs ...any) (map[string]any, error) {
	const fn = "collections.Map"
	if len(pairs)%2 != 0 {
		return nil, fmt.Errorf("%s: needs a value for every key, and got %d arguments", fn, len(pairs))
	}
	m := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		k, ok := pairs[i].(string)
		if !ok {
			return nil, fmt.Errorf("%s: key %d is a %T, not a string", fn, i/2+1, pairs[i])
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("%s: key %q is given twice", fn, k)
		}
		m[k] = pairs[i+1]
	}
	return m, nil
}
