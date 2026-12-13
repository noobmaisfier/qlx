// Package regress is the regression-suite ledger of the plan: statements from
// PostgreSQL's own regression tests (src/test/regress/sql) are split, the
// query-side ones are translated by sql2go into QLX code, and the outcome
// of every single statement is recorded so that a failure is tracked
// individually and a regression (something that used to pass and no longer
// does) fails CI.
//
// Stages, each recorded per statement:
//
//	skipped-ddl    DDL, out of scope by decision D2
//	skipped-other  psql-only or server-administration statements
//	untranslated   sql2go could not express it (reason recorded)
//	translated     sql2go produced code; the generated case file then goes
//	               through qtest.RunRegress, which compiles, renders,
//	               normalises and compares, or falls back to PREPARE on a
//	               live server when the parser does not know the syntax yet
package regress

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// Stmt is one statement of a regression file.
type Stmt struct {
	File  string `json:"file"`
	Index int    `json:"index"` // 1-based within the file
	Line  int    `json:"line"`
	SQL   string `json:"sql"`
}

// ID is stable across runs as long as the statement text does not change.
func (s Stmt) ID() string {
	h := sha256.Sum256([]byte(s.SQL))
	return fmt.Sprintf("%s#%d-%s", s.File, s.Index, hex.EncodeToString(h[:4]))
}

// Split cuts SQL text into statements the way psql does for these files:
// semicolons end a statement outside quotes, dollar quotes and comments;
// backslash meta-commands and comments are dropped. Escape strings
// (E'…', where \' and \\ escape) are honoured; plain strings are read
// with standard_conforming_strings on (the modern default), so a
// backslash inside one is an ordinary character — under
// standard_conforming_strings=off a plain 'a\'; b' would end at the \'
// and split early, a known limitation if this harness ever runs that way.
func Split(file, src string) []Stmt {
	var out []Stmt
	var cur strings.Builder
	line, startLine := 1, 0
	n := len(src)
	emit := func() {
		sql := strings.TrimSpace(cur.String())
		cur.Reset()
		if sql == "" {
			startLine = 0
			return
		}
		out = append(out, Stmt{File: file, Index: len(out) + 1, Line: startLine, SQL: sql})
		startLine = 0
	}
	atLineStart := true
	for i := 0; i < n; {
		c := src[i]
		if c == '\n' {
			line++
			atLineStart = true
			cur.WriteByte(c)
			i++
			continue
		}
		if atLineStart && c == '\\' && strings.TrimSpace(cur.String()) == "" { // psql meta-command
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c != ' ' && c != '\t' {
			atLineStart = false
		}
		if startLine == 0 && c != ' ' && c != '\t' && c != '\n' && !(c == '-' && i+1 < n && src[i+1] == '-') && !(c == '/' && i+1 < n && src[i+1] == '*') {
			startLine = line
		}
		switch {
		case c == '-' && i+1 < n && src[i+1] == '-':
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && src[i+1] == '*':
			depth := 0
			for i < n {
				if src[i] == '/' && i+1 < n && src[i+1] == '*' {
					depth++
					i += 2
				} else if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					depth--
					i += 2
					if depth == 0 {
						break
					}
				} else {
					if src[i] == '\n' {
						line++
					}
					i++
				}
			}
			// A block comment separates surrounding tokens in SQL (SELECT/**/1).
			if s := cur.String(); len(s) > 0 {
				last := s[len(s)-1]
				if last != ' ' && last != '\t' && last != '\n' && last != '\r' {
					cur.WriteByte(' ')
				}
			}
		case c == '\'' || c == '"':
			// E'...' escape strings: a backslash escapes the next
			// character there (E'it\'s; ok' is one string), unlike in
			// plain strings where only '' doubles. The E must start
			// its own token, not end an identifier.
			esc := c == '\'' && i > 0 && (src[i-1] == 'E' || src[i-1] == 'e') &&
				(i < 2 || !(src[i-2] == '_' || src[i-2] >= 'a' && src[i-2] <= 'z' || src[i-2] >= 'A' && src[i-2] <= 'Z' || src[i-2] >= '0' && src[i-2] <= '9' || src[i-2] >= 0x80))
			j := i + 1
			for j < n {
				if esc && src[j] == '\\' && j+1 < n {
					if src[j+1] == '\n' {
						line++
					}
					j += 2
					continue
				}
				if src[j] == c {
					if j+1 < n && src[j+1] == c {
						j += 2
						continue
					}
					break
				}
				if src[j] == '\n' {
					line++
				}
				j++
			}
			if j < n {
				j++
			}
			cur.WriteString(src[i:j])
			i = j
		case c == '$':
			j := i + 1
			for j < n && (src[j] == '_' || src[j] >= 'a' && src[j] <= 'z' || src[j] >= 'A' && src[j] <= 'Z' || src[j] >= '0' && src[j] <= '9') {
				j++
			}
			if j < n && src[j] == '$' {
				tag := src[i : j+1]
				end := strings.Index(src[j+1:], tag)
				if end >= 0 {
					stop := j + 1 + end + len(tag)
					line += strings.Count(src[i:stop], "\n")
					cur.WriteString(src[i:stop])
					i = stop
					continue
				}
			}
			cur.WriteByte(c)
			i++
		case c == ';':
			before := len(out)
			emit()
			i++
			if len(out) > before && copyFromStdin(out[len(out)-1].SQL) {
				// Only when emit actually added this COPY (a stray ';'
				// after the data block emits nothing and must not skip
				// the following statements as if they were data).
				// psql reads the data of COPY ... FROM stdin verbatim:
				// semicolons in it do not end a statement, and the data
				// runs to a line holding only \. (the terminator psql
				// itself sends is not part of any statement).
				start := i
				i = skipCopyData(src, i)
				line += strings.Count(src[start:i], "\n")
			}
		default:
			cur.WriteByte(c)
			i++
		}
	}
	emit()
	return out
}

// copyFromStdin reports whether sql is a COPY ... FROM stdin statement, whose
// data psql feeds on the following lines instead of parsing them as SQL.
//
// The check is lexical, not a substring match: it skips comments (nested
// block comments included), strings ('...', E'...'), quoted identifiers
// ("...") and dollar quotes, tracks the parenthesis depth, and only reads
// FROM/TO at depth 0 as the COPY's direction. So a FROM STDIN inside a
// parenthesised query, a string or a comment is not the COPY's source, and
// COPY ... TO stdout, COPY ... FROM PROGRAM '...' and COPY ... FROM 'file'
// are not stdin either. Likewise STDIN/STDOUT are the source or target
// only after that FROM/TO: before it they are a table name, so
// COPY stdin FROM stdin and COPY stdout FROM stdin are stdin copies.
func copyFromStdin(sql string) bool {
	i, n := 0, len(sql)
	isIdent := func(c byte) bool {
		return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
	}
	// skip whitespace and comments (block comments nest, as in PostgreSQL).
	skip := func() {
		for i < n {
			switch {
			case sql[i] == ' ' || sql[i] == '\t' || sql[i] == '\n' || sql[i] == '\r':
				i++
			case sql[i] == '-' && i+1 < n && sql[i+1] == '-':
				for i < n && sql[i] != '\n' {
					i++
				}
			case sql[i] == '/' && i+1 < n && sql[i+1] == '*':
			blk:
				for d := 0; i < n; {
					switch {
					case sql[i] == '/' && i+1 < n && sql[i+1] == '*':
						d++
						i += 2
					case sql[i] == '*' && i+1 < n && sql[i+1] == '/':
						d--
						i += 2
						if d == 0 {
							break blk
						}
					default:
						i++
					}
				}
			default:
				return
			}
		}
	}
	// quoted returns the index just past a '...' or "..." starting at i,
	// where a doubled quote is one character.
	quoted := func(q byte) int {
		j := i + 1
		for j < n {
			if sql[j] == q {
				if j+1 < n && sql[j+1] == q {
					j += 2
					continue
				}
				break
			}
			j++
		}
		if j < n {
			j++
		}
		return j
	}
	first := true
	depth := 0
	dir := "" // "FROM" or "TO" seen at depth 0
	// other records a token that is not a keyword. It reports whether
	// scanning may go on: a string-like token after the direction is the
	// COPY's file name, never stdin.
	other := func() bool {
		if first || depth == 0 && dir != "" {
			return false
		}
		first = false
		return true
	}
	for {
		skip()
		if i >= n {
			return false
		}
		c := sql[i]
		switch {
		case (c == 'E' || c == 'e') && i+1 < n && sql[i+1] == '\'':
			// E'...': a backslash escapes the next character.
			j := i + 2
			for j < n {
				if sql[j] == '\\' && j+1 < n {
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
			if j < n {
				j++
			}
			i = j
			if !other() {
				return false
			}
		case c == '\'' || c == '"':
			i = quoted(c)
			if !other() {
				return false
			}
		case c == '$':
			// Dollar quote ($tag$ ... $tag$), if this is an opening tag.
			j := i + 1
			for j < n && isIdent(sql[j]) && sql[j] != '$' {
				j++
			}
			if j < n && sql[j] == '$' {
				tag := sql[i : j+1]
				if end := strings.Index(sql[j+1:], tag); end >= 0 {
					i = j + 1 + end + len(tag)
					if !other() {
						return false
					}
					continue
				}
			}
			i++
			first = false
		case c == '(':
			depth++
			i++
			first = false
		case c == ')':
			if depth > 0 {
				depth--
			}
			i++
			first = false
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80:
			j := i + 1
			for j < n && isIdent(sql[j]) {
				j++
			}
			w := strings.ToUpper(sql[i:j])
			i = j
			if first {
				if w != "COPY" {
					return false
				}
				first = false
				continue
			}
			if depth != 0 {
				continue
			}
			switch w {
			case "FROM", "TO":
				dir = w
			case "STDIN", "STDOUT":
				// stdin/stdout name the COPY's source only once a
				// FROM/TO has been seen at depth 0 before them.
				// Before that they are the table name (COPY stdin
				// FROM stdin, COPY stdout FROM stdin, COPY stdin
				// TO stdout) and scanning must go on.
				if dir != "" {
					return dir == "FROM" && w == "STDIN"
				}
			case "PROGRAM":
				if dir != "" {
					return false
				}
			}
		default:
			i++
			first = false
		}
	}
}

// skipCopyData returns the index of the newline that ends the \. line closing
// a COPY ... FROM stdin data block (or len(src)): it starts at i, just past
// the COPY statement's semicolon, drops the rest of that line, then every
// data line up to a line holding only \. (a line with \. inside other text is
// data, as in psql).
func skipCopyData(src string, i int) int {
	for i < len(src) && src[i] != '\n' {
		i++
	}
	if i < len(src) {
		i++ // the newline ending the COPY statement's own line
	}
	for i < len(src) {
		j := i
		for j < len(src) && src[j] != '\n' {
			j++
		}
		if strings.TrimRight(src[i:j], " \t\r") == `\.` {
			return j
		}
		i = j + 1
	}
	return len(src)
}

// Kind is the coarse class of a statement.
type Kind int

// The classes.
const (
	QuerySide Kind = iota
	DDL
	Other
)

var ddlWords = map[string]bool{
	"CREATE": true, "ALTER": true, "DROP": true, "COMMENT": true, "SECURITY": true, "REINDEX": false,
	"IMPORT": true, "REASSIGN": true, "GRANT": false, "REVOKE": false, "DO": true, "LOAD": true,
}

var queryWords = map[string]bool{
	"SELECT": true, "WITH": true, "VALUES": true, "TABLE": true, "INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true,
	"EXPLAIN": true, "COPY": true, "PREPARE": true, "EXECUTE": true, "DEALLOCATE": true, "DECLARE": true, "FETCH": true, "MOVE": true,
	"CLOSE": true, "BEGIN": true, "START": true, "COMMIT": true, "END": true, "ROLLBACK": true, "SAVEPOINT": true, "RELEASE": true,
	"SET": true, "RESET": true, "SHOW": true, "LISTEN": true, "UNLISTEN": true, "NOTIFY": true, "CALL": true, "TRUNCATE": true,
	"LOCK": true, "VACUUM": true, "ANALYZE": true, "ANALYSE": true, "CHECKPOINT": true, "DISCARD": true, "REFRESH": true, "CLUSTER": true,
	"REINDEX": true, "GRANT": true, "REVOKE": true, "REPACK": true, "WAIT": true,
}

// Classify looks at the first keyword (and, for CREATE ... AS, nothing more:
// CREATE TABLE AS is DDL by decision D2).
func Classify(sql string) Kind {
	w := strings.ToUpper(firstWord(sql))
	switch {
	case queryWords[w]:
		return QuerySide
	case ddlWords[w]:
		return DDL
	case strings.HasPrefix(sql, "("):
		return QuerySide
	}
	return Other
}

func firstWord(s string) string {
	s = strings.TrimLeft(s, " \t\r\n")
	i := 0
	for i < len(s) && (s[i] == '_' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
		i++
	}
	return s[:i]
}

// Translator turns one statement into QLX code. Warnings are kept.
type Translator func(sql string) (code string, warnings []string, err error)

// Status of one statement.
const (
	SkippedDDL   = "skipped-ddl"
	SkippedOther = "skipped-other"
	Untranslated = "untranslated"
	Translated   = "translated"
)

// Entry is one ledger row.
type Entry struct {
	ID       string   `json:"id"`
	File     string   `json:"file"`
	Line     int      `json:"line"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Code     string   `json:"-"`
	SQL      string   `json:"-"`
}

// Ledger is the file written by `qlx regress`.
type Ledger struct {
	Source  string  `json:"source"`
	Entries []Entry `json:"entries"`
}

// Build runs the first two stages over files (name -> content).
func Build(source string, files map[string]string, tr Translator) *Ledger {
	l := &Ledger{Source: source}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, s := range Split(name, files[name]) {
			e := Entry{ID: s.ID(), File: s.File, Line: s.Line, SQL: s.SQL}
			switch Classify(s.SQL) {
			case DDL:
				e.Status, e.Reason = SkippedDDL, "DDL (decision D2)"
			case Other:
				e.Status, e.Reason = SkippedOther, "not a query-side statement: "+firstWord(s.SQL)
			default:
				code, warns, err := tr(s.SQL)
				if err != nil {
					e.Status, e.Reason = Untranslated, firstLine(err.Error())
				} else {
					e.Status, e.Code, e.Warnings = Translated, code, warns
				}
			}
			l.Entries = append(l.Entries, e)
		}
	}
	return l
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Counts summarises by status.
func (l *Ledger) Counts() map[string]int {
	c := map[string]int{}
	for _, e := range l.Entries {
		c[e.Status]++
	}
	return c
}

// Regressions lists entries that were translated (or better) in old and are
// untranslated now, plus entries that vanished from the source.
func Regressions(old, cur *Ledger) []string {
	now := map[string]Entry{}
	for _, e := range cur.Entries {
		now[e.ID] = e
	}
	var out []string
	for _, o := range old.Entries {
		if o.Status != Translated {
			continue
		}
		n, ok := now[o.ID]
		switch {
		case !ok:
			out = append(out, o.ID+": no longer present (statement text changed: re-record the ledger)")
		case n.Status != Translated:
			out = append(out, o.ID+": was translated, now "+n.Status+" ("+n.Reason+")")
		}
	}
	sort.Strings(out)
	return out
}

// Save writes the ledger as JSON.
func (l *Ledger) Save(path string) error {
	b, err := json.MarshalIndent(l, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// Load reads a ledger.
func Load(path string) (*Ledger, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var l Ledger
	return &l, json.Unmarshal(b, &l)
}

// EmitCases writes a Go file declaring one case per translated statement, for
// qtest.RunRegress. pkg is the package of the file; imports are what the
// translated snippets need besides qlx.
func EmitCases(pkg, importPrefix string, l *Ledger, imports []string) string {
	var b strings.Builder
	b.WriteString("// Code generated by qlx regress; DO NOT EDIT.\n\npackage " + pkg + "\n\nimport (\n")
	b.WriteString("\t\"github.com/noobmaisfier/qlx\"\n\t\"github.com/noobmaisfier/qlx/qtest\"\n")
	for _, im := range imports {
		if im != "github.com/noobmaisfier/qlx" && im != "github.com/noobmaisfier/qlx/qtest" {
			fmt.Fprintf(&b, "\t%q\n", im)
		}
	}
	b.WriteString(")\n\nvar _ = qlx.PG18\n\n// RegressCases are the translated statements.\nvar RegressCases = []qtest.RegressCase{\n")
	for _, e := range l.Entries {
		if e.Status != Translated {
			continue
		}
		fmt.Fprintf(&b, "\t{ID: %q, Original: %q, Build: func() qlx.Statement {\n", e.ID, e.SQL)
		for _, ln := range strings.Split(strings.TrimRight(e.Code, "\n"), "\n") {
			b.WriteString("\t\t" + ln + "\n")
		}
		b.WriteString("\t\treturn stmt\n\t}},\n")
	}
	b.WriteString("}\n")
	return b.String()
}
