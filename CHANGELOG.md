# Changelog

Entries list user-visible changes. A **Breaking** line is a change that can make
code that compiled, or produced a value, before behave differently.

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
