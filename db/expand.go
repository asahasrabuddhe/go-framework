package db

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// In expands a slice or array into comma-separated ? placeholders for a raw
// query:
//
//	err := db.Select(ctx, &users, "select * from users where role in (?)", db.In([]string{"admin", "editor"}))
//
// Passing a non-slice or an empty slice produces an [Expr] that fails the query
// before any SQL runs, because `in ()` is invalid SQL. Check for empty slices
// when the values come from user input.
func In(values any) Expr {
	args, ok := elements(values)
	switch {
	case !ok:
		return Expr{err: fmt.Errorf("db: In needs a slice, but it was given %T", values)}
	case len(args) == 0:
		return Expr{err: errors.New("db: In was given an empty slice, which no SQL list can hold: check for one before you run the query")}
	}

	return expanded(placeholders(len(args)), args)
}

// elements returns the elements of a slice or an array, or false for any
// other value.
func elements(values any) ([]any, bool) {
	switch s := values.(type) {
	case []any:
		return s, true
	case []int64:
		out := make([]any, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out, true
	case []int:
		out := make([]any, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out, true
	case []string:
		out := make([]any, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out, true
	}

	list := reflect.ValueOf(values)
	if list.Kind() != reflect.Slice && list.Kind() != reflect.Array {
		return nil, false
	}
	out := make([]any, list.Len())
	for i := range out {
		out[i] = list.Index(i).Interface()
	}

	return out, true
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// Rows expands a slice or array of structs or [Values] maps into parenthesized
// placeholder tuples for a raw multi-row insert, binding each row's columns in
// the order listed:
//
//	_, err := db.Exec(ctx, "insert into users (name, email) values ?", db.Rows(users, "name", "email"))
//
// Struct fields map to column names using the same rules as [Fields]. Passing a
// non-slice, an empty slice, no columns, a nil row, or a row missing a named
// column produces an [Expr] that fails the query before any SQL runs.
func Rows(rows any, columns ...string) Expr {
	list := reflect.ValueOf(rows)
	if list.Kind() != reflect.Slice && list.Kind() != reflect.Array {
		return Expr{err: fmt.Errorf("db: Rows needs a slice, but it was given %T", rows)}
	}
	if list.Len() == 0 || len(columns) == 0 {
		return Expr{err: errors.New("db: Rows needs at least one row and one column")}
	}

	tuple := "(" + placeholders(len(columns)) + ")"
	var args []any
	for i := range list.Len() {
		row, err := rowValues(list.Index(i), columns)
		if err != nil {
			return Expr{err: err}
		}
		args = append(args, row...)
	}

	return expanded(strings.TrimSuffix(strings.Repeat(tuple+", ", list.Len()), ", "), args)
}

// rowValues returns a struct's or a map's values for the columns.
func rowValues(row reflect.Value, columns []string) ([]any, error) {
	for row.Kind() == reflect.Pointer || row.Kind() == reflect.Interface {
		if row.IsNil() {
			return nil, errors.New("db: Rows was given a nil row")
		}
		row = row.Elem()
	}
	values := make([]any, len(columns))
	switch row.Kind() {
	case reflect.Map:
		for i, column := range columns {
			value := row.MapIndex(reflect.ValueOf(column))
			if !value.IsValid() {
				return nil, fmt.Errorf("db: Rows was given a row without the column %s", column)
			}
			values[i] = value.Interface()
		}
	case reflect.Struct:
		fields := map[string][]int{}
		for _, f := range Fields(row.Type()) {
			fields[f.Column] = f.Index
		}
		for i, column := range columns {
			index, ok := fields[column]
			if !ok {
				return nil, fmt.Errorf("db: Rows was given %s, which has no field for the column %s", row.Type(), column)
			}
			field, err := row.FieldByIndexErr(index)
			if err != nil {
				return nil, fmt.Errorf("db: Rows can't read the column %s of %s: %w", column, row.Type(), err)
			}
			values[i] = field.Interface()
		}
	default:
		return nil, fmt.Errorf("db: Rows needs rows that are structs or db.Values, but it was given %s", row.Type())
	}

	return values, nil
}

// expanded returns raw SQL with its [Expr] arguments written in place.
func expanded(sql string, args []any) Expr {
	sql, args, err := expand(sql, args)

	return Expr{SQL: sql, Args: args, err: err}
}

// expand writes each [Expr] argument's SQL in place of its ? and binds its
// arguments there, so [In], [Rows], and [Raw] work as raw arguments. Like
// rebind, it leaves ?? and question marks inside quotes alone.
func expand(sql string, args []any) (string, []any, error) {
	if !hasExpr(args) {
		return sql, args, nil
	}

	var out strings.Builder
	var bound []any
	next := 0
	var quote byte
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '?' && i+1 < len(sql) && sql[i+1] == '?':
			out.WriteString("??")
			i++
			continue
		case c == '?' && next < len(args):
			arg := args[next]
			next++
			if expr, ok := arg.(Expr); ok {
				if expr.err != nil {
					return "", nil, expr.err
				}
				out.WriteString(expr.SQL)
				bound = append(bound, expr.Args...)
				continue
			}
			bound = append(bound, arg)
		}
		out.WriteByte(c)
	}

	return out.String(), append(bound, args[next:]...), nil
}

func hasExpr(args []any) bool {
	for _, arg := range args {
		if _, ok := arg.(Expr); ok {
			return true
		}
	}

	return false
}
