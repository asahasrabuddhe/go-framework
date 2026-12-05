package db

import (
	"strconv"
	"strings"
)

// rebind rewrites ? placeholders for the dialect: PostgreSQL numbers them
// $1, $2, and so on. On every dialect, ?? is a literal question mark, such
// as PostgreSQL's jsonb ? operator. Question marks inside quotes are left
// alone.
func (d *DB) rebind(query string) string {
	if d.dialect != Postgres {
		if !strings.Contains(query, "??") {
			return query
		}
	} else if !strings.Contains(query, "?") {
		return query
	}

	var out strings.Builder
	out.Grow(len(query) + 16)
	var numBuf [20]byte
	n := 0
	var quote byte
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '?' && i+1 < len(query) && query[i+1] == '?':
			out.WriteByte('?')
			i++
			continue
		case c == '?' && d.dialect == Postgres:
			n++
			out.WriteByte('$')
			out.Write(strconv.AppendInt(numBuf[:0], int64(n), 10))
			continue
		}
		out.WriteByte(c)
	}

	return out.String()
}

// Quote quotes a SQL identifier for the dialect, turning "posts.user_id" into
// "posts"."user_id" on PostgreSQL and SQLite and `posts`.`user_id` on MySQL
// and MariaDB. Wildcards (*) remain unquoted, and aliases such as "users as u"
// are quoted on both sides.
func (d Dialect) Quote(identifier string) string {
	var sb strings.Builder
	sb.Grow(len(identifier) + 4)
	d.writeQuoted(&sb, identifier)

	return sb.String()
}

func (d Dialect) writeQuoted(sb *strings.Builder, identifier string) {
	if name, alias, ok := cutAlias(identifier); ok {
		d.writeQuoted(sb, name)
		sb.WriteString(" as ")
		d.writeQuotedPart(sb, alias)
		return
	}

	trimmed := strings.TrimSpace(identifier)
	for {
		dot := strings.IndexByte(trimmed, '.')
		if dot < 0 {
			d.writeQuotedPart(sb, trimmed)
			return
		}
		d.writeQuotedPart(sb, trimmed[:dot])
		sb.WriteByte('.')
		trimmed = trimmed[dot+1:]
	}
}

func (d Dialect) writeQuotedPart(sb *strings.Builder, part string) {
	if part == "*" {
		sb.WriteByte('*')
		return
	}
	var q byte = '"'
	if d == MySQL || d == MariaDB {
		q = '`'
	}
	sb.WriteByte(q)
	if strings.IndexByte(part, q) < 0 {
		sb.WriteString(part)
	} else {
		for i := 0; i < len(part); i++ {
			c := part[i]
			if c == q {
				sb.WriteByte(q)
			}
			sb.WriteByte(c)
		}
	}
	sb.WriteByte(q)
}

func (d Dialect) quotePart(part string) string {
	if part == "*" {
		return part
	}
	if d == MySQL || d == MariaDB {
		if strings.IndexByte(part, '`') < 0 {
			return "`" + part + "`"
		}
		return "`" + strings.ReplaceAll(part, "`", "``") + "`"
	}
	if strings.IndexByte(part, '"') < 0 {
		return `"` + part + `"`
	}

	return `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
}

// cutAlias splits "users as u" into users and u, in any case.
func cutAlias(identifier string) (name, alias string, ok bool) {
	if strings.IndexByte(identifier, ' ') < 0 {
		return "", "", false
	}
	for i := len(identifier) - 4; i >= 0; i-- {
		if identifier[i] == ' ' &&
			(identifier[i+1] == 'a' || identifier[i+1] == 'A') &&
			(identifier[i+2] == 's' || identifier[i+2] == 'S') &&
			identifier[i+3] == ' ' {
			return strings.TrimSpace(identifier[:i]), strings.TrimSpace(identifier[i+4:]), true
		}
	}

	return "", "", false
}

func (d *DB) quote(identifier string) string {
	return d.dialect.Quote(identifier)
}

func (d *DB) quoteAll(identifiers []string) string {
	return quoteAll(d.dialect, identifiers)
}

func quoteAll(d Dialect, identifiers []string) string {
	if len(identifiers) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.Grow(len(identifiers) * 12)
	for i, identifier := range identifiers {
		if i > 0 {
			sb.WriteString(", ")
		}
		d.writeQuoted(&sb, identifier)
	}

	return sb.String()
}
