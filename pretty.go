package qlx

import "strings"

// Pretty returns the statement text laid out for humans: a line per clause,
// subqueries indented. It only changes whitespace outside quoted names,
// literals and comments, so the result is the same statement and safe to log
// or to paste into psql.
//
// A plain '...' string is read under both settings of
// standard_conforming_strings: off, where a backslash escapes the next byte,
// and on (the PostgreSQL default), where it is literal. When exactly one
// reading is lexically complete, its quoting decides what is protected;
// otherwise Pretty only formats where both readings agree the text is outside
// a quoted name, literal or comment. The text of a literal is never split, so
// the result is the same statement under either setting.
func (s Stmt) Pretty() string { return Pretty(s.SQL) }

var clauseWords = []string{
	"SELECT", "FROM", "WHERE", "GROUP BY", "HAVING", "WINDOW", "ORDER BY", "LIMIT", "OFFSET", "FETCH FIRST",
	"UNION ALL", "UNION", "INTERSECT ALL", "INTERSECT", "EXCEPT ALL", "EXCEPT",
	"NATURAL LEFT JOIN", "NATURAL RIGHT JOIN", "NATURAL FULL JOIN", "NATURAL JOIN",
	"LEFT JOIN", "RIGHT JOIN", "FULL JOIN", "CROSS JOIN", "JOIN", "ON", "SET", "VALUES", "RETURNING", "USING",
	"WHEN MATCHED", "WHEN NOT MATCHED", "ON CONFLICT", "FOR UPDATE", "FOR NO KEY UPDATE", "FOR SHARE", "FOR KEY SHARE",
}

// Pretty formats rendered SQL; see Stmt.Pretty.
func Pretty(sql string) string {
	spans := prettySpans(sql)
	var out strings.Builder
	depth := 0
	n := len(sql)
	si := 0
	for i := 0; i < n; {
		for si < len(spans) && spans[si].end <= i {
			si++
		}
		if si < len(spans) && spans[si].start <= i {
			// Quoted name, literal or comment: copied verbatim, so a clause
			// keyword inside it neither breaks the line nor ends the construct.
			out.WriteString(sql[i:spans[si].end])
			i = spans[si].end
			continue
		}
		c := sql[i]
		switch {
		case c == '(':
			depth++
			out.WriteByte(c)
			i++
		case c == ')':
			if depth > 0 {
				depth--
			}
			out.WriteByte(c)
			i++
		case c == ' ' && i > 0:
			if kw := clauseAt(sql, i+1); kw != "" && !(kw == "ON" && inConflict(sql, i)) {
				out.WriteString("\n" + strings.Repeat("  ", depth))
				out.WriteString(kw)
				i += 1 + len(kw)
			} else {
				out.WriteByte(' ')
				i++
			}
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

// span is a half-open byte range of SQL inside a quoted name, a literal or a
// comment: Pretty copies it verbatim.
type span struct{ start, end int }

// prettySpans decides which spans are protected. The two readings of a plain
// '...' string disagree when a backslash precedes a quote, so both are
// computed: when exactly one is lexically complete it is trusted, otherwise
// only text outside both readings' protected spans may be formatted.
func prettySpans(sql string) []span {
	on, closedOn := scanSQL(sql, false)
	off, closedOff := scanSQL(sql, true)
	switch {
	case closedOn && !closedOff:
		return on
	case closedOff && !closedOn:
		return off
	default:
		return unionSpans(on, off)
	}
}

// unionSpans merges two sorted span lists into their union.
func unionSpans(a, b []span) []span {
	out := make([]span, 0, len(a)+len(b))
	ia, ib := 0, 0
	for ia < len(a) || ib < len(b) {
		var s span
		if ib == len(b) || (ia < len(a) && a[ia].start <= b[ib].start) {
			s = a[ia]
			ia++
		} else {
			s = b[ib]
			ib++
		}
		if k := len(out) - 1; k >= 0 && s.start <= out[k].end {
			if s.end > out[k].end {
				out[k].end = s.end
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// scanSQL scans sql with PostgreSQL's lexical rules and returns the protected
// spans in order, plus whether every construct it opened was closed. stdOff
// selects the standard_conforming_strings=off reading, where a backslash
// escapes the next byte inside a plain '...' string; E'...' always escapes,
// "" and ” escape by doubling, and $tag$ strings and comments are read the
// same way under both settings.
func scanSQL(sql string, stdOff bool) (spans []span, closed bool) {
	closed = true
	n := len(sql)
	for i := 0; i < n; {
		switch c := sql[i]; {
		case c == '"': // quoted identifier, "" escapes
			j := i + 1
			for {
				if j >= n {
					closed = false
					break
				}
				if sql[j] == '"' {
					if j+1 < n && sql[j+1] == '"' {
						j += 2
						continue
					}
					j++
					break
				}
				j++
			}
			spans = append(spans, span{i, j})
			i = j
		case c == '\'' || ((c == 'E' || c == 'e') && i+1 < n && sql[i+1] == '\'' && (i == 0 || !isIdentContByte(sql[i-1]))):
			escapes := stdOff || c == 'E' || c == 'e'
			j := i
			if c == 'E' || c == 'e' {
				j++
			}
			j++ // opening quote
			for {
				if j >= n {
					closed = false
					break
				}
				if escapes && sql[j] == '\\' {
					j += 2
					continue
				}
				if sql[j] == '\'' {
					if j+1 < n && sql[j+1] == '\'' {
						j += 2
						continue
					}
					j++
					break
				}
				j++
			}
			if j > n {
				j = n
			}
			spans = append(spans, span{i, j})
			i = j
		case c == '-' && i+1 < n && sql[i+1] == '-':
			// Line comment: verbatim up to the newline.
			j := i + 2
			for j < n && sql[j] != '\n' {
				j++
			}
			spans = append(spans, span{i, j})
			i = j
		case c == '/' && i+1 < n && sql[i+1] == '*':
			// Block comment, copied verbatim; PostgreSQL nests them.
			j, nest := i+2, 1
			for j < n && nest > 0 {
				switch {
				case j+1 < n && sql[j] == '/' && sql[j+1] == '*':
					nest++
					j += 2
				case j+1 < n && sql[j] == '*' && sql[j+1] == '/':
					nest--
					j += 2
				default:
					j++
				}
			}
			if nest > 0 {
				closed = false
			}
			spans = append(spans, span{i, j})
			i = j
		case c == '$':
			// Dollar-quoted string: $tag$ ... $tag$ (the tag is empty or
			// identifier-like, may not start with a digit, and follows
			// PostgreSQL's dolq_start/dolq_cont byte sets, so $1 stays a
			// parameter). Its content is copied verbatim, and an opening
			// with no closing tag protects everything to EOF, like the
			// other unterminated constructs above. A '$' right after an
			// identifier byte belongs to that identifier (PostgreSQL's
			// ident_cont includes '$' and bytes >= 0x80), so it opens
			// nothing: a$q$ is one identifier, not a dollar quote.
			if i > 0 && isIdentContByte(sql[i-1]) {
				i++
				continue
			}
			j := i + 1
			for j < n && isDollarTagByte(sql[j]) {
				j++
			}
			if j < n && sql[j] == '$' && (j == i+1 || !(sql[i+1] >= '0' && sql[i+1] <= '9')) {
				tag := sql[i : j+1]
				if end := strings.Index(sql[j+1:], tag); end >= 0 {
					stop := j + 1 + end + len(tag)
					spans = append(spans, span{i, stop})
					i = stop
					continue
				}
				closed = false
				spans = append(spans, span{i, n})
				i = n
				continue
			}
			i++
		default:
			i++
		}
	}
	return spans, closed
}

// isIdentContByte reports whether b can continue a PostgreSQL identifier
// (ident_cont): a word byte, '$' or any byte >= 0x80. Used for the E'...'
// guard, the dollar-quote guard and clause-word right boundaries alike.
func isIdentContByte(b byte) bool { return isWord(b) || b == '$' || b >= 0x80 }

func isWord(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// isDollarTagByte matches PostgreSQL's dolq_cont for a dollar-quote tag: an
// ASCII word byte or any byte >= 0x80 (the server compares bytes, so a
// non-ASCII tag such as $é$ is valid).
func isDollarTagByte(b byte) bool { return isWord(b) || b >= 0x80 }

func clauseAt(s string, i int) string {
	for _, k := range clauseWords {
		if strings.HasPrefix(s[i:], k) {
			end := i + len(k)
			if end == len(s) || !isIdentContByte(s[end]) {
				return k
			}
		}
	}
	return ""
}

// inConflict avoids breaking "ON CONFLICT" into a join-style ON line.
func inConflict(s string, i int) bool { return strings.HasPrefix(s[i+1:], "ON CONFLICT") }
