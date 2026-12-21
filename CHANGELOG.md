# Changelog

Entries list user-visible changes. A **Breaking** line is a change that can make
code that compiled, or produced a value, before behave differently.

## v1.12.1 - 2026-12-21

### Fixed

- **Core query builder (`qlx`)**:
  - `DescribeSQL`: fixed panic on empty tagged comment headers (`/* qlx: */ SELECT 1`).
  - `JSONParse`: unconditionally gated with PostgreSQL 17 (`Requires PostgreSQL 17.`).
  - `JSON_ARRAY` subquery now validates single-column output; `JSONObjectBuilder.Filter` and `JSONArrayBuilder.Filter` ignore invalid predicates; nested `JSON_OBJECTAGG`/`JSON_ARRAYAGG` and nested aggregates are rejected with `ErrShape`.
  - `inline.go` / `sqljson.go`: handled infinite `qt.LocalTime` values via `IsInfinite()`, rendered empty `json.RawMessage`/`qt.RawJSON` as `'null'`, and formatted `float32` literals with 32-bit precision.
  - `JSONExpr.Path`/`PathText`: normalized nil/empty key slices to non-nil `[]string{}`.
  - `Pretty`: ordered `ON CONFLICT` before `ON` clause keyword matching.
- **Execution & observability (`pgxexec`, `otelqlx`)**:
  - `pgxexec`: matched `qt.Null[T]` element types in `tryWrapIntervalEncode`/`unwrapQTValue` to avoid poisoning pgx's encode plan cache.
  - `pgxexec`: wrapped `observed.Query` rows so observers run once on `Close()` with `rows.Err()` and full streaming duration.
  - `pgxexec`: skipped `nil` tracers and callbacks in `Tracers.TraceQuery`; cloned `channels` and guarded `UNLISTEN *` in `ListenChan`; refused binary SQL `NULL` into non-nullable scalar destinations in `refusedScan.Scan`.
- **Value types & JSON (`qt`, `qjson`, `qjson/validator`, `internal/pgtext`)**:
  - `qt`: handled `qt.Char` in `Null[T].Value()` as empty/single-byte string; rejected trailing commas in `qt.Hstore.Scan`.
  - `internal/pgtext`: formatted BC `time.Time` values with `" BC"` suffix and handled `qt.Char` without adding `driver.Valuer`.
  - `qjson`: initialized unexported embedded struct pointers in `errorField`; documented `provided` behavior inside `dive` slice/map containers on `Opt[Null[T]]` in `qjson/validator`.
- **Codegen, `pgcat` & internal tooling**:
  - `internal/pgcat`: double-quoted extension names in `CREATE EXTENSION IF NOT EXISTS` (fixes `uuid-ossp`), added operand type imports to `taken` to avoid parameter shadowing, and checked `Columns`/`Cols` collisions on rename.
  - `internal/codegen`: recorded assignment expression qualifiers in `emitInsert`.
  - `internal/miniyaml`: opened double-quoted scalar state in `stripComment` only at token boundaries.
  - `internal/pgtool`: escaped single quotes in ephemeral socket path for `pg_ctl -o`.
- **`qlxvet` static analyzer (`analyzer`)**:
  - Fixed SSA variadic arg tracking (`callArgClauses`), struct-field/whole-struct copy literal tracking (`evalFieldLoad`), and added intra-package bottom-up summaries for unexported helpers returning `Q` / `(Q, error)`.
  - Added `qlx.Resolve` to `V004` and SSA sinks; handled stacked comment-only `//qlx:ignore` lines without overwriting.
  - Added `SuggestedFix` for `V015` (missing `Analyze`), `V038` (missing `.InlineArgs()`), and `V040` (closest enum value via edit distance).
  - Caught `Param` in struct fields in `checkNoParamInside`/`checkPrepare`; removed dead `ShapeCache` and `GroupByAll` references; added table parity tests (`TestEnumAndOptionTablesMatchQLX`) and expanded fuzz modes.
- **Documentation**:
  - Updated `llms-full.txt` (fingerprint format `v6`, `JSONParse` PG 17 gate, aggregate nesting, `qjson/validator` `dive,provided` note, `qlxvet` `V004`/`Resolve`/`SuggestedFixes`/stacked ignores/SSA flow), `README.md`, and `site/*` for `v1.12.1`.

## v1.12.0 - 2026-12-15

### Added

- **`qlxvet` static analyzer (`analyzer`, V034–V040 & SSA flow)**:
  - Added rules `V034`–`V040` covering unused `//qlx:ignore` directives (`-unused-ignore`), `MERGE` action & pseudo-column guards (`Old`/`New`/`Excluded`), CTE lifecycle and recursion checks (`With`, duplicates, forward references, DML CTE `RETURNING` / attachment, anchor/recursive invariants), duplicate table/alias names in scope, `COPY` / `Batch.Queue` rules (`CopyQueryOut` parameter inlining, `WithFreeze`/`WithForceQuote`/`WithRejectLimit`), `qlx.Param` / `Bind` / `Declare` / `Prepare` hygiene, and compile-time constant/nil checks (typed enum validation, numeric bounds, disallowed zero literals, hashable `Cache.Render` keys, non-null keyset pagination columns).
  - Added intra-procedural SSA control-flow analysis (`golang.org/x/tools/go/analysis/passes/buildssa`) tracking builders across variables, conditional branches, loops, `*ssa.Alloc` program-order stores, generic sinks (`Client.Page[R]`, `Tx.Page[R]`, `pgxexec.One[R]`, `Tagged`, `Register`), and `ConflictV028`.
  - Added cross-package analyzer facts (`SelectFact`, `QueryFact`, `ColsFact`, `ItemFact`, clause masks including `ClAgg`/`ClWindow`) enabling cross-package checking for `V002`, `V012`, `V013`, `V018`, `V028`, and `V032` (including `qpage.Window.Apply` and local variable forwarding).
  - Added analyzer flags `-checks` (allow/deny rule filters) and `-audit` (diagnostic summary & ignore reporting).
- **PostgreSQL version gates (`qlx`)**:
  - Annotated `WithForceArray` (PostgreSQL 19) and `JSONSerializeBytea` (PostgreSQL 17) docs/gates for `qlxvet` `V009`.

### Fixed

- **`qlxvet` precision & false-positive/negative hardening**:
  - Honored closing-line `//qlx:ignore` on multi-line builder chains (`V034`), inner `.With(...)` shadowing (`V036`), case-sensitive quoted scope aliases / overwritten `.From` / reassigned table variables (`V037`), dynamic `WithOnError` / overwritten `CopyFromStdin.Where` / standalone parameterized `CopyQueryOut` / copied `Stmt` in `Batch.Queue` (`V038`), `Param` copy origin in `Bind`/`Declare` (`V039`), and extra nil checks (`V040`: `Resolve`, `NewCTE`, `CopyQueryOut`, `KeyAsc`/`KeyDesc`).
  - Prevented false-positive `V002` on concrete mutable builders inside composite literals and false-positive `V028` when conditional `Distinct` branches do not meet `ForUpdate` on a path.

## v1.11.0 - 2026-12-14

### Added

- **`CopyOut` streaming execution (`pgxexec`)**:
  - Added `CopyOut(ctx, db, dialect, st, w)` plus `(*Client).CopyOut(ctx, st, w)` and `(*Tx).CopyOut(ctx, st, w)` for `qlx.CopyOut` statements (`q.CopyTableOut` / `q.CopyQueryOut`), streaming `COPY ... TO STDOUT` output into an `io.Writer` across `*pgxpool.Pool`, `*pgxpool.Conn`, `pgx.Tx`, `*pgx.Conn`, `*pgconn.PgConn`, `CopyToer`, `Traced`, and `Observed`.
- **Numeric aggregates (`qlx`)**:
  - Added `SumNumeric[T NumericT]` and `AvgNumeric[T NumericT]` accepting `qt.Numeric` and `qt.Null[qt.Numeric]` operands, tracked by `qlxvet` `V007`.
- **Extension codecs & `qt` `Scan`/`Value` (`qt`, `pgxexec`)**:
  - Added `sql.Scanner` and `driver.Valuer` implementations (rejecting SQL `NULL` on non-nullable value types) for `qt.SparseVector`, `qt.Geometry`, `qt.Geography`, `qt.LTree`, `qt.LQuery`, and `qt.LTxtQuery`.
  - Added binary+text wire codecs in `pgxexec` for `halfvec`, `sparsevec`, `ltree`, `lquery`, and `ltxtquery` (including arrays), auto-registered by `pgxexec.Connect` / `pgxexec.LoadTypes` and exposed via `pgxexec.RegisterHalfVectorType`, `pgxexec.RegisterSparseVectorType`, and `pgxexec.RegisterLTreeType` for raw `pgtype.Map` configurations.

### Fixed

- **`qlxvet` static analyzer**:
  - Eliminated `V006` false positives when correlated subqueries (`Exists`, `Lateral`, `Scalar`, `InSelect`, `NotInSelect`, `AnySelect`, `AllSelect`) are assigned to Go variables or appended into predicate slices (`wheres = append(...)`), while keeping strict outer-scope checking for inline correlated subqueries.
- **Documentation**:
  - Updated `README.md`, `pgxexec/README.md`, `llms-full.txt`, and `site/*` for `v1.11.0`.

## v1.10.0 - 2026-12-14

### Added

- **Join syntax (`SelectQuery` / `JoinBuilder`)**:
  - `Using(cols ...string)` on `Join` / `LeftJoin` / `RightJoin` / `FullJoin` (`JOIN ... USING (...)`) and `NaturalJoin` / `NaturalLeftJoin` / `NaturalRightJoin` / `NaturalFullJoin`, including `Pretty` clause formatting, `internal/sql2go` merged-column resolution, and `qlxvet` `V012`/`V013` validation.
- **Multi-dimensional Go slice arrays (`pgxexec`)**:
  - Full encoding and decoding support for 2-D and higher Go slices (`[][]T`, `[][][]T`, `[][]Enum`, `[][]qt.Null[T]`, `[][][]byte`) across binary, extended, and `pgxexec.Simple` protocols (validates rectangular shapes across all inner branches, treats `[]byte` as a scalar element, rejects empty inner slices and ragged shapes client-side, and enforces lower bound 1).
- **`q.Execute` / `pgxexec` / `pgvector`**:
  - Bound `q.Execute` statements (`Execute` / `ExecuteInline`) automatically switch to simple protocol when needed across `Client`, `Tx.Exec`, and batches.
  - Added binary `pgxexec` `vectorCodec` and improved `qt.Vector` text parser parity.
- **`pgcat` & `qt`**:
  - Regenerated catalog wrappers, version-gate ledgers, and docs across `pgcat` packages and extensions (`pgcat/ext/hstore`, `pgcat/geo`, `pgcat/ranges`, `pgcat/sys`, `pgcat/datetime`, `pgcat/jsonb`), filtered cast functions in `hstore` generation, and added `qt.Null[qt.Oid8]` coverage.

### Fixed

- **Core query builder & immutability**:
  - `Param.Bind` snapshots mutable arguments with `cloneArg`, and `TableRef` clones `Required` and `PK` slices at builder/column capture (`tableRef`, `Only`, `TableSample`, `New*Col`), preventing post-build caller aliasing and concurrent data races.
  - Fixed static `NULL` `EqX`/`NeX` checks, non-nil empty array operators, subquery arity validation, and inline literal quoting (`ExecuteInline` / `sqlLiteral`).
- **`pgxexec`, `qjson` & `otelqlx`**:
  - Fixed `Tx.Exec` simple-protocol handling, `otelsql`/zero-cache guards, and `qlx` runtime edge cases surfaced by audit waves 2–5.
- **`qlxvet` static analyzer**:
  - Eliminated false positives for `V016` (table parameters of the same generated type), `V020` (distinct Go `NamedWindow` variables naming the same PostgreSQL window), `V012`/`V002` (builder variables extended conditionally inside branches), and `V008` (reassigned `RowValues` consumed exclusively in `SetPatch`).
  - Added `V026` foreign-target validation for `SetPatch` and `V012`/`V013` checks on `JoinBuilder.Using`.
- **Documentation & ledgers**:
  - Updated `llms-full.txt`, `README.md`, `docs/limits.md`, `docs/decisions.md`, `docs/sql-to-go.md`, `site/*`, `scripts/triage_grammar.py`, and `ledgers/grammar_map.json`.

## v1.9.1 - 2026-12-13

### Fixed

- **Core query builder & shape cache**:
  - `Cache.Render`: detects unhashable dynamic values inside comparable containers (such as `struct{any}` holding a slice) and returns `ErrShape` instead of panicking; zero-value `Cache` and `ShapeCache` initialize lazily without nil-map panics.
  - `Execute`: defensively clones mutable `args` slices; `Explain` rejects zero `ExplainOption{}` and `Direction` rejects empty `Direction{}`.
  - `sqljson`: `DefaultOnEmpty` / `DefaultOnError` clone mutable defaults; `renderPassing` rejects duplicate `PASSING` variable names; `sqlLiteral` refuses pre-year-1 `time.Time` values.
  - `AggExpr.Eq` / `Ne` render `IS NULL` / `IS NOT NULL` for nil operands; `CountAll().Distinct()` / `.OrderBy()` return `ErrShape` instead of dropping modifiers; `Keyset.After` rejects NULL keys with `ErrShape`; `TableFunc.As` clears prior errors on retry; `NewSorts` rejects typed-nil `Orderable`; `planadvice` validates `JoinMethod` and rejects empty `AdviceItem{}`; `DescribeSQL` skips trailing SQL comments after a `Tagged` prefix so nested operations stay reported.
- **`pgcat` & CLI (`qlx`, `pgcat`)**:
  - `pgcat/sys`: removed the erroneous PostgreSQL 19 gate on `BinaryUpgradeSetNextAttributeVersions` (`binary_upgrade_set_next_attribute_versions`), which exists in PostgreSQL 18.
  - `cmd/pgcat gen`: removes stale generated `.go` files under its target scope while keeping `ext/` and `*pgcat_test.go`.
  - `qlx rows`: honours Go build constraints, skips blank `_` fields, and treats `...` as recursive only for `"..."`, `"/..."`, or suffix `"/..."` paths.
- **`qlxvet` static analyzer**:
  - Extended `V028` (`OrderBy` and set-op row locks), `V019` (`SetPatch`, `Chunks`, `PartitionBy`, `WindowSpec.OrderBy`), `V013` (cross-duplicates between `Set` and `SetPatch(RowValues(...))`), `V001` (`pgcat/*` wrappers and generated `As`), `V006`/`V007`/`V026` (single-assignment column variables), `V033` (`qpage.Sorts` without `Sort`), discarded builders in `defer`/`go`/`_ =`, and `-audit` duplicate reporting.
- **`qt`, `pgxexec`, `qjson`, `qjson/validator`, `qpage`, `qtest`, `otelqlx`**:
  - `pgxexec`: `Traced` and `Observed` only advertise `BatchSender` when the wrapped executor implements it; binary `COPY` encoding handles infinite `timestamptz`/`date` and `qt.Numeric` values (`"1e20"`, `NaN`, `±Infinity`).
  - `qt`: `Interval` scanning handles `math.MinInt64` microseconds and full PostgreSQL unit forms emitted by `Value()`; `Vector.Scan` and `Hstore.Scan` leave receivers untouched on error.
  - `qjson` / `qjson/validator`: guards cyclic `JSONInner` unwrapping against stack overflow; synchronizes `Validator.SetMessageFunc` and `Validate` against data races.
  - `qpage`, `qtest`, `otelqlx`: `qpage.Sorts` rejects custom float keys unable to round-trip cursor values cleanly; `qtest.LoadKnown` panics on malformed JSON instead of swallowing it as an empty map; `otelqlx.New` ignores `nil` options safely.
- **Internal tooling**: fixes across `internal/embedalloc`, `internal/miniyaml`, `internal/regress`, `internal/pgtext`, `internal/grammar`, `internal/pgcat`, `internal/catalog`, and `internal/packs`.

## v1.9.0 - 2026-12-13

### Breaking

- **User-function wrappers are nullable even when `STRICT`** (`qlx gen`):
  STRICT promises only NULL-in ⇒ NULL-out, so a strict function can still
  return NULL for non-NULL input. Generated scalar wrappers now return
  `qlx.Expr[qt.Null[T]]` whenever the return type can be wrapped, instead of
  claiming a non-NULL result that fails at scan time on the first NULL.
  Regenerate with `qlx gen` and adjust call sites.
- **`sql2go` refuses what it used to mistranslate**: mismatched
  operand types for `||`, `+`/`-` and assignments are now reported as
  unsupported instead of emitting code that does not compile. Locking
  clauses (`FOR UPDATE OF schema.table`) now match on schema as well as
  name. It also converts `ONLY` table references and element/slice
  subscript assignments (`SET arr[1] = …`) instead of refusing them.
- **ID text forms change for a relation whose schema or name contains a
  dot**: the ID space string is now an injective relation key instead of
  `schema.table`, so `"a.b"."c"` and `"a"."b.c"` no longer share one
  space (and one table's id text was accepted as the other's). Ordinary
  names are unchanged; re-issue ids/links of such tables.
- **Schema fingerprints now cover the whole type graph (`schema.lock`
  fingerprint format v6)**: a column's fingerprint follows its type
  through domains, arrays, ranges/multiranges and composite fields, and
  hashes every reachable type's schema-qualified name, kind, enum labels
  (in enumsortorder) and a domain's NOT NULL and CHECK state, so
  `ALTER TYPE ... ADD VALUE`, a domain recreated over another base type
  or a domain gaining NOT NULL no longer pass `qlx verify` silently;
  verify also compares the labels of enums reachable only from function
  signatures and reports tables/enums present only in the database.
  Column collations, the base-column facts a view's type is inferred
  from, `ON DELETE SET NULL (col)` column lists and PERIOD constraints,
  a composite type's field attributes (name, field type, typmod,
  collation) and a range/multirange type's subtype collation,
  canonical function and subtype opclass/diff function, and a
  constraint index's `INCLUDE` columns are hashed too, and `verify`
  also reports enums that exist in the database but not in the lock,
  including enums no table or function uses, and compares user
  functions' identities and signature facts (types resolved by name,
  never OID; bodies are not stored and not compared). Check constraints contribute their name, columns and
  validated state (their expressions stay unhashed: deparsed text is
  search_path-sensitive). The current format is v6: `gen`/`check`/
  `verify`/`doctor` refuse any older lock (v1–v5) and any newer one with
  an explicit message, so regenerate the lock once with `qlx gen`.
  A generated field for a column named `only` is now
  `OnlyCol` (it previously shadowed `TableRef.Only()`).
- **Twelve `pgcat` wrappers now return `qlx.Expr[qt.Null[T]]`**:
  `PgGetPartkeydef`, `PgGetRuledefOid`, `PgGetRuledefOidBool`,
  `PgGetFunctionSqlbody`, `PgGetStatisticsobjdef`,
  `PgCurrentXactIdIfAssigned`, `PgXactCommitTimestamp`,
  `PgReadFileTextBool`, `PgReadFileTextInt8Int8Bool`,
  `PgReadBinaryFileTextBool`, `PgReadBinaryFileTextInt8Int8Bool` and
  `CurrentSettingTextBool`. They are STRICT, but still return NULL for
  non-NULL input (an object that no longer exists, no transaction id
  assigned, `missing_ok`, an unknown setting), so the non-null result type
  failed at scan time on the first NULL. Adjust call sites.
- **`pg.JsonbStripNulls` / `pg.JsonbStripNullsN` take two arguments and
  require PostgreSQL 18**: they now wrap `jsonb_strip_nulls(jsonb, bool)`
  (`strip_in_arrays`); the one-argument form was removed in 18. On an older
  target the statement is refused with `ErrUnsupportedByServer`.
- **`pgxexec.BatchAll` / `BatchOne` share the scan plan of `All` / `One`**:
  an ambiguous mapping (two embedded fields for one column) is now an error
  instead of a silently chosen field, and the column-name and missing-field
  rules are the same as `All` / `One`. Positional results keep
  `BatchAllScan` / `BatchOneScan`.
- **`pgxexec.CopyIn` refuses a non-NULL value of a type that has only a
  text codec** (`money`, `timetz`, an extension type registered by
  `LoadTypes`, ...): binary COPY cannot carry its text form, and writing
  text bytes as binary stored a wrong value (a NULL still copies). Use a
  type pgx has a binary codec for, or copy through text.
- **`qpage` refuses a sort key type that does not survive the cursor
  round-trip**: `Sorts` now panics at declaration for a key type whose
  JSON cursor form cannot carry it faithfully — a struct with an
  unexported non-embedded field or an exported field (or embed) tagged
  `json:"-"`, an interface or func key, a map whose key is neither a
  string, an integer, nor a `*key` implementing
  `encoding.TextUnmarshaler`, or a type with only one usable half of a
  Marshal/Unmarshal pair (`MarshalJSON` or `MarshalText` alone, an
  `UnmarshalJSON`/`UnmarshalText` with no usable marshal, a
  value-receiver unmarshal, or a JSON half facing a text half) — instead
  of accepting it and paging from a zeroed field or a form the other
  half cannot read back. Integer and text-unmarshaler map keys, and an
  anonymous unexported struct embed whose exported fields
  `encoding/json` flattens, remain accepted.
- **`qjson` strict decoding looks inside wrappers wherever they hide**:
  an unknown key inside a `qt` wrapper under a non-string map key,
  behind a pointer-receiver wrapper, or under an anonymous field is now
  `unknown_field` under its nested path. Previously
  `DisallowUnknownFields` stopped at a type's own `UnmarshalJSON`, so
  such a key (a `theme_typo` inside `settings`, say) was silently
  accepted; bodies carrying one now error. Use a free-form type
  (`any`, `map[string]any`, `json.RawMessage`) where arbitrary keys are
  intended.

### Added

- `ONLY` on a table reference: `Users.Only()` renders
  `ONLY "public"."users"` in SELECT's FROM/JOIN, UPDATE, DELETE, MERGE and
  LOCK TABLE. INSERT, COPY and the utility commands whose grammar has no
  ONLY refuse it with `ErrShape` instead of dropping it.
- Subscripted assignments: `Users.Tags.At(1).To(v)` sets one element and
  `Users.Tags.Slice(1, 2).To(vs)` a slice of an array column, in UPDATE,
  ON CONFLICT DO UPDATE and MERGE UPDATE. INSERT rows refuse them
  (PostgreSQL has no subscript in an INSERT column list).
- Follow-ups on the above: `sql2go` refuses a subscript on a non-array
  column (`bytea` is `[]byte` but not an array), `qlxvet` reports a
  subscript assignment in an INSERT row (V013), and a nil slice assigned
  to a slice (with `To` or a set `ToIf`) is refused: SQL NULL is a no-op
  there.
- Subscript reads: `Users.Tags.At(1)` (directly, or `.Expr()` for
  comparisons) reads one element as `Expr[qt.Null[E]]` — NULL when the
  array is NULL or the subscript is out of range — in SELECT, WHERE,
  RETURNING and as an operand; `Users.Tags.Slice(1, 2).Expr()` reads a
  slice as an array value. `sql2go` converts subscript reads on array
  columns; composite field access stays refused.

### Fixed

- `NewWindow("w2", w.Spec())` renders `WINDOW "w2" AS (w)` instead of
  `AS ()`; adding `PARTITION BY` to a referencing window is refused, an
  `EXCLUDE` without a frame clause is refused instead of dropped, and a
  WINDOW definition may only reference windows defined before it.
  Lock modifiers called before the locking clause (`Of`, `NoWait`,
  `SkipLocked` before `ForUpdate`, ...) are kept instead of dropped;
  a lock modifier with no locking clause is now an explicit error.
- The grouping check now sees columns of the enclosing query that are
  used inside a subquery: selecting an ungrouped outer column through a
  scalar subquery is refused as PostgreSQL refuses it, while a column
  inside the subquery's own aggregate stays exempt.
- `DISTINCT ON` accepts a window function, as PostgreSQL 18 does
  (`SELECT DISTINCT ON (row_number() OVER ()) ...`); it was refused as a
  window context. A row lock with a window function is still refused
  (V028).
- `Repack(nil, nil, "")` renders a bare `REPACK` (the table is optional;
  only `USING INDEX` requires one, and that without a table is refused).
- A custom operator's compound operand is parenthesized
  (`a OPERATOR(s) (b || c)`): `OPERATOR()` keeps the named operator's
  precedence, so without them the server grouped `5 - (10 - 1)` as
  `(5 - 10) - 1`.
- `InsertQuery.Columns` with `Row`, `Values` or `DefaultValues` is refused
  (`ErrShape`): it names the target list of `INSERT ... SELECT` only, and
  was silently ignored otherwise.
- Inlining a nil `[]byte` as a literal writes `NULL` (as binding it does),
  not the empty `bytea`; a non-nil empty slice stays `decode('', 'hex')`.
- An inlined `time.Time` whose zone offset has seconds keeps them
  (`'...T03:04:05+00:09:21'`): RFC3339Nano prints `±hh:mm`, which moved the
  instant (or the wall clock of a timestamp column) by the dropped seconds.
- `qt.JSONB.Scan` installs a fresh slice instead of reusing the buffer,
  so scanning into a copied JSONB value no longer overwrites the
  original's bytes.
- `sql2go`: in `ON CONFLICT DO UPDATE`, an unqualified column name
  resolves to the target row, not to `EXCLUDED`.
- `qpage` refuses to seal a cursor longer than the limit `openCursor`
  enforces, instead of issuing a cursor the next request must reject.
- Fingerprint keys are injective for quoted names containing a dot
  (length-prefixed form; ordinary `schema.table` keys unchanged).
- `catalog.Load` (so `qlx gen`/`verify`/`prepare`) fails when a requested
  schema does not exist, naming the missing ones, instead of building an
  empty model from a typo; `schemas: ["*"]` is resolved before it, as
  before. A `PRIMARY KEY ... INCLUDE` lists only the key columns in
  `Table.PrimaryKey` (the INCLUDE columns are not part of the key).
- Relation identity in generated code is keyed by the same injective
  encoding as the fingerprint keys, not by `schema.table`: ID spaces,
  foreign-key targets, view facts and `qlx verify` can no longer confuse
  `"a.b"."c"` with `"a"."b.c"`. A dotted `exclude`, `json_types` or
  `not_null` entry whose qualified and bare readings together match more
  than one relation is refused instead of silently applied to both.
- A column named `table_ref` and a table named `spec` no longer generate
  uncompilable code, and a `pgcat` wrapper renames a PostgreSQL argument
  that would shadow `qlx`, `qt` or a package its generated body imports.
- `pgcat` records version-presence holes as one entry per contiguous run
  instead of a single range covering versions that lack the entry; it
  adopts an OUT shape only for the versions an entry exists in (a form
  bounded away from the fresh server keeps no columns it never had), its
  `Diff` lists every attribute a wrapper reads (kind, result, volatility,
  strictness, set, schema, variadic, OUT modes, argument names), `shapeKey`
  is length-prefixed (no two name lists can collide across a field
  boundary), the facade re-exports an overload that still exists in the
  newest catalog, extension schema names are kept raw (and quoted once by
  the generator), and merging ledgers of two different extensions records
  an error that `Marshal` refuses to write.
- `qlxvet`: JSON columns scan into string/`[]byte`/`json.RawMessage`/
  `time.Time` without a finding; Go type aliases are unfolded for
  nullability and class checks; `DISTINCT ON` is compared positionally;
  `FILTER` and `WINDOW` no longer exempt ungrouped aggregates (V007);
  copied named windows and copied/parameter tables no longer draw false
  V020/V006/V026 findings; `AnySelect`/`AllSelect`/`InSelect` subquery
  widths are checked; `Checkpoint(opts...)` spreads stay silent; chains
  in parentheses count as handed on; every exported name of a multi-name
  `qt.Opt[qt.Null[T]]` field is checked (V031); `Register("")` is
  reported (V003); `One[any]` over several columns is reported, and
  text/`bytea` columns scan into `qt.JSONB` without a finding. An empty
  `Tiebreak()` does not count as a tiebreak (V033), `RowValues` rows passed
  to `Values` are checked against the INSERT target for required columns
  (V008) and no longer guess a table, MERGE and every INSERT clause except
  `FromQuery` are checked in the target table's scope, and conflict
  targets/assignments follow `RowValues` inside `Values`.
- `planadvice.On` takes a typed-nil table without dereferencing it.
- `qt.Range.Value` and `qt.Multirange.Value` refuse the states
  `MarshalJSON` already refuses (an inclusive bound on an unbounded side,
  bounds on a NULL or empty range) instead of dropping them;
  `qlx.Pretty` keeps dollar-quoted strings (including non-ASCII tags),
  lower-case `e'…'` strings and line/block comments verbatim, and reads a
  plain `'...'` string under both settings of
  `standard_conforming_strings` (trusting the one complete reading, or
  protecting what either reading protects when both are incomplete) so it
  never splits a literal.
- Tooling: `regress` statement splitting honours `E'…'` escapes and
  treats the data of `COPY ... FROM stdin` as data up to a line holding
  only `\.` (a semicolon there does not split; `COPY ... TO stdout`,
  `FROM PROGRAM` and `FROM 'file'` open no block, and a `FROM STDIN` inside
  a string, comment, dollar quote or parenthesised query is not the
  COPY's), `miniyaml` accepts trailing commas and the `...` end marker,
  rejects empty inline elements (`[,]`, `[1,,2]`) instead of producing
  empty strings, and parses nested block sequences (`- - a`),
  `gover.Directive` handles devel toolchains, `qlx rows -dir DIR/...`
  walks an explicitly named root even when it is called `testdata`,
  `vendor` or starts with a dot (only its subdirectories are skipped), and
  unknown `qlx` subcommands are diagnosed before any config is loaded.
- Bulletproofing scan (renderer, sql2go, `qlxvet`, codegen, `qt`/`pgxexec`,
  `qpage`/`qjson`/`qext`): the `ShapeCache` hash no longer collides a
  7-byte tail with an 8-byte chunk ending in `0x07`; `EXCLUDED` renders
  only inside `ON CONFLICT DO UPDATE`; aggregates (including via
  `FuncCall`/`Named` and `JSON_*AGG`) are refused in `WHERE`/`GROUP BY`/
  `ON`/`SET`/`VALUES`/`RETURNING`/`FILTER`, windows inside aggregate
  arguments and `OVER` specs; `INSERT … VALUES` values no
  longer see the target table's scope; the grouping check sees derived
  references; `Eq`/`Ne`/`In` treat typed-nil slices/maps as `IS NULL`;
  `CopyIn.Target()` refuses `ONLY` like the `COPY` rendering.
- `sql2go` no longer emits uncompilable code: no family-method chaining
  on bare `Expr`/`AggExpr` values (aggregates stay usable in a head
  `HAVING` comparison), `NOT` of a `NOT NULL` boolean is `Eq(true)` not
  `IsTrue()` (outer-join NULLs preserved), schema-qualified function and
  operator names are refused instead of truncated, `ON CONFLICT`
  `collation`/`opclass` targets are refused instead of dropped,
  `COALESCE` fallback types are checked, emitted types are qualified
  with their imports registered, `--5` is normalized and unparsable
  output is an error, and degenerate boolean trees are refused.
  Searched `CASE` and `CAST` to built-in types now also convert (simple
  `CASE`, type modifiers and user types remain refused), and a type
  qualifier whose import path is unknown is refused instead of guessed.
  A column resolved in an outer scope but captured by an inner same-named
  alias is refused (alias the inner table differently), `DISTINCT` with
  `OFFSET` inside `EXISTS` is refused when a literal select item was
  replaced there (the select list is not irrelevant there), and `uuid`
  maps to the standard library's import, as codegen emits it. `CASE`
  result types and branches go through the same type emission as every
  other operand (imports and package prefix included), a `NULL` branch
  is wrapped as a typed operand, and a subscript read on `EXCLUDED` —
  which has no `At`/`Slice` form — is refused instead of emitted.
- `qlxvet`: builder chains rooted in a helper or a single-assignment
  variable get the same scope/shape checks as literal chains;
  aggregates are detected by type (`AggCall`, `GroupingFn`, pgcat
  wrappers, `WithinGroup`), so V007/V028 no longer miss them; table
  resolution follows copies, `Only()` variables and `TableSample()`;
  the renderer's `ONLY` refusals are reported (V013); spreads stay
  silent; outer-join nullability survives variable extension (V018);
  `Values(RowValues…)` rows are cross-checked; a repeated `From` keeps
  only the last one, as the renderer does. `ToIf` assignments no longer
  count toward duplicate/subscript findings, since the renderer drops
  them when the option is unset.
- Codegen no longer silently emits uncompilable or misnamed packages:
  function parameters cannot shadow a package qualifier used in the
  generated body, colliding import package names are refused at
  generation, `RETURNS void/record/trigger` functions are skipped instead
  of wrapped as `string`, names with newlines are sanitized in comments
  (with the offending file named in parse errors), `Names()` refuses
  exactly what `Generate` refuses for foreign-key method collisions,
  ambiguous dotted `overrides` keys are refused, a dotted `exclude` or
  column entry is ambiguous only when its qualified and bare readings
  together name more than one relation (a bare name matching several
  schemas alone is the documented meaning), duplicate schema names are
  deduplicated (`["public", "public"]` generates like `["public"]`),
  `json_types` entries are validated (a typo, an excluded table, a
  non-JSON column and an array of json are refused instead of silently
  leaving the column as `RawMessage`), and a function or row type renamed
  because another object holds its name is reported as a warning that
  says the name moves again if that object goes away. Foreign-key cycles
  are anchored on the smallest relation owning an ID space (the same
  table gets the same ID type whichever one is visited first), and a
  chain deeper than 64 relations is an error instead of a fresh ID space
  per end. `pgcat` merging splits entries whose
  return/kind/strictness/volatility/schema differ across versions,
  wrapper names are assigned jointly for functions and operators,
  and parameters can no longer shadow `append`.
- `qt`/`pgxexec`: an explicit JSON `null` in `Opt[Range]`/`Opt[Multirange]`
  decodes as set-to-NULL, not unset; range states with no text form are
  rejected in binary and OID-text encoding too, not only in the simple
  protocol; named slice types get the anti-flattening guard (2-D and
  non-1 lower-bound arrays are no longer silently flattened), a
  multi-dimensional `[][]T` destination keeps its shape but refuses a
  lower bound other than 1 instead of resetting it, and a slice element
  that is really one value (`[]byte`, `net.IP`, `qt.Multirange`,
  `qt.Vector`) is one array element, not a dimension, so
  `[]qt.Multirange[T]` is a one-dimensional array (written as an array
  literal in the simple protocol too); multi-dimensional array encoding
  is no longer poisoned by the literal fallback; `Null[Range]`/
  `Null[Multirange]` can be scanned; an exact `[]byte` destination for an
  array column is refused instead of receiving the array literal (text)
  or the elements' bytes (binary) -- `bytea` and text are not arrays and
  keep working, for named byte slices and positional (`ScanTargets`)
  destinations too, and `VerifyRow` checks it too; `VerifyRow` propagates
  catalog load failures instead of answering beside the question; the
  scan plan cache is bounded; `TimeOfDay`/`TimeTZ` refuse out-of-domain
  values at bind time, `QLXArg` sending the unclamped text instead of a
  clamped valid time; `Date.In` goes through `TimeOfDay.On` (a skipped
  midnight shifts forward, an ambiguous one takes the second occurrence,
  a skipped dateline day resolves like the following midnight), and
  `Date.AddMonths` clamps the day to the target month's last day
  (`2024-01-31 + 1 month` is `2024-02-29`), as PostgreSQL's `+ interval`
  does.
- `qpage` cursors: recursive key types no longer overflow the stack
  during declaration checks, nil map keys are refused when minting,
  `null` bounds and non-canonical float sentinels are refused when
  opening.
- `qjson`: `DecodeInto` turns the reflect panics of `encoding/json` on
  unsettable destinations into the usual `invalid_json` error (a panic
  from the caller's own `UnmarshalJSON` still propagates); in strict
  mode it first allocates nil embedded pointers to unexported struct
  types, so a valid body for such a DTO decodes instead of failing as
  `invalid_json` (an embed inside a decoder-created element still takes
  the `invalid_json` path); `DecodeQuery` flattens pointer embeds.
  `textsearch.Highlight{MaxWords: 1}` and a negative `MaxWords` are
  emitted verbatim and documented as inexprimable (PostgreSQL requires
  a positive `MinWords` below `MaxWords`), so the server refuses them
  instead of the excerpt being silently widened to the default.
- `fixture` (the test mirror of generated code): `fixture_test.go` now
  locks the generated signatures with typed assignments (insert
  constructors, table/row/patch types, constraints, `TierType`, the
  foreign key and the function wrappers) and checks that every
  `TierValues` label is `Valid` and listed once; `fixture.go` itself is
  unchanged and no runtime code changes.
- Additional audit & review hardening (`catalog`, `pgcat`, `codegen`,
  `sql2go`, `qjson`/`qpage`, `pgxexec`, `qlxvet`): `FuncDrift` keys overload
  identity on `ArgTypes` while still hashing `AllArgTypes`+`ArgModes`,
  `Schema.Normalize` sorts injectively, `pgcat` `Op.shapeKey`/`Cast.shapeKey`
  distinguish schemas/signatures without duplicate removals and keep
  positional function identity across PG parameter-name changes while
  reserving Go predeclared identifiers (`string`, `min`, `max`, ...),
  `codegen` catches intra-schema dotted ambiguity / domain cycles / `Names`
  `not_null` checks, `sql2go` handles computed family expressions in
  `IN`/`COALESCE` and nested `qt.Null` literals, `pgxexec` guards typed-nil
  pointers in `CopyIn` and `Null[non-range]` helpers, and `qlxvet` tracks
  parenthesized chains, type aliases, `SetPatch`/`Values`/`Chunks` row uses,
  `DistinctOn` order, and exclusive-branch extensions without false errors.

## v1.8.0 - 2026-12-11

### Breaking

- **Schema fingerprints now cover constraints (`schema.lock` fingerprint format v2)**:
  table fingerprints now include primary keys, unique and foreign-key constraints
  (with delete/match actions), the relation kind (table/view/materialized view),
  and view column updatability, so `qlx verify` and `pgxexec.VerifySchema` catch
  constraint-only changes the old column-only fingerprint missed. Regenerate once
  with `qlx gen` against your database or migrations: locks in the old format
  carry no `fingerprint_version` and are refused by `gen`/`check`/`verify`/`doctor`
  with an explicit upgrade message instead of being silently mis-verified
  (`gen -from-lock` on an old lock is refused for the same reason; already-generated
  binaries are unaffected). Generation also refuses a lock whose fingerprint format
  is newer than the generator.

### Added

- **`qlx.MinN` / `qlx.MaxN`**: `min`/`max` aggregates over an
  `Operand[qt.Null[T]]` (for example a nullable column), returning
  `AggExpr[qt.Null[T]]` instead of the double-wrapped type `Min`/`Max` would infer.

### Changed

- **`qlx gen` is transactional**: the new `schema.lock` is written only after the
  generated package is fully written, and a failed run restores the previous
  package contents and permissions instead of leaving it half-updated.
- **Renderer hardening**: typed-nil and zero-value expressions, operands and
  statements now fail with `ErrShape` at render time instead of panicking, and
  built statements snapshot slice/map/pointer arguments (including `qt.Range`
  bounds, `qt.RawJSON` and `qt.Hstore` contents) at construction, so mutating a
  caller's values afterwards can no longer change a built statement. Re-running
  `qlx gen` output is unaffected.
- **`qt` semantics aligned with PostgreSQL**: `TimeOfDay.On` follows PostgreSQL
  for DST gaps (pushed forward) and repeated hours (second occurrence);
  `timestamptz` parsing accepts zone offsets with seconds; year `0000` is
  rejected; ISO interval fractions round like PostgreSQL's (`AdjustFractMicroseconds`
  ties) while clock fractions keep ties-to-even; `Date.AddMonths` saturates
  instead of wrapping on overflow; `qt.ID` values outside `0 <= n < 2^48` are
  rejected on the render path as well as in `Value`/`Scan`; `Range` JSON no
  longer marshals a state it cannot read back.
- **`qpage`**: non-finite float sort keys (`±Inf`, `NaN`) round-trip through
  cursors; `qt.Opt[T]` columns are rejected as sort keys; nil `SortSet`/`Window`/
  `Option` values return errors instead of panicking. Cursor format for finite
  keys is unchanged.
- **`qjson`**: `MaxBytes(math.MaxInt64)` no longer overflows to an empty-body
  error; bodies that are not valid UTF-8 are rejected as invalid JSON;
  `json:"-,"` names a query field `-`; `application/+json` and
  `application/*+json` content types are rejected.
- **`qlx sql2go`**: integer literals beyond int32, leading-zero literals,
  schema-qualified column and star references, and nullable `min`/`max`
  (now `q.MinN`/`q.MaxN`) convert correctly; `NULL` assignments work for
  nullable slice/map/bytea columns. `qlx.yaml`/`qlx.json` loading is strict at
  every level: unknown or wrong-case keys are rejected wherever they appear,
  as are duplicate JSON keys and trailing data.
- **Code generation**: user-defined types that merely share a built-in's name
  (for example a composite `public.int4`) no longer resolve to the built-in Go
  type; foreign keys whose method name would collide with a field or another
  foreign key now fail generation with an explanation instead of being silently
  dropped; table names that cannot produce importable file names on some
  platforms are handled for every GOOS/GOARCH suffix; schema and table names
  with spaces, dashes or newlines load with correct fingerprints.

## v1.7.1 - 2026-12-11

### Changed

- **Go toolchain (`1.27.5`)**: bumped the minimum Go version directive across `go.mod`, `go.work`, all sub-modules, and documentation from `1.27.4` to `1.27.5` (incorporating Go 1.27.5 security fixes for `encoding/json`, `encoding/json/v2`, `mime`, and `net/http`).
- **Sub-module dependencies**: updated sub-module dependencies cleanly (`govulncheck` reports 0 vulnerabilities across all modules):
  - `qjson/validator`: upgraded `github.com/go-playground/validator/v10` (`v10.30.6`), `github.com/gabriel-vasile/mimetype` (`v1.4.16`, replacing retracted `v1.4.15`), `golang.org/x/crypto` (`v0.61.0`), `golang.org/x/sys` (`v0.51.0`), `golang.org/x/text` (`v0.45.0`), `locales`, and `universal-translator`.
  - `analyzer`: upgraded `golang.org/x/tools` (`v0.54.0`) and `golang.org/x/mod` (`v0.44.0`).
  - `otelqlx`: upgraded `go.opentelemetry.io/otel`, `metric`, `trace`, `log` (`v1.48.0`) and `auto/sdk` (`v1.2.2`).
  - `pgxexec`: upgraded `github.com/jackc/puddle/v2` (`v2.2.4`) and `golang.org/x/text` (`v0.45.0`).

## v1.7.0 - 2026-12-10

### Added

- **`qlx.RowValues`**: added `qlx.RowValues(as ...RowValue) RowAssigner` to build bulk-insert rows directly from `To`, `ToOrDefault`, `ToX`, `ToNull`, and `ToDefault` without declaring a custom `RowAssigner` slice or calling `.Assignment()`. Checked statically by `qlxvet` (`V008`, `V012`, `V013`).
- **`qlx.Cols` & generated `ReturningAll`**: added sealed `qlx.ColItem`, `qlx.ColList`, and `qlx.Cols(items ...ColItem) ColList` (with `.Select()`, `.Returning()`, `.Len()`) to share one compile-time-safe column list between `Select` and `Returning` (rejecting aggregates and `OLD`/`NEW` at compile time), and generated `ReturningAll() []qlx.ReturningItem` alongside `All()` on every table type.
- **`qlx.SelectExists` & `pgxexec.Exists`**: added `qlx.SelectExists(from FromItem, where ...Pred) SelectQuery` (`SELECT EXISTS (SELECT 1 FROM ... WHERE ...)`) and `pgxexec.Exists` / `(*Client).Exists` / `(*Tx).Exists`.
- **`pgxexec.ExecAffected` & `ExecOne`**: added `ExecAffected` (returning `tag.RowsAffected()`) and `ExecOne` (returning `pgx.ErrNoRows` on 0 affected rows and `pgx.ErrTooManyRows` on >1) at package level and on `*Client` and `*Tx`.
- **`qt.Parse`**: added generic `qt.Parse[T](s string) (T, error)` for any `*T` implementing `encoding.TextUnmarshaler`, so callers holding generated ID aliases can write `qt.Parse[db.UserID](s)` without naming the underlying `IDSpace` marker while keeping cross-table `ErrBadID` validation.
- **`pgcat/ext/vector`**: synced `ledgers/pgvector.json` with upstream `pgvector` and generated `VectorDimsSparsevec` / `VectorDimsSparsevecN` (`vector_dims(sparsevec)`).

### Changed

- **`analyzer/qlxvet`**:
  - Passing an `InsertInto(...)` base without rows to a concrete `qlx.InsertQuery` parameter (`pgxexec.InsertMany`, `InsertManyReturning`, `Client`/`Tx` twins, `InsertQuery.Chunks`, or custom wrappers) no longer triggers a false-positive `V012`; passing a base that already carries rows, `FromQuery`, or `DefaultValues` now reports `V013`.
  - `V008`, `V012`, and `V013` inspect `qlx.RowValues(...)` (including rejecting `ToIf` inside bulk rows).
  - `V031` skips files generated by `qlx` (`// Code generated by qlx; DO NOT EDIT.`), so `go vet -vettool=qlxvet ./...` passes on generated `db.*Patch` structs.
  - `V018` resolves `q.Select(cols.Select()...)` built with `q.Cols(...)` as well as `q.SelectExists(...)`; `V006` checks `q.SelectExists`, `pgxexec.Exists`, `(*Client).Exists`, and `(*Tx).Exists`.

## v1.6.0 - 2026-11-30

### Added

- **`qt.OptSome`**: added `qt.OptSome[T any](o Opt[T]) Opt[Null[T]]` to lift an optional non-null input (`qt.Opt[T]`) into `qt.Opt[qt.Null[T]]` with `qt.Some(o.V)` when set, bridging `EqIf`, `GtIf`, `BetweenIf`, `ToIf`, `ToOrDefault`, and `q.When` on nullable columns.
- **`DefaultingAssignment.Assignment`**: exported `(d DefaultingAssignment) Assignment() Assignment` so `ToOrDefault` values can be included in custom `RowAssigner` implementations (`pgxexec.InsertMany` / `InsertManyReturning`) without loosening `Set(...)` compile-time checks.

### Docs

- Documented `qt.OptSome` in `README.md` and `llms-full.txt`.

## v1.5.0 - 2026-11-29

### Added

- **PostgreSQL 19 GA catalog sync (`pgcat`)**: synchronized `pgcat.json`, generated `pgcat/sys` wrappers (`BinaryUpgradeSetNextAttributeVersions`), and docs with PostgreSQL 19 GA, plus CI verification of `pgcat-19` ledger diffs and PG 19 extension wrappers (`pg_trgm`, `hstore`, `citext`, `ltree`, `pgvector`, `postgis`).
- **`pgxexec` transactions & runtime types**: added `(*Tx).RunPipeline`, traced `SendBatch` delegation on `tracedStarter`/`tracedTx` and `observedStarter`/`observedTx`, composite type loading (`typtype = 'c'`) and PG 19 `oid8`/`regdatabase` mappings, plus `TestPostGISExtension` in CI.

### Fixed

- **Core SQL builder, renderer & casts**: fixed `ShapeCache` hash identifier escaping, typed-nil pointer normalization, cast type lookup (`pgTypeName` / `pgNameOfType`) for `::date`, `::timestamptz`, `::time`, `::timetz`, and `qt.JSONB[T]`, `wrapIfCompound` for `arrayHasNode` and `rowCmpNode`, `InsertQuery.Chunks` parameter budgeting, `InlineArgs` / `SQLJSON` temporal/pointer handling, and nil/`ErrShape` guards.
- **`pgxexec` & `VerifyRow`**: preserved DSN `default_query_exec_mode` when `ConnectOptions.Mode` is zero (`CacheStatements`), skipped array-guard wrapping on named slice types (`qt.Vector` / `qt.HalfVector`) and `sql.Scanner` targets, loaded DB types into `VerifyRow`, aligned single-column struct/codec and `qt.Null[T]` nullability checks, made `WithSavepoint` panic-safe (`context.WithoutCancel`), ensured `UNLISTEN *` cleanup in `Listen`, closed `ListenChan` on 0 channels without backoff overflow, and rejected pipeline additions after `Run`.
- **`qt`, `pgtext`, `qpage`, `qjson`, `textval` & `qext`**: guarded typed-nil pointers in `pgtext` and `qpage.newSorts`, rejected empty/whitespace intervals in `ParseInterval`, handled `*Char` and JSON null resetting in `qt.Null[T]`, rejected nil slices in `isNullKeyValue`, restricted `+json` content-type matching to `application/`, unwrapped `qt.Opt[T]` in `textval.Supported`, qualified `qext/pgvector` types, and removed double casts in `qext/ltree.Matches`.
- **`analyzer/qlxvet`, `catalog`, `codegen` & `sql2go`**: fixed operator precedence in `mapping.go` and extended V018 nullability checks, checked `!selReassigned` and `JSONObjectAgg`/`JSONArrayAgg`/`.As(...)` in `qlxvet`, covered `Merge` in V026, checked leading `ORDER BY` terms in V029, distinguished `json:"-"` vs `json:"-,"` in `optfield.go`, fixed 0-column fingerprints and extension function exclusions in `catalog`, avoided name collisions in `codegen`, and hardened `sql2go` variable tracking, literals, `NowTZ()`, ranges, locks, and `VALUES` scopes.
- **Docs**: updated `llms-full.txt` (`VerifyRow` signature, `ConnectOptions.Mode`, `Tx.RunPipeline`, session/maintenance commands).

## v1.4.0 - 2026-11-29

### Breaking

- **Generated `date` and `time`/`timetz` columns use `qlx.DateCol` and `qlx.ClockCol`** instead of `qlx.TimeCol`. Invalid cross-family operations (such as `AtTimeZone` on a `date` or `AddDays` on a `time`) no longer compile; `DateExpr` gains `AddDays`, `SubDays`, `AddInterval`/`SubInterval` (returning `TimeExpr[qt.Null[qt.LocalTime]]`), `Diff` (returning `Expr[qt.Null[int32]]`), and `*If` helpers, while `q.Extract` accepts any `TemporalT` operand (`TimeT`, `DateT`, `ClockT`). Regenerate (`qlx gen`); code that stores generated column fields in explicit `qlx.TimeCol[...]` variables must update those annotations.

### Added

- **PostgreSQL 19 stable CI & grammar support**: CI matrix, `postgis-ledger`, `toolchain-tip`, and grammar ledger checks run against `postgres:19` / `REL_19_STABLE` across PostgreSQL 16–19.
- **Release CI gating**: `scripts/check_release_ci.sh` and `.github/workflows/release.yml` enforce green `ci.yml` runs on tagged commits before sub-module release or GitHub Release publication.
- **`qlx.Optional` date/clock filters**: `DateExpr` and `ClockExpr` expose `GtIf`, `GteIf`, `LtIf`, `LteIf`, `BetweenIf`.

### Fixed

- **`qlx` builders & casts**: fixed operator precedence (including `AT TIME ZONE` / `AT LOCAL` on compound operands), window checks, `LATERAL`/scope checks, `pgNameOfType` classifying named slice types like `qt.Vector` / `qt.HalfVector` as `float4[]`, placeholder casts, negative/nil guards (`Values(nil)`, `SetPatch(nil)`, `Exists`, `InSelect`, `NotInSelect`, `AnySelect`, `AllSelect`), SQL/JSON, `JSONPath`, `XML`, `TableFunc`, `keyset`, `planadvice`, `bulk`, `cmds_copy`, and `shapecache` binding validation.
- **`pgxexec`**: surfaced PostgreSQL query errors before mapping empty field descriptions, restricted single-column struct fallback (`isSingleValueStruct`), fixed `Preparer`, `tracedRows`, duplicate DTO field detection, `pgtype` nullability checks, backoff jitter, `Pipeline` error propagation, `ListenChan` attempt counts, and nested `Begin` wrapping.
- **`qt` & `qpage`**: fixed `Null.Value`, ISO/year/BC parsing, date overflow, qualified sort key matching, and cursor binding.
- **`qjson` & `qjson/validator`**: added nil/shape guards, fixed embedded struct field dominance, tag handling, and `Opt` validation checks.
- **`qext`**: guarded nil operands in `textsearch.Weighted` and `pgvector` distance helpers so they report `ErrShape` instead of panicking.
- **`otelqlx`**: tightened span metric recording and negative duration handling.
- **`analyzer/qlxvet`**: aligned `V013`, `V018`, `V019`, and `V033` with runtime behavior.
- **`catalog`, `codegen`, `pgcat`, `textval`, `cmd/qlx`**: fixed view `NOT NULL` inference with `resjunk`/renamed columns, rejected non-finite/non-decimal floats in `textval`, unified enum name reservation, removed global lock mutation in `pgcat` (`withExtension`), filtered `Ledger.At` casts, allowed `-` in `ExtractExtension`, handled `//go:build ignore` in `qlx rows`, `pg_bin` in `qlx doctor`, config changes in `qlx watch`, and removed stale PG 19 `json_table_plan_clause_opt` from `grammar_map.json`.
- **Docs**: consolidated docs into `llms-full.txt` and `README.md`, and corrected inaccuracies in `llms-full.txt` and `docs/limits.md`.

## v1.3.1 - 2026-11-24

### Fixed

- `qlx.AggCall` / `qlx.WinCall`: always quote the function name as an identifier even when `schema` is empty, preventing SQL injection from untrusted names.
- `pgxexec`: guard against negative array dimension lengths in binary decoding (`sliceArrayGuard.SetDimensions`), and close `pgx.Rows` with `defer` on all paths in `LoadTypes`, `VerifySchema`, and `checkNullability`.
- `qjson` / `qt.Range`: implement `JSONInner()` on `Range[T]` so strict JSON decoding validates keys inside `lower` and `upper` bounds (including `Multirange[T]`).
- `qpage`: prevent `int64` `Limit` overflow on `math.MaxInt` page sizes and reject oversized cursors (> 16 KiB) before base64 decoding.
- `qt`: reject negative/overflowing/out-of-range components in `ParseInterval`, `ParseTimeOfDay`, and `ParseTimeTZ` (including empty or >6-digit fractions, trailing ISO digits, and `TimeTZ` offsets beyond `±15:59:59`).
- `qlx.InlineArgs`: convert `time.Time` to UTC before checking `Year() < 1`.
- `internal/miniyaml`: parse inline lists in $O(n)$ with a nesting depth limit.

## v1.3.0 - 2026-11-22

### Added

- `qjson.DecodeQuery` / `DecodeQueryInto`, `KeepEmptyParams`, `QueryName`: strict query-string decoding with stable codes (`invalid_param`, `unknown_param`, `invalid_query`).
- `qt.Opt[T]` implements `encoding.TextUnmarshaler` (not for `Opt[Null[T]]`).

## v1.2.0 - 2026-11-22

### Added

- `qlxvet` V032 (`OrderBy`/`Limit`/`Offset`/`FetchFirst` on the SELECT given to `Client.Page`, `Tx.Page`, `Window.Apply`), V033 (`qpage.Sorts` without `Tiebreak`), and V018 result mapping on `Client.Page`/`Tx.Page`.
- `qpage.CheckSecret()`; `SortSet.Window` now reports `ErrCursorKey` on every request, the first page included, instead of only when a next page makes a cursor.
- `qlx.SelectQuery.HasOrderOrLimit()`, used by `Window.Apply` to reject at run time any base `SELECT` that already carries `ORDER BY`, `LIMIT`, `OFFSET` or `FETCH FIRST` (including queries held in variables or built by helper functions).

## v1.1.0 - 2026-11-22

### Added

- `qpage`: cursor pagination for a service layer. Declare the sortable fields (`qpage.Sorts`, `Sort`, `Asc`, `Desc`, `Tiebreak`), set the secret once at startup (`qpage.SetSecret`, with rotation), and call `client.Page[Row](ctx, base, sorts, req)` (or `tx.Page`): items and next cursor as a string, no HTTP or JSON coupling. Signed cursors bound to their sort, client-chosen sort from an allowlist, bounded size. Sentinels: `qpage.ErrSort` (the same value as `qlx.ErrSort`), `qpage.ErrCursor`, `qpage.ErrCursorKey`. Without pgxexec: `SortSet.Window`, `Window.Apply`, `SortSet.Page`. The key of a page is read from the last row the way pgxexec scans the row type: by `db` tag or field name, or by position for a row that implements `ScanTargets` (generated rows, `//qlx:row`), so a DTO needs no tag.
- `qlx.KeyCol.Column` and `qlx.SelectQuery.OutputNames`, which qpage uses to read a key back from a row and to check the select list.

## v1.0.0 - 2026-11-21

First general-availability release. Changes since v1.0.0-rc4:

### Breaking

- **View columns are plain, nullable types.** PostgreSQL never marks a view column NOT NULL, so every view column is `qt.Null[T]` unless the generator can prove otherwise (see "Added"). Code that read a view column as `T` after relying on an older generator output must be regenerated and adjusted.
- **Views that accept writes now get `<View>Insert` and `<View>Patch` types**, and a view column proved NOT NULL changes from `qt.Null[T]` to `T`. Regenerate; the generated surface changes (`surface.golden`).
- **`qt.Opt[qt.Null[T]]` without `,omitzero` fails to marshal** with `qt.ErrUnsetOptNull` when the field is unset: `null` would be read back as "set to NULL". Add `,omitzero` to the json tag. The analyzer reports it (V031).
- **`qt.ParseTimeTZ` rejects offsets beyond ±15:59:59** (hour ≤ 15, minutes and seconds ≤ 59) instead of overflowing.
- **Interval fields out of range are rejected** instead of being truncated.
- **Strict JSON decoding now looks inside `qt.JSONB[T]`, `qt.Opt[struct]`, `qt.Null[struct]`, `qt.Range` and `qt.Multirange`.** Unknown keys there are errors (`settings.theme_typo`). Use `qt.JSONB[map[string]any]` or `any` for a free-form document.
- **`qt` wrapper types (`Null`, `Opt`, `JSONB`, `Range`, `Multirange`) implement `fmt.Stringer`.** `%v`, `%+v` and `fmt.Println` print the value (`"hi"`, `"NULL"`, `"unset"`, `{"a":1}`, `[1,5)`), not the struct representation. Use `%#v` to view struct fields. Code expecting struct formats in `%v` output changes.

### Added

- `qlx.yaml` `not_null: [view.column]` and automatic inference of NOT NULL view columns from the stored query tree (table NOT NULL columns, views of views, constants, `COALESCE`, `count(*)`, NOT NULL domains; outer-join sides, set operations and grouping sets stay nullable).
- Updatable views: `pg_relation_is_updatable` / `pg_column_is_updatable` drive which write types a view gets.
- User functions: `VARIADIC` as a Go variadic, default arguments as `F` / `FAll`, set-returning functions with `OUT`/`TABLE` columns or `SETOF` scalar as `qlx.TableFunc` with `<Name>Columns` / `<Name>Cols`. `qlx generate` lists what it still skips.
- `pgxexec`: transactions and bulk operations directly on `Client` and `Tx`.
- `qlxvet`: V031, `Opt[Null[T]]` without `omitzero`.
- `qjson/validator`: `required` and friends see through `qt.Null` and `qt.Opt`.
- `qjson` errors carry JSON field names; self-contained AI guides.

### Fixed

- CodeQL #9 (`ParseTimeTZ` integer conversion) and #15 (JSON error field allocation size).
- Deterministic encoding of table facts; hardened statement and shape caches.
- `pgxexec`: Ignore views and materialized views in `VerifyRow` nullability checks (views do not carry `attnotnull` constraints in PostgreSQL catalog).
