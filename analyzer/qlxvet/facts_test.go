package qlxvet_test

import (
	"bytes"
	"encoding/gob"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/noobmaisfier/qlx/analyzer/qlxvet"
)

func TestFactsDeterministicGobEncoding(t *testing.T) {
	facts := []analysis.Fact{
		&qlxvet.TableFact{
			Name:     "users",
			Required: []string{"email"},
			PK:       []string{"id"},
			Cols: map[string]string{
				"ID":        "id",
				"Email":     "email",
				"Balance":   "balance",
				"Nickname":  "nickname",
				"CreatedAt": "created_at",
			},
		},
		&qlxvet.VersionFact{Since: 18, Until: 19},
		&qlxvet.RowFact{Fields: []string{"ID", "Email"}},
		&qlxvet.SelectFact{Items: []qlxvet.ItemFact{{Text: "id", Name: "id", Known: true}}},
		&qlxvet.QueryFact{
			Kind:  "Select",
			May:   qlxvet.ClWhere | qlxvet.ClOrderBy,
			Must:  qlxvet.ClWhere,
			Table: "users",
			Items: []qlxvet.ItemFact{{Text: "id", Name: "id", Known: true}},
		},
		&qlxvet.ColsFact{Items: []qlxvet.ItemFact{{Text: "id", Name: "id"}, {Text: "email", Name: "email"}}},
	}

	for _, f := range facts {
		var b1, b2 bytes.Buffer
		if err := gob.NewEncoder(&b1).Encode(f); err != nil {
			t.Fatalf("%T encode 1: %v", f, err)
		}
		if err := gob.NewEncoder(&b2).Encode(f); err != nil {
			t.Fatalf("%T encode 2: %v", f, err)
		}
		if !bytes.Equal(b1.Bytes(), b2.Bytes()) {
			t.Fatalf("%T non-deterministic gob encoding", f)
		}
	}

	// TableFact gob round-trip preserves sorted Cols map entries.
	tf := facts[0].(*qlxvet.TableFact)
	var enc bytes.Buffer
	if err := gob.NewEncoder(&enc).Encode(tf); err != nil {
		t.Fatal(err)
	}
	var dec qlxvet.TableFact
	if err := gob.NewDecoder(&enc).Decode(&dec); err != nil {
		t.Fatal(err)
	}
	if dec.Name != tf.Name || len(dec.Cols) != len(tf.Cols) || dec.Cols["Email"] != "email" {
		t.Fatalf("decoded TableFact mismatch: %+v", dec)
	}
}
