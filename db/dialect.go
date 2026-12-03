package db

import (
	"iter"
	"strconv"
	"strings"
)

// rebind rewrites ? placeholders for the dialect: PostgreSQL numbers them
// $1, $2, and so on. On every dialect, ?? is a literal question mark, such
// as PostgreSQL's jsonb ? operator. Question marks that questionMarks
// skips, such as those in quotes or comments, are left alone.
func (d *DB) rebind(query string) string {
	if !strings.Contains(query, "?") {
		return query
	}

	var out strings.Builder
	n, last := 0, 0
	for i, double := range questionMarks(query) {
		switch {
		case double:
			out.WriteString(query[last : i+1])
			last = i + 2
		case d.dialect == Postgres:
			n++
			out.WriteString(query[last:i])
			out.WriteString("$" + strconv.Itoa(n))
			last = i + 1
		}
	}
	out.WriteString(query[last:])

	return out.String()
}

// questionMarks yields the offset of each ? in sql, and whether it begins a
// ??, skipping quoted strings and identifiers, -- and /* */ comments, and
// PostgreSQL's $$ and $tag$ strings. Block comments don't nest, as on MySQL
// and SQLite, so a PostgreSQL comment nested in another ends early. On
// MySQL, -- starts a comment only before a space, but -- elsewhere would be
// a double minus that no one writes.
func questionMarks(sql string) iter.Seq2[int, bool] {
	return func(yield func(int, bool) bool) {
		for i := 0; i < len(sql); i++ {
			rest := sql[i:]
			switch {
			case rest[0] == '\'' || rest[0] == '"' || rest[0] == '`':
				i = skipPast(sql, i+1, rest[:1])
			case strings.HasPrefix(rest, "--"):
				i = skipPast(sql, i+2, "\n")
			case strings.HasPrefix(rest, "/*"):
				i = skipPast(sql, i+2, "*/")
			case rest[0] == '$' && (i == 0 || !identifierByte(sql[i-1])):
				if tag := dollarTag(rest); tag != "" {
					i = skipPast(sql, i+len(tag), tag)
				}
			case rest[0] == '?':
				double := strings.HasPrefix(rest, "??")
				if !yield(i, double) {
					return
				}
				if double {
					i++
				}
			}
		}
	}
}

// skipPast returns the offset of the last byte of the first end in sql from
// the offset from on, or the end of sql when end isn't there.
func skipPast(sql string, from int, end string) int {
	i := strings.Index(sql[from:], end)
	if i < 0 {
		return len(sql)
	}

	return from + i + len(end) - 1
}

// dollarTag returns the $$ or $tag$ that opens a dollar-quoted string at the
// start of sql, or "" when there is none. A tag is an identifier, so $1 isn't
// one.
func dollarTag(sql string) string {
	end := strings.IndexByte(sql[1:], '$') + 1
	if end == 0 {
		return ""
	}
	tag := sql[1:end]
	if tag != "" && '0' <= tag[0] && tag[0] <= '9' {
		return ""
	}
	for i := range len(tag) {
		if !identifierByte(tag[i]) {
			return ""
		}
	}

	return sql[:end+1]
}

// identifierByte reports whether c may appear in an unquoted identifier,
// after which a $ continues the identifier rather than opening a string.
func identifierByte(c byte) bool {
	return c == '_' || c == '$' || c >= 0x80 || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// Quote quotes a SQL identifier for the dialect, turning "posts.user_id" into
// "posts"."user_id" on PostgreSQL and SQLite and `posts`.`user_id` on MySQL
// and MariaDB. Wildcards (*) remain unquoted, and aliases such as "users as u"
// are quoted on both sides.
func (d Dialect) Quote(identifier string) string {
	if name, alias, ok := cutAlias(identifier); ok {
		return d.Quote(name) + " as " + d.quotePart(alias)
	}

	parts := strings.Split(strings.TrimSpace(identifier), ".")
	for i, part := range parts {
		parts[i] = d.quotePart(part)
	}

	return strings.Join(parts, ".")
}

func (d Dialect) quotePart(part string) string {
	if part == "*" {
		return part
	}
	if d == MySQL || d == MariaDB {
		return "`" + strings.ReplaceAll(part, "`", "``") + "`"
	}

	return `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
}

// cutAlias splits "users as u" into users and u, in any case.
func cutAlias(identifier string) (name, alias string, ok bool) {
	lower := strings.ToLower(identifier)
	i := strings.LastIndex(lower, " as ")
	if i < 0 {
		return "", "", false
	}

	return strings.TrimSpace(identifier[:i]), strings.TrimSpace(identifier[i+4:]), true
}

func (d *DB) quote(identifier string) string {
	return d.dialect.Quote(identifier)
}

func (d *DB) quoteAll(identifiers []string) string {
	return quoteAll(d.dialect, identifiers)
}

func quoteAll(d Dialect, identifiers []string) string {
	quoted := make([]string, len(identifiers))
	for i, identifier := range identifiers {
		quoted[i] = d.Quote(identifier)
	}

	return strings.Join(quoted, ", ")
}
