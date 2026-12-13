package qlx

import "strings"

// Pretty returns the statement text laid out for humans: a line per clause,
// subqueries indented. It only changes whitespace outside quoted names,
// literals and comments, so the result is the same statement and safe to log
// or to paste into psql.
//
// A plain '...' string is scanned conservatively: a backslash is taken to
// escape the next byte, which is the standard_conforming_strings=off reading.
// With the setting on that can only stop formatting early inside what the
// server reads as SQL; it never splits a literal, so the text is unchanged
// under either setting.
func (s Stmt) Pretty() string { return Pretty(s.SQL) }

var clauseWords = []string{
	"SELECT", "FROM", "WHERE", "GROUP BY", "HAVING", "WINDOW", "ORDER BY", "LIMIT", "OFFSET", "FETCH FIRST",
	"UNION ALL", "UNION", "INTERSECT ALL", "INTERSECT", "EXCEPT ALL", "EXCEPT",
	"LEFT JOIN", "RIGHT JOIN", "FULL JOIN", "CROSS JOIN", "JOIN", "ON", "SET", "VALUES", "RETURNING", "USING",
	"WHEN MATCHED", "WHEN NOT MATCHED", "ON CONFLICT", "FOR UPDATE", "FOR NO KEY UPDATE", "FOR SHARE", "FOR KEY SHARE",
}

// Pretty formats rendered SQL; see Stmt.Pretty.
func Pretty(sql string) string {
	var out strings.Builder
	depth := 0
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == '"': // quoted identifier, "" escapes
			j := i + 1
			for j < n {
				if sql[j] == '"' {
					if j+1 < n && sql[j+1] == '"' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			out.WriteString(sql[i:min(j+1, n)])
			i = j + 1
		case c == '\'' || ((c == 'E' || c == 'e') && i+1 < n && sql[i+1] == '\'' && (i == 0 || !isWord(sql[i-1]))):
			j := i
			if c == 'E' || c == 'e' {
				j++
			}
			j++ // opening quote
			for j < n {
				if sql[j] == '\\' {
					// Conservative: also under standard_conforming_strings=on,
					// where the backslash is literal, this only keeps more
					// text verbatim and never cuts a literal open.
					j += 2
					continue
				}
				if sql[j] == '\'' {
					if j+1 < n && sql[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			out.WriteString(sql[i:min(j+1, n)])
			i = j + 1
		case c == '-' && i+1 < n && sql[i+1] == '-':
			// Line comment: verbatim up to the newline, so a clause keyword
			// inside it neither breaks the line nor ends the comment.
			j := i + 2
			for j < n && sql[j] != '\n' {
				j++
			}
			out.WriteString(sql[i:j])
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
			out.WriteString(sql[i:j])
			i = j
		case c == '$':
			// Dollar-quoted string: $tag$ ... $tag$ (the tag is empty or
			// identifier-like, may not start with a digit, and follows
			// PostgreSQL's dolq_start/dolq_cont byte sets, so $1 stays a
			// parameter). Its content is copied verbatim.
			j := i + 1
			for j < n && isDollarTagByte(sql[j]) {
				j++
			}
			if j < n && sql[j] == '$' && (j == i+1 || !(sql[i+1] >= '0' && sql[i+1] <= '9')) {
				tag := sql[i : j+1]
				if end := strings.Index(sql[j+1:], tag); end >= 0 {
					stop := j + 1 + end + len(tag)
					out.WriteString(sql[i:stop])
					i = stop
					continue
				}
			}
			out.WriteByte(c)
			i++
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
			} else {
				out.WriteByte(' ')
			}
			i++
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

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
			if end == len(s) || !isWord(s[end]) {
				return k
			}
		}
	}
	return ""
}

// inConflict avoids breaking "ON CONFLICT" into a join-style ON line.
func inConflict(s string, i int) bool { return strings.HasPrefix(s[i+1:], "ON CONFLICT") }
