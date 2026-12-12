// Package fpkey defines the one map key naming a relation's schema
// fingerprint. It is shared by the generator (which embeds the keys in
// generated code), the runtime's public qlx.FingerprintKey, and the SQL
// built alongside it, so the three can never drift apart: a generated
// SchemaSpec.Fingerprints key that no longer matched FingerprintSQL's
// tbl column would silently stop verifying.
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
