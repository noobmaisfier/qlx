package catalog

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/noobmaisfier/qlx/internal/pgtool"
)

// FingerprintVersionCurrent is the fingerprint algorithm version written by
// Load into every freshly read schema. A lock written before versioning
// existed (no field in the file, marked 1 by ParseLock) holds fingerprints
// from the old algorithm: codegen refuses it outright (forcing a clean live
// regeneration to the current version) rather than emitting a Spec whose
// embedded SQL could never reproduce those fingerprints. A version newer
// than this is likewise refused.
const FingerprintVersionCurrent = 2

// FingerprintSQL returns one row (table, hash) per relation in the schemas
// passed as $1::text[]. The hash covers every column's name, type,
// nullability, default, identity, generation and (for views) updatability,
// plus the relation kind, the view's updatability and every primary-key,
// unique, foreign-key and exclusion constraint (name, validated/deferrable
// state, ON DELETE / ON MATCH actions (confdeltype/confmatchtype), columns
// and, for foreign keys, the referenced schema, table and columns), so any
// change that could break a generated query changes it. The same text is
// embedded in generated code, which is how VerifySchema compares only the
// tables an application uses. $1 must be bound as a text[] parameter. The
// (tbl, fp) two-column shape is the contract pgxexec.VerifySchema scans, so
// it is kept unchanged.
//
// Version 2 of the hash input separates fields with chr(31) (unit
// separator) and records (columns, constraints, top-level segments) with
// chr(30) (record separator) instead of punctuation that identifiers can
// commonly contain. That makes accidental collisions practically
// impossible, but it is not a proof: quoted identifiers can contain
// control bytes, so a crafted identifier containing chr(30) or chr(31)
// could shift a field boundary and collide with a different schema.
// Function calls are pg_catalog-qualified so a search_path cannot shadow
// them.
//
// Deliberately NOT hashed: the ON UPDATE action (confupdtype), exclusion
// operators and opclasses, and NULLS NOT DISTINCT
// (pg_index.indnullsnotdistinct). The generated code does not rely on any
// of them, so a change to one of them alone does not — and need not —
// change the fingerprint.
//
// Types are named by their schema and typname, not by format_type: format_type
// leaves out the schema of a type visible on the search_path, so the same
// column hashed differently under the generator's connection and under an
// application whose search_path does not include (say) the schema that holds
// citext or an enum.
const FingerprintSQL = `SELECT n.nspname || '.' || c.relname AS tbl,
       pg_catalog.md5(c.relkind::text || pg_catalog.chr(30) ||
           (CASE WHEN c.relkind = 'v' THEN pg_catalog.pg_relation_is_updatable(c.oid, true)::text ELSE '0' END) || pg_catalog.chr(30) ||
           COALESCE(pg_catalog.string_agg(a.attname || pg_catalog.chr(31) || tn.nspname || pg_catalog.chr(31) || t.typname || pg_catalog.chr(31) || a.atttypmod::text || pg_catalog.chr(31) ||
            (a.attnotnull AND COALESCE(nn.convalidated, true))::text || pg_catalog.chr(31) || a.atthasdef::text || pg_catalog.chr(31) || a.attidentity::text || pg_catalog.chr(31) ||
            a.attgenerated::text || pg_catalog.chr(31) ||
            (CASE WHEN c.relkind = 'v' THEN pg_catalog.pg_column_is_updatable(c.oid, a.attnum, true) ELSE false END)::text, pg_catalog.chr(30) ORDER BY a.attnum) FILTER (WHERE a.attnum IS NOT NULL), '') || pg_catalog.chr(30) ||
           COALESCE((SELECT pg_catalog.string_agg(co.conname || pg_catalog.chr(31) || co.contype::text || pg_catalog.chr(31) || co.convalidated::text || pg_catalog.chr(31) ||
                    co.condeferrable::text || pg_catalog.chr(31) || co.condeferred::text || pg_catalog.chr(31) || co.confdeltype::text || pg_catalog.chr(31) || co.confmatchtype::text || pg_catalog.chr(31) ||
                    COALESCE((SELECT pg_catalog.string_agg(a2.attname, pg_catalog.chr(31) ORDER BY u.ord)
                              FROM pg_catalog.unnest(co.conkey) WITH ORDINALITY u(attnum, ord)
                              JOIN pg_attribute a2 ON a2.attrelid = co.conrelid AND a2.attnum = u.attnum), '') || pg_catalog.chr(31) ||
                    COALESCE((SELECT n2.nspname || pg_catalog.chr(31) || c2.relname
                              FROM pg_class c2 JOIN pg_namespace n2 ON n2.oid = c2.relnamespace
                              WHERE c2.oid = co.confrelid), '') || pg_catalog.chr(31) ||
                    COALESCE((SELECT pg_catalog.string_agg(a3.attname, pg_catalog.chr(31) ORDER BY u2.ord)
                              FROM pg_catalog.unnest(co.confkey) WITH ORDINALITY u2(attnum, ord)
                              JOIN pg_attribute a3 ON a3.attrelid = co.confrelid AND a3.attnum = u2.attnum), ''), pg_catalog.chr(30) ORDER BY co.conname, co.oid)
             FROM pg_constraint co WHERE co.conrelid = c.oid AND co.contype IN ('p', 'u', 'f', 'x')), '')) AS fp
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
LEFT JOIN pg_type t ON t.oid = a.atttypid
LEFT JOIN pg_namespace tn ON tn.oid = t.typnamespace
LEFT JOIN LATERAL (
    SELECT cnn.convalidated
    FROM pg_constraint cnn
    WHERE cnn.conrelid = a.attrelid AND cnn.contype = 'n' AND cnn.conkey = ARRAY[a.attnum]
    ORDER BY cnn.oid LIMIT 1
) nn ON true
WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND n.nspname = ANY($1::text[]) AND NOT c.relispartition
GROUP BY 1, c.oid, c.relkind ORDER BY 1`

// textArray renders the schema list as an SQL text[] expression and the psql
// variables that carry the names. The expression only names variables; psql
// quotes their values (:'name') as string literals, so no schema name is
// ever concatenated into SQL text here and any name PostgreSQL accepts —
// dashes, spaces, quotes, unicode — is safe. Names reach psql as separate
// exec arguments (-v name=value, no shell), so the only names refused are
// the empty name and names containing a NUL byte, which an exec argument
// cannot carry.
func textArray(schemas []string) (string, map[string]string, error) {
	if len(schemas) == 0 {
		return "ARRAY[]::text[]", nil, nil
	}
	parts := make([]string, len(schemas))
	vars := make(map[string]string, len(schemas))
	for i, s := range schemas {
		if s == "" || strings.ContainsRune(s, '\x00') {
			return "", nil, fmt.Errorf("schema name %q: empty or containing a NUL byte is not supported", s)
		}
		name := fmt.Sprintf("schema_%d", i)
		vars[name] = s
		parts[i] = ":'" + name + "'"
	}
	return "ARRAY[" + strings.Join(parts, ",") + "]::text[]", vars, nil
}

const loadSQL = `
WITH RECURSIVE
rel AS (
  SELECT c.oid, n.nspname AS schema, c.relname AS name, c.relkind::text AS kind
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND n.nspname = ANY(%[1]s) AND NOT c.relispartition
),
fn AS (
  SELECT p.oid, n.nspname AS schema, p.proname AS name, p.prokind::text AS kind, p.prokind, p.proargtypes,
         p.proargnames, p.proargmodes, p.prorettype, p.proretset, p.proisstrict, p.provolatile,
         p.provariadic, p.pronargdefaults, p.proallargtypes
  FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
  WHERE n.nspname = ANY(%[1]s) AND p.prokind IN ('f', 'p')
    AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = p.oid AND d.deptype = 'e')
),
seed(oid) AS (
  SELECT a.atttypid FROM pg_attribute a JOIN rel ON rel.oid = a.attrelid WHERE a.attnum > 0 AND NOT a.attisdropped
  UNION SELECT unnest(string_to_array(fn.proargtypes::text, ' ')::oid[]) FROM fn WHERE fn.proargtypes::text <> ''
  UNION SELECT fn.prorettype FROM fn WHERE fn.prokind = 'f'
  UNION SELECT unnest(fn.proallargtypes) FROM fn WHERE fn.proallargtypes IS NOT NULL
  UNION SELECT fn.provariadic FROM fn WHERE fn.provariadic <> 0
),
ref(oid) AS (
  SELECT oid FROM seed
  UNION
  SELECT x.oid FROM ref
    JOIN pg_type t ON t.oid = ref.oid
    LEFT JOIN pg_range r ON r.rngtypid = t.oid OR r.rngmultitypid = t.oid
    CROSS JOIN LATERAL (VALUES (t.typelem), (t.typbasetype), (r.rngsubtype), (r.rngtypid)) AS x(oid)
  WHERE x.oid IS NOT NULL AND x.oid <> 0
)
SELECT json_build_object(
 'server_version_num', current_setting('server_version_num')::int,
 'schemas', to_json(%[1]s),
 'tables', COALESCE((SELECT json_agg(json_build_object(
     'schema', rel.schema, 'name', rel.name, 'kind', rel.kind,
     'columns', COALESCE((SELECT json_agg(json_build_object(
          'num', a.attnum, 'name', a.attname, 'type_oid', a.atttypid::bigint,
          'type_name', format_type(a.atttypid, a.atttypmod),
          'not_null', (a.attnotnull AND COALESCE(nn.convalidated, true)),
          'has_default', a.atthasdef, 'identity', a.attidentity::text, 'generated', a.attgenerated::text
        ) ORDER BY a.attnum)
        FROM pg_attribute a
        LEFT JOIN LATERAL (
            SELECT cnn.convalidated
            FROM pg_constraint cnn
            WHERE cnn.conrelid = a.attrelid AND cnn.contype = 'n' AND cnn.conkey = ARRAY[a.attnum]
            ORDER BY cnn.oid LIMIT 1
        ) nn ON true
        WHERE a.attrelid = rel.oid AND a.attnum > 0 AND NOT a.attisdropped), '[]'::json),
     'primary_key', COALESCE((SELECT json_agg(a.attname ORDER BY k.ord)
        FROM pg_index i
        CROSS JOIN LATERAL unnest(i.indkey::int2[]) WITH ORDINALITY k(attnum, ord)
        JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
        WHERE i.indrelid = rel.oid AND i.indisprimary), '[]'::json),
     'constraints', COALESCE((SELECT json_agg(json_build_object(
          'name', co.conname, 'type', co.contype::text,
          'columns', COALESCE((SELECT json_agg(a.attname ORDER BY u.ord)
              FROM unnest(co.conkey) WITH ORDINALITY u(attnum, ord)
              JOIN pg_attribute a ON a.attrelid = co.conrelid AND a.attnum = u.attnum), '[]'::json),
          'ref_schema', (SELECT n2.nspname FROM pg_class c2 JOIN pg_namespace n2 ON n2.oid = c2.relnamespace WHERE c2.oid = co.confrelid),
          'ref_table', (SELECT c2.relname FROM pg_class c2 WHERE c2.oid = co.confrelid),
          'ref_columns', (SELECT json_agg(a.attname ORDER BY u.ord)
              FROM unnest(co.confkey) WITH ORDINALITY u(attnum, ord)
              JOIN pg_attribute a ON a.attrelid = co.confrelid AND a.attnum = u.attnum)
        ) ORDER BY co.conname)
        FROM pg_constraint co WHERE co.conrelid = rel.oid AND co.contype IN ('p', 'u', 'f', 'x')), '[]'::json)
   ) ORDER BY rel.schema, rel.name) FROM rel), '[]'::json),
 'types', COALESCE((SELECT json_agg(json_build_object(
     'oid', t.oid::bigint, 'schema', n.nspname, 'name', t.typname, 'kind', t.typtype::text,
     'category', t.typcategory::text, 'elem', t.typelem::bigint, 'base', t.typbasetype::bigint,
     'range_subtype', COALESCE(r.rngsubtype, 0)::bigint, 'multi_of', COALESCE(mr.rngtypid, 0)::bigint,
     'extension', COALESCE((SELECT e.extname FROM pg_depend d JOIN pg_extension e ON e.oid = d.refobjid
                            WHERE d.objid = t.oid AND d.deptype = 'e' LIMIT 1), '')
   ) ORDER BY t.oid)
   FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
   LEFT JOIN pg_range r ON r.rngtypid = t.oid
   LEFT JOIN pg_range mr ON mr.rngmultitypid = t.oid
   WHERE t.oid IN (SELECT oid FROM ref)), '[]'::json),
 'enums', COALESCE((SELECT json_agg(json_build_object('type_oid', x.typ::bigint, 'labels', x.labels) ORDER BY x.typ)
   FROM (SELECT e.enumtypid AS typ, json_agg(e.enumlabel ORDER BY e.enumsortorder) AS labels
         FROM pg_enum e WHERE e.enumtypid IN (SELECT oid FROM ref) GROUP BY e.enumtypid) x), '[]'::json),
 'funcs', COALESCE((SELECT json_agg(json_build_object(
     'schema', fn.schema, 'name', fn.name, 'kind', fn.kind,
     'arg_types', CASE WHEN fn.proargtypes::text = '' THEN '[]'::json ELSE to_json(string_to_array(fn.proargtypes::text, ' ')::bigint[]) END,
     'arg_names', COALESCE(to_json(fn.proargnames), '[]'::json),
     'arg_modes', COALESCE(to_json(fn.proargmodes), '[]'::json),
     'return_type', fn.prorettype::bigint, 'returns_set', fn.proretset, 'strict', fn.proisstrict,
     'volatility', fn.provolatile::text, 'has_variadic', fn.provariadic <> 0, 'has_defaults', fn.pronargdefaults > 0,
     'all_arg_types', CASE WHEN fn.proallargtypes IS NULL THEN NULL ELSE to_json(fn.proallargtypes::bigint[]) END,
     'defaults', fn.pronargdefaults, 'variadic_type', fn.provariadic::bigint
   ) ORDER BY fn.schema, fn.name, fn.oid) FROM fn), '[]'::json)
)::text;
`

// AllSchemas is the value of the schemas setting that means "every schema".
const AllSchemas = "*"

// resolveSQL lists the schemas that hold something QLX generates for: tables,
// views, materialized views, foreign tables, functions or procedures. System
// schemas (pg_*, information_schema) and schemas that belong to an extension
// (PostGIS's topology, for one) are left out. An empty schema is left out too:
// it would add nothing, and a second schema changes how every name is built.
// resolveSQL emits each schema name hex-encoded (UTF-8): the output is
// parsed line by line, and a name containing a newline, or leading or
// trailing spaces, would otherwise be mangled or split in two.
const resolveSQL = `
SELECT encode(convert_to(n.nspname, 'UTF8'), 'hex') FROM pg_namespace n
WHERE left(n.nspname, 3) <> 'pg_' AND n.nspname <> 'information_schema'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d
                  WHERE d.classid = 'pg_namespace'::regclass AND d.objid = n.oid AND d.deptype = 'e')
  AND (EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = n.oid AND c.relkind IN ('r', 'p', 'v', 'm', 'f') AND NOT c.relispartition)
    OR EXISTS (SELECT 1 FROM pg_proc p WHERE p.pronamespace = n.oid AND p.prokind IN ('f', 'p')
                 AND NOT EXISTS (SELECT 1 FROM pg_depend dp WHERE dp.objid = p.oid AND dp.deptype = 'e')))
ORDER BY 1`

// ResolveSchemas turns the schemas setting into a list of names. A list of
// names is returned as it is. ["*"] becomes every schema that holds tables or
// functions (see resolveSQL) except those in exclude. "*" cannot be mixed with
// names, and exclude only applies to "*".
func ResolveSchemas(c pgtool.Conn, schemas, exclude []string) ([]string, error) {
	all := false
	for _, sc := range schemas {
		if sc == AllSchemas {
			all = true
		}
	}
	if !all {
		if len(exclude) > 0 {
			return nil, fmt.Errorf(`exclude_schemas only applies to schemas: ["*"]`)
		}
		return schemas, nil
	}
	if len(schemas) != 1 {
		return nil, fmt.Errorf(`schemas: "*" means every schema and cannot be combined with other names`)
	}
	out, err := c.Query(resolveSQL)
	if err != nil {
		return nil, fmt.Errorf("listing schemas: %w", err)
	}
	skip := map[string]bool{}
	for _, e := range exclude {
		skip[e] = true
	}
	var got []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		raw, err := hex.DecodeString(line)
		if err != nil {
			return nil, fmt.Errorf("listing schemas: undecodable schema name %q", line)
		}
		if name := string(raw); name != "" && !skip[name] {
			got = append(got, name)
		}
	}
	if len(got) == 0 {
		return nil, fmt.Errorf(`schemas: "*" matched no schema with tables or functions`)
	}
	return PublicFirst(got), nil
}

// PublicFirst puts "public" at the head of a list of schemas and keeps the
// rest in order. The first schema of the config is the principal one (its
// objects keep plain Go names), and for "*" that should be public.
func PublicFirst(schemas []string) []string {
	out := slices.Clone(schemas)
	if i := slices.Index(out, "public"); i > 0 {
		out = slices.Insert(slices.Delete(out, i, i+1), 0, "public")
	}
	return out
}

// Load reads the model for the given schemas from a live server.
func Load(c pgtool.Conn, schemas []string) (*Schema, error) {
	arr, vars, err := textArray(schemas)
	if err != nil {
		return nil, err
	}
	out, err := c.QueryVars(fmt.Sprintf(loadSQL, arr), vars)
	if err != nil {
		return nil, fmt.Errorf("introspection failed: %w", err)
	}
	var s Schema
	if err := json.Unmarshal(out, &s); err != nil {
		return nil, fmt.Errorf("introspection returned unexpected JSON: %w", err)
	}
	s.FingerprintVersion = FingerprintVersionCurrent
	fp, err := c.QueryVars(strings.ReplaceAll(FingerprintSQL, "$1::text[]", arr), vars)
	if err != nil {
		return nil, fmt.Errorf("fingerprint query failed: %w", err)
	}
	fps, perr := parseFingerprints(fp)
	if perr != nil {
		// A duplicate reassembled key means a table name contained a fake
		// row terminator and the batch output was mis-split: trust none of
		// it, and look every table up individually below.
		fps = nil
	}
	for i := range s.Tables {
		t := &s.Tables[i]
		key := t.Schema + "." + t.Name
		if v, ok := fps[key]; ok {
			t.Fingerprint = v
			continue
		}
		// The multi-row psql output is line-oriented, so a table (or
		// schema) name containing a newline — or leading/trailing
		// spaces that the connection's overall TrimSpace eats — cannot
		// be reassembled reliably from it. Those tables are looked up
		// one at a time, comparing the exact name in SQL instead. A
		// failure here is loud, not a silently empty fingerprint: an
		// empty fingerprint would make VerifySchema fail mysteriously
		// (or, worse, be skipped) instead of telling the user now.
		v, err := fingerprintOf(c, arr, vars, key)
		if err != nil {
			return nil, fmt.Errorf("fingerprint for %s: %w", key, err)
		}
		if v == "" {
			return nil, fmt.Errorf("fingerprint for %s: empty result", key)
		}
		t.Fingerprint = v
	}
	if err := applyViewNullability(c, &s); err != nil {
		return nil, err
	}
	s.Normalize()
	return &s, nil
}

// errDuplicateFingerprintRow reports that reassembly produced the same tbl
// key twice, which the SQL (one row per relation) cannot legitimately do:
// a table name contained a fake terminator ("|<32hex>\n") and the batch
// output was mis-split. Load then trusts none of the batch rows and falls
// back to a per-table lookup (see fingerprintOf) for every table.
var errDuplicateFingerprintRow = errors.New("catalog: duplicate fingerprint row")

// parseFingerprints reads the (tbl|fp) rows of FingerprintSQL from psql's
// unaligned output. A row is terminated by '|' + the 32-hex md5 + '\n', so
// a tbl containing newlines or '|' (e.g. "pipe|tbl") is reassembled whole
// instead of being split per line and TrimSpace-mangled. The SQL shape
// itself is unchanged — pgxexec.VerifySchema scans the same two columns
// through a driver, where newlines are no problem — only this text
// transport is tolerant. A tbl that itself contains a fake terminator
// ("|<32hex>\n") is mis-split here; that shows up either as a duplicate key
// (errDuplicateFingerprintRow) or as a missing exact key, and Load falls
// back to per-table lookups in both cases (see fingerprintOf).
func parseFingerprints(out []byte) (map[string]string, error) {
	fps := map[string]string{}
	s := string(out)
	start := 0
	for i := 0; i+33 <= len(s); i++ {
		if s[i] != '|' || !isMD5Hex(s[i+1:i+33]) {
			continue
		}
		if i+33 < len(s) && s[i+33] != '\n' {
			continue
		}
		key := s[start:i]
		if _, dup := fps[key]; dup {
			return nil, errDuplicateFingerprintRow
		}
		fps[key] = s[i+1 : i+33]
		if i+33 < len(s) {
			start = i + 34
			i = start - 1
		} else {
			break
		}
	}
	return fps, nil
}

func isMD5Hex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return len(s) == 32
}

// fingerprintOf returns one table's fingerprint by exact name match. The
// name travels as a psql variable (quoted by psql), so newlines, spaces
// and quotes in it are safe.
func fingerprintOf(c pgtool.Conn, arr string, vars map[string]string, tbl string) (string, error) {
	qvars := make(map[string]string, len(vars)+1)
	for k, v := range vars {
		qvars[k] = v
	}
	qvars["fp_table"] = tbl
	sql := "SELECT fp FROM (" + strings.ReplaceAll(FingerprintSQL, "$1::text[]", arr) + ") fpq WHERE tbl = :'fp_table'"
	out, err := c.QueryVars(sql, qvars)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	return line, nil
}
