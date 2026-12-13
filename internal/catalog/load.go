package catalog

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/noobmaisfier/qlx/internal/fpkey"
	"github.com/noobmaisfier/qlx/internal/pgtool"
)

// FingerprintVersionCurrent is the fingerprint algorithm version written by
// Load into every freshly read schema. A lock written with an older version
// holds fingerprints from an old algorithm: codegen and verify refuse it
// outright (forcing a clean live regeneration to the current version)
// rather than emitting or comparing a Spec whose embedded SQL could never
// reproduce those fingerprints. A version newer than this is likewise
// refused. Individual versions are described at FingerprintSQL.
const FingerprintVersionCurrent = 6

// FingerprintSQL returns one row (table, hash) per relation in the schemas
// passed as $1::text[] ($1 must be bound as a text[] parameter). The same
// text is embedded in generated code, which is how VerifySchema compares
// only the tables an application uses, and the (tbl, fp) two-column shape
// is the contract pgxexec.VerifySchema scans, so it is kept unchanged.
//
// What the hash covers (version 6):
//
//   - per relation: kind and, for views, updatability;
//   - per column: attnum-ordered name, type schema/name and typmod, the
//     full reachable type graph (domain base, array element,
//     range/multirange subtype, composite fields) with each reachable
//     type's schema/name, typtype, domain NOT NULL state, enum labels in
//     enumsortorder, domain CHECK names/validated state, and — for a
//     composite type — its ordered attributes (attnum, attname, field
//     type schema/name, atttypmod, collation schema/name), and — for a
//     range/multirange type — its subtype collation and canonical /
//     subtype-opclass / subtype-diff function and opclass names;
//     column collation schema/name,
//     effective NOT NULL, has-default, identity, generated kind, and for
//     views column updatability;
//   - per view: the base-column facts the query depends on (every column
//     named by pg_depend for the view's _RETURN rule, followed through
//     nested views; name, attnum, effective NOT NULL, has-default,
//     identity, generated) — a superset of what applyViewNullability reads;
//   - per primary-key/unique/foreign-key/exclusion/check constraint:
//     name, type, validated/deferrable/deferred state, ON DELETE / ON
//     UPDATE / ON MATCH actions, ON DELETE SET NULL column list
//     (confdelsetcols, in array order), PERIOD flag (conperiod; 'false'
//     where the catalog column does not exist (PostgreSQL < 18), matching
//     PostgreSQL 18's value for a non-PERIOD constraint),
//     key columns, referenced schema/table/columns for foreign keys,
//     exclusion operators (schema/name), opclasses (schema/name and access
//     method), INCLUDEd index attribute names (indkey positions beyond
//     indnkeyatts, in order), and NULLS NOT DISTINCT.
//
// Encoding: every leaf field is length-prefixed (octet_length(v) || ':' ||
// v), records and segments are length-prefixed wholes, records have a
// fixed field count/order and are aggregated in deterministic order
// (attnum; the ordinality of conkey/confkey/conexclop/indclass/indkey;
// constraint conname, oid), so the hash input is uniquely decodable and
// distinct tuples of the hashed facts never share one input — any
// fingerprint collision is an md5 collision only. Function calls are
// pg_catalog-qualified and text sort keys are COLLATE "C", so neither a
// search_path nor the server's database collation can change the result.
// Types are named by schema and typname, never format_type (which omits
// the schema of search_path-visible types).
//
// Known limits — changes here do NOT move the fingerprint:
//   - check constraint expressions, and deparsed expressions/predicates
//     generally (search_path-sensitive; generated code does not rely on
//     them — a CHECK rebodied with the same name/columns is invisible);
//   - default and generated-column expressions (only the has-default /
//     generated-kind facts above are hashed);
//   - the view query tree beyond its referenced base columns: join kind
//     (LEFT vs INNER), aggregation/function/expression choice and other
//     inference-affecting rewrites that keep the output column types and
//     referenced columns (count(x) to max(x), INNER to LEFT JOIN) are not
//     hashed — the stored tree carries OIDs and is not parsed here
//     (deferred; see the report for this change);
//   - index predicates and expressions (an expression/partial index's
//     backing attributes are hashed only by name where they are index
//     columns, not by their defining expressions);
//   - operator/opclass/collation definitions beyond schema/name (and, for
//     opclasses, the access method name);
//   - triggers, rules other than a view's _RETURN, comments, privileges
//     and statistics — except insofar as they move a fact listed above
//     (e.g. an INSTEAD OF trigger moves view updatability);
//   - objects unreachable from every relation in the schemas (e.g. an
//     orphan enum type): fingerprints are per relation, so verify covers
//     those separately (catalog.SchemaEnumNames).
//
// FingerprintKey is the map key naming one relation's fingerprint, as
// carried by FingerprintSQL's tbl column and by the generated
// SchemaSpec.Fingerprints (see internal/fpkey for the encoding; the
// public qlx.FingerprintKey is the same function).
func FingerprintKey(schema, table string) string { return fpkey.Key(schema, table) }

const FingerprintSQL = `WITH RECURSIVE
rels AS (
    SELECT c.oid, c.relname, c.relkind, n.nspname
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND n.nspname = ANY($1::text[]) AND NOT c.relispartition
),
usedtypes(oid) AS (
    SELECT a.atttypid
    FROM pg_attribute a JOIN rels ON rels.oid = a.attrelid
    WHERE a.attnum > 0 AND NOT a.attisdropped
),
edges AS MATERIALIZED (
    SELECT t.oid AS src, v.oid AS dst
    FROM pg_type t
    LEFT JOIN pg_range r ON r.rngtypid = t.oid OR r.rngmultitypid = t.oid
    CROSS JOIN LATERAL (VALUES (t.typelem), (t.typbasetype), (r.rngsubtype), (r.rngtypid)) v(oid)
    WHERE v.oid IS NOT NULL AND v.oid <> 0
    UNION ALL
    SELECT t.oid, a2.atttypid
    FROM pg_type t
    JOIN pg_attribute a2 ON a2.attrelid = t.typrelid AND a2.attnum > 0 AND NOT a2.attisdropped
    WHERE t.typtype = 'c'
),
typeref(root, oid) AS (
    SELECT DISTINCT oid, oid FROM usedtypes
    UNION
    SELECT tr.root, e.dst
    FROM typeref tr
    JOIN edges e ON e.src = tr.oid
),
typefacts AS MATERIALIZED (
    SELECT t2.oid,
           COALESCE((SELECT pg_catalog.string_agg(pg_catalog.octet_length(e.enumlabel::text)::text || ':' || e.enumlabel::text, '' ORDER BY e.enumsortorder)
                     FROM pg_enum e WHERE e.enumtypid = t2.oid), '') AS labels,
           COALESCE((SELECT pg_catalog.string_agg(pg_catalog.octet_length(co2.conname::text)::text || ':' || co2.conname::text ||
                                                pg_catalog.octet_length(co2.convalidated::text)::text || ':' || co2.convalidated::text, '' ORDER BY co2.conname COLLATE "C", co2.oid)
                     FROM pg_constraint co2 WHERE co2.contypid = t2.oid AND co2.contype = 'c'), '') AS checks,
           COALESCE((SELECT pg_catalog.string_agg(
                            pg_catalog.octet_length(ca.attnum::text)::text || ':' || ca.attnum::text ||
                            pg_catalog.octet_length(ca.attname::text)::text || ':' || ca.attname::text ||
                            pg_catalog.octet_length(COALESCE(fn2.nspname::text, ''))::text || ':' || COALESCE(fn2.nspname::text, '') ||
                            pg_catalog.octet_length(COALESCE(ft.typname::text, ''))::text || ':' || COALESCE(ft.typname::text, '') ||
                            pg_catalog.octet_length(ca.atttypmod::text)::text || ':' || ca.atttypmod::text ||
                            pg_catalog.octet_length(COALESCE(cn2.nspname::text, ''))::text || ':' || COALESCE(cn2.nspname::text, '') ||
                            pg_catalog.octet_length(COALESCE(ccol.collname::text, ''))::text || ':' || COALESCE(ccol.collname::text, ''), '' ORDER BY ca.attnum)
                     FROM pg_attribute ca
                     LEFT JOIN pg_type ft ON ft.oid = ca.atttypid
                     LEFT JOIN pg_namespace fn2 ON fn2.oid = ft.typnamespace
                     LEFT JOIN pg_collation ccol ON ccol.oid = ca.attcollation
                     LEFT JOIN pg_namespace cn2 ON cn2.oid = ccol.collnamespace
                     WHERE ca.attrelid = t2.typrelid AND ca.attnum > 0 AND NOT ca.attisdropped), '') AS compattrs,
           COALESCE((SELECT
                            pg_catalog.octet_length(COALESCE(rn.nspname::text, ''))::text || ':' || COALESCE(rn.nspname::text, '') ||
                            pg_catalog.octet_length(COALESCE(rc.collname::text, ''))::text || ':' || COALESCE(rc.collname::text, '') ||
                            pg_catalog.octet_length(COALESCE(pn.nspname::text, ''))::text || ':' || COALESCE(pn.nspname::text, '') ||
                            pg_catalog.octet_length(COALESCE(cp.proname::text, ''))::text || ':' || COALESCE(cp.proname::text, '') ||
                            pg_catalog.octet_length(COALESCE(on2.nspname::text, ''))::text || ':' || COALESCE(on2.nspname::text, '') ||
                            pg_catalog.octet_length(COALESCE(oc.opcname::text, ''))::text || ':' || COALESCE(oc.opcname::text, '') ||
                            pg_catalog.octet_length(COALESCE(dn.nspname::text, ''))::text || ':' || COALESCE(dn.nspname::text, '') ||
                            pg_catalog.octet_length(COALESCE(dp.proname::text, ''))::text || ':' || COALESCE(dp.proname::text, '')
                     FROM pg_range rr
                     LEFT JOIN pg_collation rc ON rc.oid = rr.rngcollation
                     LEFT JOIN pg_namespace rn ON rn.oid = rc.collnamespace
                     LEFT JOIN pg_proc cp ON cp.oid = rr.rngcanonical
                     LEFT JOIN pg_namespace pn ON pn.oid = cp.pronamespace
                     LEFT JOIN pg_opclass oc ON oc.oid = rr.rngsubopc
                     LEFT JOIN pg_namespace on2 ON on2.oid = oc.opcnamespace
                     LEFT JOIN pg_proc dp ON dp.oid = rr.rngsubdiff
                     LEFT JOIN pg_namespace dn ON dn.oid = dp.pronamespace
                     WHERE rr.rngtypid = t2.oid OR rr.rngmultitypid = t2.oid
                     LIMIT 1), '') AS rngattrs
    FROM pg_type t2
    WHERE t2.oid IN (SELECT oid FROM typeref)
),
typerefs(root, facts) AS MATERIALIZED (
    SELECT tr.root,
           pg_catalog.jsonb_object_agg(pg_catalog.octet_length(tr.ns::text)::text || ':' || tr.ns::text ||
                                          pg_catalog.octet_length(tr.name::text)::text || ':' || tr.name::text, tr.rec)::text
    FROM (
        SELECT tr.root, tn2.nspname AS ns, t2.typname AS name,
               pg_catalog.octet_length(tn2.nspname::text)::text || ':' || tn2.nspname::text ||
               pg_catalog.octet_length(t2.typname::text)::text || ':' || t2.typname::text ||
               pg_catalog.octet_length(t2.typtype::text)::text || ':' || t2.typtype::text ||
               pg_catalog.octet_length(t2.typnotnull::text)::text || ':' || t2.typnotnull::text ||
               pg_catalog.octet_length(tf.labels)::text || ':' || tf.labels ||
               pg_catalog.octet_length(tf.checks)::text || ':' || tf.checks ||
               pg_catalog.octet_length(tf.compattrs)::text || ':' || tf.compattrs ||
               pg_catalog.octet_length(tf.rngattrs)::text || ':' || tf.rngattrs AS rec
        FROM typeref tr
        JOIN pg_type t2 ON t2.oid = tr.oid
        JOIN pg_namespace tn2 ON tn2.oid = t2.typnamespace
        JOIN typefacts tf ON tf.oid = t2.oid
    ) tr
    GROUP BY tr.root
),
viewdeps(viewoid, relid, attnum) AS (
    SELECT rw.ev_class, d.refobjid, d.refobjsubid
    FROM pg_rewrite rw
    JOIN pg_depend d ON d.classid = 'pg_rewrite'::regclass AND d.objid = rw.oid
    WHERE rw.rulename = '_RETURN'
      AND d.refclassid = 'pg_class'::regclass AND d.refobjsubid > 0
      AND rw.ev_class IN (SELECT oid FROM rels)
    UNION
    SELECT vd.viewoid, d.refobjid, d.refobjsubid
    FROM viewdeps vd
    JOIN pg_class vc ON vc.oid = vd.relid AND vc.relkind IN ('v', 'm')
    JOIN pg_rewrite rw ON rw.ev_class = vd.relid AND rw.rulename = '_RETURN'
    JOIN pg_depend d ON d.classid = 'pg_rewrite'::regclass AND d.objid = rw.oid
    WHERE d.refclassid = 'pg_class'::regclass AND d.refobjsubid > 0
)
SELECT q.tbl, pg_catalog.md5(q.hash_input) AS fp
FROM (
    SELECT raw.tbl,
           pg_catalog.octet_length(raw.relkind)::text || ':' || raw.relkind ||
           pg_catalog.octet_length(raw.updatable)::text || ':' || raw.updatable ||
           pg_catalog.octet_length(raw.viewseg)::text || ':' || raw.viewseg ||
           pg_catalog.octet_length(raw.colseg)::text || ':' || raw.colseg ||
           pg_catalog.octet_length(raw.conseg)::text || ':' || raw.conseg AS hash_input
    FROM (
        SELECT (CASE WHEN pg_catalog.strpos(c.nspname, '.') > 0 OR pg_catalog.strpos(c.relname, '.') > 0
                     THEN pg_catalog.octet_length(c.nspname)::text || ':' || c.nspname || '.' || pg_catalog.octet_length(c.relname)::text || ':' || c.relname
                     ELSE c.nspname || '.' || c.relname END) AS tbl,
               c.relkind::text AS relkind,
               (CASE WHEN c.relkind = 'v' THEN pg_catalog.pg_relation_is_updatable(c.oid, true)::text ELSE '0' END) AS updatable,
               viewseg.seg AS viewseg,
               colseg.seg AS colseg,
               conseg.seg AS conseg
        FROM rels c
        CROSS JOIN LATERAL (
            SELECT COALESCE((
                SELECT pg_catalog.string_agg(pg_catalog.octet_length(vd.rec)::text || ':' || vd.rec, '' ORDER BY vd.ns COLLATE "C", vd.tbl COLLATE "C", vd.attnum)
                FROM (
                    SELECT n3.nspname AS ns, c3.relname AS tbl, a3.attnum,
                           pg_catalog.octet_length(n3.nspname::text)::text || ':' || n3.nspname::text ||
                           pg_catalog.octet_length(c3.relname::text)::text || ':' || c3.relname::text ||
                           pg_catalog.octet_length(a3.attnum::text)::text || ':' || a3.attnum::text ||
                           pg_catalog.octet_length(a3.attname::text)::text || ':' || a3.attname::text ||
                           pg_catalog.octet_length((a3.attnotnull AND COALESCE(nn3.convalidated, true))::text)::text || ':' || (a3.attnotnull AND COALESCE(nn3.convalidated, true))::text ||
                           pg_catalog.octet_length(a3.atthasdef::text)::text || ':' || a3.atthasdef::text ||
                           pg_catalog.octet_length(a3.attidentity::text)::text || ':' || a3.attidentity::text ||
                           pg_catalog.octet_length(a3.attgenerated::text)::text || ':' || a3.attgenerated::text AS rec
                    FROM viewdeps vd
                    JOIN pg_class c3 ON c3.oid = vd.relid
                    JOIN pg_namespace n3 ON n3.oid = c3.relnamespace
                    JOIN pg_attribute a3 ON a3.attrelid = vd.relid AND a3.attnum = vd.attnum
                    LEFT JOIN LATERAL (
                        SELECT cnn.convalidated
                        FROM pg_constraint cnn
                        WHERE cnn.conrelid = a3.attrelid AND cnn.contype = 'n' AND cnn.conkey = ARRAY[a3.attnum]
                        ORDER BY cnn.oid LIMIT 1
                    ) nn3 ON true
                    WHERE vd.viewoid = c.oid
                ) vd
            ), '') AS seg
        ) viewseg
        CROSS JOIN LATERAL (
            SELECT COALESCE((
                SELECT pg_catalog.string_agg(pg_catalog.octet_length(cr.rec)::text || ':' || cr.rec, '' ORDER BY cr.attnum)
                FROM (
                    SELECT rawc.attnum,
                           pg_catalog.octet_length(rawc.attname)::text || ':' || rawc.attname ||
                           pg_catalog.octet_length(rawc.typns)::text || ':' || rawc.typns ||
                           pg_catalog.octet_length(rawc.typname)::text || ':' || rawc.typname ||
                           pg_catalog.octet_length(rawc.typmod)::text || ':' || rawc.typmod ||
                           pg_catalog.octet_length(rawc.typerefs)::text || ':' || rawc.typerefs ||
                           pg_catalog.octet_length(rawc.collns)::text || ':' || rawc.collns ||
                           pg_catalog.octet_length(rawc.collname)::text || ':' || rawc.collname ||
                           pg_catalog.octet_length(rawc.notnull)::text || ':' || rawc.notnull ||
                           pg_catalog.octet_length(rawc.hasdef)::text || ':' || rawc.hasdef ||
                           pg_catalog.octet_length(rawc.identity)::text || ':' || rawc.identity ||
                           pg_catalog.octet_length(rawc.generated)::text || ':' || rawc.generated ||
                           pg_catalog.octet_length(rawc.updatable)::text || ':' || rawc.updatable AS rec
                    FROM (
                        SELECT a.attnum, a.attname::text AS attname,
                               COALESCE(tn.nspname::text, '') AS typns,
                               COALESCE(t.typname::text, '') AS typname,
                               COALESCE(a.atttypmod::text, '') AS typmod,
                               COALESCE((SELECT facts FROM typerefs WHERE root = a.atttypid), '') AS typerefs,
                               COALESCE(cn.nspname::text, '') AS collns,
                               COALESCE(coll.collname::text, '') AS collname,
                               (a.attnotnull AND COALESCE(nn.convalidated, true))::text AS notnull,
                               a.atthasdef::text AS hasdef,
                               a.attidentity::text AS identity,
                               a.attgenerated::text AS generated,
                               (CASE WHEN c.relkind = 'v' THEN pg_catalog.pg_column_is_updatable(c.oid, a.attnum, true) ELSE false END)::text AS updatable
                        FROM pg_attribute a
                        LEFT JOIN pg_type t ON t.oid = a.atttypid
                        LEFT JOIN pg_namespace tn ON tn.oid = t.typnamespace
                        LEFT JOIN pg_collation coll ON coll.oid = a.attcollation
                        LEFT JOIN pg_namespace cn ON cn.oid = coll.collnamespace
                        LEFT JOIN LATERAL (
                            SELECT cnn.convalidated
                            FROM pg_constraint cnn
                            WHERE cnn.conrelid = a.attrelid AND cnn.contype = 'n' AND cnn.conkey = ARRAY[a.attnum]
                            ORDER BY cnn.oid LIMIT 1
                        ) nn ON true
                        WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
                    ) rawc
                ) cr
            ), '') AS seg
        ) colseg
        CROSS JOIN LATERAL (
            SELECT COALESCE((
                SELECT pg_catalog.string_agg(pg_catalog.octet_length(cr.rec)::text || ':' || cr.rec, '' ORDER BY cr.conname COLLATE "C", cr.oid)
                FROM (
                    SELECT rawk.conname, rawk.oid,
                           pg_catalog.octet_length(rawk.conname)::text || ':' || rawk.conname ||
                           pg_catalog.octet_length(rawk.contype)::text || ':' || rawk.contype ||
                           pg_catalog.octet_length(rawk.convalidated)::text || ':' || rawk.convalidated ||
                           pg_catalog.octet_length(rawk.condeferrable)::text || ':' || rawk.condeferrable ||
                           pg_catalog.octet_length(rawk.condeferred)::text || ':' || rawk.condeferred ||
                           pg_catalog.octet_length(rawk.confdeltype)::text || ':' || rawk.confdeltype ||
                           pg_catalog.octet_length(rawk.confupdtype)::text || ':' || rawk.confupdtype ||
                           pg_catalog.octet_length(rawk.confmatchtype)::text || ':' || rawk.confmatchtype ||
                           pg_catalog.octet_length(rawk.confdelsetcols)::text || ':' || rawk.confdelsetcols ||
                           pg_catalog.octet_length(rawk.conperiod)::text || ':' || rawk.conperiod ||
                           pg_catalog.octet_length(rawk.cols)::text || ':' || rawk.cols ||
                           pg_catalog.octet_length(rawk.ref)::text || ':' || rawk.ref ||
                           pg_catalog.octet_length(rawk.refcols)::text || ':' || rawk.refcols ||
                           pg_catalog.octet_length(rawk.exclops)::text || ':' || rawk.exclops ||
                           pg_catalog.octet_length(rawk.opclasses)::text || ':' || rawk.opclasses ||
                           pg_catalog.octet_length(rawk.nullsnotdistinct)::text || ':' || rawk.nullsnotdistinct ||
                           pg_catalog.octet_length(rawk.includecols)::text || ':' || rawk.includecols AS rec
                    FROM (
                        SELECT co.conname::text AS conname, co.oid,
                               co.contype::text AS contype,
                               co.convalidated::text AS convalidated,
                               co.condeferrable::text AS condeferrable,
                               co.condeferred::text AS condeferred,
                               co.confdeltype::text AS confdeltype,
                               co.confupdtype::text AS confupdtype,
                               co.confmatchtype::text AS confmatchtype,
                               COALESCE((SELECT pg_catalog.string_agg(pg_catalog.octet_length(a4.attname::text)::text || ':' || a4.attname::text, '' ORDER BY u3.ord)
                                         FROM pg_catalog.unnest(co.confdelsetcols::pg_catalog.int2[]) WITH ORDINALITY u3(attnum, ord)
                                         JOIN pg_attribute a4 ON a4.attrelid = co.conrelid AND a4.attnum = u3.attnum), '') AS confdelsetcols,
                               COALESCE(pg_catalog.to_jsonb(co) ->> 'conperiod', 'false') AS conperiod,
                               COALESCE((SELECT pg_catalog.string_agg(pg_catalog.octet_length(a2.attname::text)::text || ':' || a2.attname::text, '' ORDER BY u.ord)
                                         FROM pg_catalog.unnest(co.conkey) WITH ORDINALITY u(attnum, ord)
                                         JOIN pg_attribute a2 ON a2.attrelid = co.conrelid AND a2.attnum = u.attnum), '') AS cols,
                               COALESCE((SELECT pg_catalog.octet_length(n2.nspname::text)::text || ':' || n2.nspname::text ||
                                                pg_catalog.octet_length(c2.relname::text)::text || ':' || c2.relname::text
                                         FROM pg_class c2 JOIN pg_namespace n2 ON n2.oid = c2.relnamespace
                                         WHERE c2.oid = co.confrelid), '') AS ref,
                               COALESCE((SELECT pg_catalog.string_agg(pg_catalog.octet_length(a3.attname::text)::text || ':' || a3.attname::text, '' ORDER BY u2.ord)
                                         FROM pg_catalog.unnest(co.confkey) WITH ORDINALITY u2(attnum, ord)
                                         JOIN pg_attribute a3 ON a3.attrelid = co.confrelid AND a3.attnum = u2.attnum), '') AS refcols,
                               COALESCE((SELECT pg_catalog.string_agg(pg_catalog.octet_length(oprec.rec)::text || ':' || oprec.rec, '' ORDER BY oprec.ord)
                                         FROM (SELECT u.ord,
                                                      pg_catalog.octet_length(opn.nspname::text)::text || ':' || opn.nspname::text ||
                                                      pg_catalog.octet_length(op.oprname::text)::text || ':' || op.oprname::text AS rec
                                               FROM pg_catalog.unnest(co.conexclop::oid[]) WITH ORDINALITY u(opoid, ord)
                                               JOIN pg_operator op ON op.oid = u.opoid
                                               JOIN pg_namespace opn ON opn.oid = op.oprnamespace) oprec), '') AS exclops,
                               COALESCE((SELECT pg_catalog.string_agg(pg_catalog.octet_length(ops.rec)::text || ':' || ops.rec, '' ORDER BY ops.ord)
                                         FROM (SELECT u.ord,
                                                      pg_catalog.octet_length(opcn.nspname::text)::text || ':' || opcn.nspname::text ||
                                                      pg_catalog.octet_length(oc.opcname::text)::text || ':' || oc.opcname::text ||
                                                      pg_catalog.octet_length(am.amname::text)::text || ':' || am.amname::text AS rec
                                               FROM pg_catalog.unnest(ix.indclass::oid[]) WITH ORDINALITY u(opclassoid, ord)
                                               JOIN pg_opclass oc ON oc.oid = u.opclassoid
                                               JOIN pg_namespace opcn ON opcn.oid = oc.opcnamespace
                                               JOIN pg_am am ON am.oid = oc.opcmethod) ops), '') AS opclasses,
                               COALESCE(ix.indnullsnotdistinct::text, '') AS nullsnotdistinct,
                               COALESCE((SELECT pg_catalog.string_agg(pg_catalog.octet_length(a5.attname::text)::text || ':' || a5.attname::text, '' ORDER BY u5.ord)
                                         FROM pg_catalog.unnest(ix.indkey::pg_catalog.int2[]) WITH ORDINALITY u5(attnum, ord)
                                         JOIN pg_attribute a5 ON a5.attrelid = ix.indrelid AND a5.attnum = u5.attnum
                                         WHERE u5.ord > ix.indnkeyatts), '') AS includecols
                        FROM pg_constraint co
                        LEFT JOIN pg_index ix ON ix.indexrelid = co.conindid
                        WHERE co.conrelid = c.oid AND co.contype IN ('p', 'u', 'f', 'x', 'c')
                    ) rawk
                ) cr
            ), '') AS seg
        ) conseg
    ) raw
) q
ORDER BY 1`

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
    CROSS JOIN LATERAL (
      SELECT v.oid FROM (VALUES (t.typelem), (t.typbasetype), (r.rngsubtype), (r.rngtypid)) AS v(oid)
      UNION ALL
      SELECT a2.atttypid FROM pg_attribute a2
      WHERE a2.attrelid = t.typrelid AND a2.attnum > 0 AND NOT a2.attisdropped AND t.typtype = 'c'
    ) AS x(oid)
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
        WHERE i.indrelid = rel.oid AND i.indisprimary AND k.ord <= i.indnkeyatts), '[]'::json),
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

// checkSchemas fails when one of the requested schemas does not exist.
// loadSQL joins on pg_namespace, so an unknown name would otherwise yield a
// silently empty model (and an empty fingerprint set) instead of telling the
// user about the typo. Names are compared exactly; the output is hex-encoded
// so a name containing a newline or spaces is not mangled.
func checkSchemas(c pgtool.Conn, arr string, vars map[string]string, schemas []string) error {
	if len(schemas) == 0 {
		return nil
	}
	out, err := c.QueryVars("SELECT encode(convert_to(n.nspname, 'UTF8'), 'hex') FROM pg_namespace n WHERE n.nspname = ANY("+arr+")", vars)
	if err != nil {
		return fmt.Errorf("checking schemas: %w", err)
	}
	have := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		raw, err := hex.DecodeString(line)
		if err != nil {
			return fmt.Errorf("checking schemas: undecodable schema name %q", line)
		}
		have[string(raw)] = true
	}
	var missing []string
	for _, s := range schemas {
		if !have[s] {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("schema(s) not found in the database: %q", missing)
	}
	return nil
}

// Load reads the model for the given schemas from a live server.
func Load(c pgtool.Conn, schemas []string) (*Schema, error) {
	arr, vars, err := textArray(schemas)
	if err != nil {
		return nil, err
	}
	if err := checkSchemas(c, arr, vars, schemas); err != nil {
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
		key := FingerprintKey(t.Schema, t.Name)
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

// SchemaEnumNames returns the fingerprint keys of every enum type present
// in the given schemas, reachable or not: one row per pg_type entry with
// typtype 'e' (an enum with no labels has no pg_enum row, so pg_type, not
// pg_enum, is the enumeration), excluding types owned by an extension
// (deptype 'e', which the "*" schema resolution and Load's function list
// already treat as not user objects). Load only reaches types used by a
// relation or function signature, so an orphan enum — created in a
// requested schema but used by nothing — never appears in a Schema;
// verify uses this listing to report such enums as not in schema.lock.
// Names travel hex-encoded, like resolveSQL, so a name containing a
// newline or significant spaces survives psql's line output.
func SchemaEnumNames(c pgtool.Conn, schemas []string) (map[string]bool, error) {
	arr, vars, err := textArray(schemas)
	if err != nil {
		return nil, err
	}
	out, err := c.QueryVars(`
SELECT encode(convert_to(n.nspname, 'UTF8'), 'hex') || '|' || encode(convert_to(t.typname, 'UTF8'), 'hex')
FROM pg_type t
JOIN pg_namespace n ON n.oid = t.typnamespace
WHERE t.typtype = 'e' AND n.nspname = ANY(`+arr+`)
  AND NOT EXISTS (SELECT 1 FROM pg_depend d
                  WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e')`, vars)
	if err != nil {
		return nil, fmt.Errorf("listing schema enums: %w", err)
	}
	return parseEnumNames(out)
}

func parseEnumNames(out []byte) (map[string]bool, error) {
	names := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		schemaHex, nameHex, ok := strings.Cut(line, "|")
		if !ok {
			return nil, fmt.Errorf("listing schema enums: undecodable row %q", line)
		}
		schema, err := hex.DecodeString(schemaHex)
		if err != nil {
			return nil, fmt.Errorf("listing schema enums: undecodable schema name %q", line)
		}
		name, err := hex.DecodeString(nameHex)
		if err != nil {
			return nil, fmt.Errorf("listing schema enums: undecodable enum name %q", line)
		}
		names[FingerprintKey(string(schema), string(name))] = true
	}
	return names, nil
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
