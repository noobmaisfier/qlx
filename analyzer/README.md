# qlx analyzer

`qlxvet` is the `go/analysis` pass for QLX. It catches SQL mistakes that the Go
type system cannot see, before the program runs and without a database.

It reports the stable codes V001 to V040; V027 is retired. A finding names
the rule, the statement and the column or clause involved; a valid query stays
silent. Many findings include IDE `RelatedInformation` and safe `SuggestedFixes`.

## Install

```bash
go install github.com/noobmaisfier/qlx/analyzer/cmd/qlxvet@latest
go vet -vettool="$(go env GOPATH)/bin/qlxvet" ./...
```

The analyzer is a standard `go/analysis` pass, so gopls and golangci-lint can
run it too. `qlxvet ./...` works standalone, but `go vet` is the usual entry
point in CI.

To check a PostgreSQL version range, pass the versions your project targets, filter
rules with `-checks`, audit suppressions with `-audit`, or detect stale ignores with
`-unused-ignore`:

```bash
go vet -vettool="$(go env GOPATH)/bin/qlxvet" \
  -targets=16,17,18,19 -checks=all,-V031 -unused-ignore ./...
```

To embed `qlxvet` as a `golangci-lint` v2 module plugin, expose `qlxvet.NewAnalyzer`:

```go
func (p *plugin) BuildAnalyzers() ([]*analysis.Analyzer, error) {
    checks, err := qlxvet.ParseChecks("all")
    if err != nil {
        return nil, err
    }
    cfg := qlxvet.Config{Targets: []int{18, 19}, Checks: checks, UnusedIgnore: true}
    return []*analysis.Analyzer{qlxvet.NewAnalyzer(cfg)}, nil
}
```

## What it catches

| Code | Finding |
| --- | --- |
| V001 | a builder result is discarded (builders are immutable) |
| V002 | `UPDATE`/`DELETE` handed on with neither `Where` nor `All` |
| V003 | `Register` name is not a constant, or is duplicated |
| V004 | the result or error of `SQL`/`Render`/`Resolve` is discarded |
| V005 | `Register` inside a function body |
| V006 | a column of a table outside the query's `FROM`/`JOIN`/`USING` |
| V007 | an aggregate mixed with bare columns and no `GroupBy` |
| V008 | an `INSERT` row that omits a required column |
| V009 | a function, method or `EXPLAIN` option outside your `-targets` |
| V010 | `//qlx:ignore` without a reason |
| V011 | the `-audit` report of every suppression |
| V012 | a statement or clause missing a required part |
| V013 | contradictory, duplicated or mismatched parts |
| V014 | a bare column next to a `GroupBy` that does not cover its table |
| V015 | `EXPLAIN` options that require, or conflict with, `ANALYZE` |
| V016 | `FOR ... OF` a table outside the query |
| V017 | CTE `SEARCH`/`CYCLE` on a non-recursive CTE |
| V018 | a result type that does not match the selected columns |
| V019 | a window function in `WHERE`/`HAVING`/`ON`/`GROUP BY` |
| V020 | a named window used but not defined |
| V021 | a table function without `As`, or JSON/XML table without its columns or alias |
| V022 | a JSON path variable not passed, or invalid `QUOTES`/`WRAPPER` use |
| V023 | malformed or misdirected `GRANT`/`REVOKE` parts |
| V024 | `REFRESH ... CONCURRENTLY` with `NO DATA`, or unnamed `SET CONSTRAINTS` |
| V025 | `SearchOrder`/`CycleMark` without `SEARCH`/`CYCLE` |
| V026 | a conflict target or assignment naming another table's column |
| V027 | retired: `ToOrDefault` in a `SET` list no longer compiles; the code is not reused |
| V028 | a row lock with `DISTINCT`, `GROUP BY`, `HAVING`, an aggregate or a window |
| V029 | `SELECT DISTINCT` ordering, or `DISTINCT ON` not matching the leading `ORDER BY` |
| V030 | `ToNull()` on a column whose Go type cannot hold `NULL` (the server answers 23502) |
| V031 | `qt.Opt[qt.Null[T]]` struct field without `omitzero` in its json tag: unset, it cannot be marshaled (`qt.ErrUnsetOptNull`) |
| V032 | `OrderBy`, `Limit`, `Offset` or `FetchFirst` on the SELECT given to `Client.Page`, `Tx.Page` or `Window.Apply` (qpage adds its own order and limit) |
| V033 | `qpage.Sorts` without a `Tiebreak`, duplicate/nullable/expression keys, or missing/type-mismatched/duplicate row struct fields |
| V034 | unused `//qlx:ignore` directive (reported when `-unused-ignore` is set) |
| V035 | `MERGE WHEN` action or DML pseudo-column (`Old`/`New`/`Excluded`) outside its allowed clause or table |
| V036 | CTE misuse: missing `With`, duplicate CTE name, forward ref, non-top-level or `NotMaterialized` DML CTE, missing `Returning`, invalid recursive CTE anchor/step |
| V037 | duplicate unaliased table name or duplicate alias in the same `FROM`/`JOIN`/`USING` scope |
| V038 | `COPY` option direction mismatch, `WithRejectLimit` without `OnErrorIgnore`, parameterized `COPY` without `InlineArgs`, 0-col `pgxexec.CopyIn`, or `Execute` in `Batch.Queue` |
| V039 | `Param` misuse: uninitialized `Param{}`, `Param` in `InlineArgs`/`ExecuteInline`, duplicate `Bind`/`Declare`, missing `Declare`, or bound constant inside `Prepare` |
| V040 | invalid typed-string enum, out-of-range numeric literal, forbidden zero literal (`ExplainOption{}`, `FrameBound{}`, ...), unhashable `Cache` key, invalid identifier, nullable `KeyAsc`/`KeyDesc`, `After(qt.None)`, or `nil` statement |

V018 and V032 also follow exported helpers across packages—including linear multi-statement builders, `(SelectQuery, error)` returns, generic helpers (`fn.Origin()`), and exported package variables (`SelectQuery` / `q.Cols`)—through exported facts when `go vet ./...` analyses the module.

## Suppressing a finding

Put the reason on the same line or the line before, optionally scoped to specific codes:

```go
//qlx:ignore the tenant is enforced by the connection's search_path
q.DeleteFrom(Users).All()

//qlx:ignore V002,V006 admin cleanup operates on a filtered view
q.DeleteFrom(Users).All()
```

The reason is mandatory (V010). With `-audit`, every suppression is reported
(V011) with its reason; with `-unused-ignore`, stale ignores are reported (V034)
with a deletion fix.

## How it works

The analyzer reads source only. It uses `golang.org/x/tools/go/analysis` facts
to carry generated table metadata (`TableFact`), PostgreSQL version ranges
(`VersionFact`), positional row layouts (`RowFact`), exported Select columns
(`SelectFact`), query clause summaries (`QueryFact`) and column lists (`ColsFact`)
across packages; it never connects to a database.

In addition to syntactic builder-chain rules, a `buildssa` May/Must dataflow pass
follows query builders stored in local variables, struct fields, and unexported
helpers—and merged across `if`/`else` branches—into execution sinks
(`qlx.Render`, `SQL`, `Resolve`, `pgxexec.*`, `qpage.Window.Apply`).
Missing-clause checks (`V002`/`V012`) only report on variables when required clauses
are absent across all incoming paths, keeping conditional branches free of false positives,
while forbidden-clause checks (`V032`/`V028`) catch bugs introduced on any path.

## Limits

The analyzer cannot see a query built at run time in a loop, from a reassigned
variable, from an unresolvable helper or from a parameter. Those are left to the
renderer, `PREPARE` and `pgxexec.VerifyRow`. The full rule-by-rule limits are in
[docs/limits.md](../docs/limits.md).

## Tests

```bash
cd analyzer
go test ./...
```

The testdata packages under `qlxvet/testdata/src/` are run with the real
`analysistest`; a corpus test also runs the built `qlxvet` over the root module,
`pgxexec`, `otelqlx` and `bench` the way a user would.

Back to the [project README](../README.md).
