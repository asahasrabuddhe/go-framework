package db

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestRebindNumbersOnlyThePlaceholdersOutsideQuotesAndComments(t *testing.T) {
	cases := []struct{ sql, want string }{
		{"select * from users where id = ? and team = ?", "select * from users where id = $1 and team = $2"},
		{"select '?', \"?\", `?` where id = ?", "select '?', \"?\", `?` where id = $1"},
		{"select 'it''s?' where id = ?", "select 'it''s?' where id = $1"},
		{"select ?? where id = ?", "select ? where id = $1"},
		{"select * from users -- don't touch\nwhere id = ? and team = ?", "select * from users -- don't touch\nwhere id = $1 and team = $2"},
		{"select * from users -- why?\nwhere id = ?", "select * from users -- why?\nwhere id = $1"},
		{"select * from users where id = ? -- why?", "select * from users where id = $1 -- why?"},
		{"/* why? */ where id = ?", "/* why? */ where id = $1"},
		{"/* don't\n? */ where id = ? /* ? */ and team = ?", "/* don't\n? */ where id = $1 /* ? */ and team = $2"},
		{"select 5 - -? where id = ?", "select 5 - -$1 where id = $2"},
		{"select $$ why? $$, $fn$ it's? $fn$ where id = ?", "select $$ why? $$, $fn$ it's? $fn$ where id = $1"},
		{"select a$b$c from t where id = ?", "select a$b$c from t where id = $1"},
		{"select 'unterminated ?", "select 'unterminated ?"},
	}

	conn := &DB{database: &database{dialect: Postgres}}
	for _, c := range cases {
		if got := conn.rebind(c.sql); got != c.want {
			t.Errorf("rebind(%q)\n got %q\nwant %q", c.sql, got, c.want)
		}
	}
}

func TestRebindLeavesPlaceholdersAloneOutsidePostgres(t *testing.T) {
	conn := &DB{database: &database{dialect: MySQL}}
	sql := "select ?? -- don't ??\nwhere id = ? /* ?? */"
	if got, want := conn.rebind(sql), "select ? -- don't ??\nwhere id = ? /* ?? */"; got != want {
		t.Errorf("rebind(%q) = %q, want %q", sql, got, want)
	}
}

func TestExpandSkipsQuestionMarksInComments(t *testing.T) {
	cases := []struct {
		sql  string
		want string
	}{
		{"select * from users -- don't touch\nwhere id in (?) and team = ?", "select * from users -- don't touch\nwhere id in (?, ?) and team = ?"},
		{"/* why? */ select * from users where id in (?) and team = ?", "/* why? */ select * from users where id in (?, ?) and team = ?"},
		{"select $$ why? $$ where id in (?) and team = ?", "select $$ why? $$ where id in (?, ?) and team = ?"},
		{"select ?? where id in (?) and team = ?", "select ?? where id in (?, ?) and team = ?"},
	}

	for _, c := range cases {
		sql, args, err := expand(c.sql, []any{In([]int{1, 2}), 3})
		if err != nil {
			t.Fatal(err)
		}
		if sql != c.want {
			t.Errorf("expand(%q)\n got %q\nwant %q", c.sql, sql, c.want)
		}
		if diff := cmp.Diff([]any{1, 2, 3}, args); diff != "" {
			t.Errorf("expand(%q) args differ (-want +got):\n%s", c.sql, diff)
		}
	}
}
