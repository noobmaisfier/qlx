// Package fpkey defines the one map key naming a relation's schema
// fingerprint. The Go sides — the generator embedding keys in generated
// code (via catalog.FingerprintKey) and the runtime's public
// qlx.FingerprintKey — share this single implementation. The SQL side
// (FingerprintSQL's tbl column) is a hand-written string built to the
// same encoding; it cannot share the code, so it is kept honest by an
// end-to-end test over dotted names
// (catalog.TestFingerprintKeyDottedNamesEndToEnd): a generated
// SchemaSpec.Fingerprints key that no longer matched the SQL's tbl
// column would silently stop verifying.
package fpkey

import (
	"fmt"
	"strings"
)

// Key returns the fingerprint key of (schema, table): "schema.table" for
// ordinary names. A quoted identifier may itself contain a dot
// ("a.b"."c" and "a"."b.c" would both read "a.b.c"), so when either part
// contains a dot the key is length-prefixed —
// "<bytes>:<schema>.<bytes>:<table>" (byte lengths) — which cannot
// collide with the plain form (exactly one dot) or within itself.
// FingerprintSQL builds the same key in its tbl column.
func Key(schema, table string) string {
	if !strings.Contains(schema, ".") && !strings.Contains(table, ".") {
		return schema + "." + table
	}
	return fmt.Sprintf("%d:%s.%d:%s", len(schema), schema, len(table), table)
}
