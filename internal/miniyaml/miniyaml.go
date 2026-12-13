// Package miniyaml reads the small YAML subset QLX's config uses, so the
// tool needs no dependency: nested mappings by indentation, block lists,
// inline lists, quoted and plain scalars, comments. Anchors, multi-document
// streams, block scalars (| and >) and flow mappings are rejected with an
// error rather than guessed at.
package miniyaml

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type line struct {
	no     int
	indent int
	text   string
}

// Parse decodes a document into maps (map[string]any), lists ([]any) and
// scalars (string, int64, float64, bool, nil).
func Parse(src []byte) (any, error) {
	var lines []line
	// Editors on Windows often save a UTF-8 byte order mark; it is not part of the first key.
	text := strings.TrimPrefix(string(src), "\ufeff")
	ended := false // a "..." end-of-document marker was seen
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.Contains(raw, "\t") && strings.TrimLeft(raw, " ") != strings.TrimLeft(raw, " \t") {
			return nil, fmt.Errorf("line %d: tabs cannot indent YAML", i+1)
		}
		t := strings.TrimRight(stripComment(raw), " \t")
		if strings.TrimSpace(t) == "" {
			continue
		}
		ind := len(t) - len(strings.TrimLeft(t, " "))
		trimmed := strings.TrimSpace(t)
		// Document markers count only at column 0; indented, "..." or
		// "---" is ordinary content (which the parser then rejects or
		// reads in place, but never treats as a marker).
		if ind == 0 && trimmed == "..." {
			if ended {
				return nil, fmt.Errorf("line %d: multiple documents are not supported", i+1)
			}
			// End-of-document marker: it closes this document, so
			// anything (other than blank/comment lines) after it
			// would be a second document — a second "..." included.
			ended = true
			continue
		}
		if ind == 0 && trimmed == "---" {
			if ended || len(lines) > 0 {
				return nil, fmt.Errorf("line %d: multiple documents are not supported", i+1)
			}
			continue
		}
		if ended {
			return nil, fmt.Errorf("line %d: multiple documents are not supported", i+1)
		}
		lines = append(lines, line{i + 1, ind, strings.TrimLeft(t, " ")})
	}
	if len(lines) == 0 {
		return map[string]any{}, nil
	}
	p := &parser{lines: lines}
	v, err := p.block(lines[0].indent)
	if err != nil {
		return nil, err
	}
	if p.pos < len(lines) {
		return nil, fmt.Errorf("line %d: unexpected indentation", lines[p.pos].no)
	}
	return v, nil
}

// ToJSON parses src and re-encodes it as JSON, which the config loader then
// decodes into its struct with unknown keys rejected.
func ToJSON(src []byte) ([]byte, error) {
	v, err := Parse(src)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func stripComment(s string) string {
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'' && !inD:
			if inS {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					inS = false
				}
				break
			}
			// A quote opens a quoted scalar only at the start of a token; inside a
			// plain scalar ("don't") it is an ordinary character.
			if i == 0 || strings.IndexByte(" \t[,", s[i-1]) >= 0 {
				inS = true
			}
		case c == '"' && !inS:
			// Escaped when preceded by an odd number of backslashes.
			n := 0
			for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
				n++
			}
			if !inD || n%2 == 0 {
				inD = !inD
			}
		case c == '#' && !inS && !inD && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return s[:i]
		}
	}
	return s
}

type parser struct {
	lines []line
	pos   int
}

func isListItem(text string) bool {
	return strings.HasPrefix(text, "- ") || text == "-"
}

func (p *parser) block(indent int) (any, error) {
	l := p.lines[p.pos]
	if l.indent != indent {
		return nil, fmt.Errorf("line %d: unexpected indentation", l.no)
	}
	if isListItem(l.text) {
		return p.list(indent)
	}
	return p.mapping(indent)
}

func (p *parser) list(indent int) (any, error) {
	out := []any{}
	for p.pos < len(p.lines) {
		l := p.lines[p.pos]
		if l.indent < indent {
			break
		}
		if l.indent > indent {
			return nil, fmt.Errorf("line %d: unexpected indentation", l.no)
		}
		if !(strings.HasPrefix(l.text, "- ") || l.text == "-") {
			break
		}
		rest := strings.TrimSpace(strings.TrimPrefix(l.text, "-"))
		switch {
		case rest == "":
			p.pos++
			if p.pos < len(p.lines) && p.lines[p.pos].indent > indent {
				v, err := p.block(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			} else {
				out = append(out, nil)
			}
		case isListItem(rest):
			// "- - a" is a sequence inside a sequence. Checked before
			// isKeyValue: "- k: v" is a nested sequence of a mapping,
			// never the key "- k". The nested dash's column is taken
			// from the text itself (l.indent plus the offset of the
			// second dash within l.text), not assumed to be indent+2:
			// "-  - a" (two spaces) puts it three columns in, and the
			// following nested items align under that dash.
			off := 1 // past the first '-'
			for off < len(l.text) && (l.text[off] == ' ' || l.text[off] == '\t') {
				off++
			}
			col := l.indent + off
			p.lines[p.pos] = line{l.no, col, rest}
			v, err := p.list(col)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		case isKeyValue(rest):
			// "- key: value" opens a mapping whose keys sit two columns in.
			p.lines[p.pos] = line{l.no, indent + 2, rest}
			v, err := p.mapping(indent + 2)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		default:
			v, err := scalar(rest, l.no)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			p.pos++
		}
	}
	return out, nil
}

func isKeyValue(s string) bool {
	if strings.HasPrefix(s, "[") || strings.HasPrefix(s, "\"") || strings.HasPrefix(s, "'") {
		return false
	}
	i := strings.Index(s, ":")
	return i > 0 && (i == len(s)-1 || s[i+1] == ' ')
}

func (p *parser) mapping(indent int) (any, error) {
	out := map[string]any{}
	for p.pos < len(p.lines) {
		l := p.lines[p.pos]
		if l.indent < indent {
			break
		}
		if l.indent > indent {
			return nil, fmt.Errorf("line %d: unexpected indentation", l.no)
		}
		if !isKeyValue(l.text) {
			return nil, fmt.Errorf("line %d: expected \"key: value\", got %q", l.no, l.text)
		}
		i := strings.Index(l.text, ":")
		key := strings.TrimSpace(l.text[:i])
		if k, err := unquote(key); err == nil {
			key = k
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("line %d: duplicate key %q", l.no, key)
		}
		rest := strings.TrimSpace(l.text[i+1:])
		p.pos++
		if rest == "" {
			if p.pos < len(p.lines) && (p.lines[p.pos].indent > indent ||
				(p.lines[p.pos].indent == indent && isListItem(p.lines[p.pos].text))) {
				v, err := p.block(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				out[key] = v
			} else {
				out[key] = nil
			}
			continue
		}
		v, err := scalar(rest, l.no)
		if err != nil {
			return nil, err
		}
		out[key] = v
	}
	return out, nil
}

func unquote(s string) (string, error) {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strconv.Unquote(s)
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	return "", fmt.Errorf("not quoted")
}

func scalar(s string, no int) (any, error) {
	switch {
	case strings.HasPrefix(s, "|") || strings.HasPrefix(s, ">"):
		return nil, fmt.Errorf("line %d: block scalars are not supported", no)
	case strings.HasPrefix(s, "&") || strings.HasPrefix(s, "*") || strings.HasPrefix(s, "!"):
		return nil, fmt.Errorf("line %d: anchors, aliases and tags are not supported", no)
	case strings.HasPrefix(s, "{"):
		return nil, fmt.Errorf("line %d: flow mappings are not supported; use an indented mapping", no)
	case strings.HasPrefix(s, "["):
		pos := 0
		out, err := parseInlineList(s, &pos, no, 0)
		if err != nil {
			return nil, err
		}
		for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
			pos++
		}
		if pos != len(s) {
			return nil, fmt.Errorf("line %d: unexpected trailing content after inline list", no)
		}
		return out, nil
	}
	if u, err := unquote(s); err == nil {
		return u, nil
	}
	switch s {
	case "true", "True":
		return true, nil
	case "false", "False":
		return false, nil
	case "null", "Null", "~":
		return nil, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && strings.ContainsAny(s, ".eE") {
		return f, nil
	}
	return s, nil
}

const maxInlineListDepth = 64

func parseInlineList(s string, pos *int, no, depth int) ([]any, error) {
	if depth > maxInlineListDepth {
		return nil, fmt.Errorf("line %d: inline list nesting too deep", no)
	}
	*pos++ // skip '['
	skipInlineWS(s, pos)
	out := []any{}
	if *pos < len(s) && s[*pos] == ']' {
		*pos++
		return out, nil
	}
	for {
		skipInlineWS(s, pos)
		if *pos >= len(s) {
			return nil, fmt.Errorf("line %d: unterminated inline list", no)
		}
		if s[*pos] == ']' {
			// A trailing comma is legal in flow sequences:
			// [1, 2,] has two elements, not a third empty one.
			*pos++
			return out, nil
		}
		if s[*pos] == ',' {
			// [,] or [1,,2]: an empty element is not a value.
			return nil, fmt.Errorf("line %d: empty element in inline list", no)
		}
		var v any
		var err error
		if s[*pos] == '[' {
			v, err = parseInlineList(s, pos, no, depth+1)
		} else {
			start := *pos
			quoted := false
			switch s[*pos] {
			case '\'':
				quoted = true
				*pos++
				for *pos < len(s) {
					if s[*pos] == '\'' {
						*pos++
						if *pos < len(s) && s[*pos] == '\'' {
							*pos++
							continue
						}
						break
					}
					*pos++
				}
			case '"':
				quoted = true
				*pos++
				for *pos < len(s) {
					if s[*pos] == '\\' && *pos+1 < len(s) {
						*pos += 2
						continue
					}
					if s[*pos] == '"' {
						*pos++
						break
					}
					*pos++
				}
			}
			if quoted {
				skipInlineWS(s, pos)
				if *pos < len(s) && s[*pos] != ',' && s[*pos] != ']' {
					return nil, fmt.Errorf("line %d: unexpected %q after quoted scalar in inline list", no, s[*pos])
				}
			} else {
				for *pos < len(s) && s[*pos] != ',' && s[*pos] != ']' {
					*pos++
				}
			}
			v, err = scalar(strings.TrimSpace(s[start:*pos]), no)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		skipInlineWS(s, pos)
		if *pos >= len(s) {
			return nil, fmt.Errorf("line %d: unterminated inline list", no)
		}
		if s[*pos] == ',' {
			*pos++
			continue
		}
		if s[*pos] == ']' {
			*pos++
			return out, nil
		}
		return nil, fmt.Errorf("line %d: unexpected %q in inline list", no, s[*pos])
	}
}

func skipInlineWS(s string, pos *int) {
	for *pos < len(s) && (s[*pos] == ' ' || s[*pos] == '\t') {
		*pos++
	}
}
