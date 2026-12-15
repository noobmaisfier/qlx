package qlxvet_test

import (
	"bytes"
	"encoding/gob"
	"reflect"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/noobmaisfier/qlx/analyzer/qlxvet"
)

func TestFactsDeterministicGobEncoding(t *testing.T) {
	facts := []struct {
		name string
		val  analysis.Fact
		zero func() analysis.Fact
	}{
		{
			name: "TableFact",
			val: &qlxvet.TableFact{
				Name:     "users",
				Required: []string{"email"},
				PK:       []string{"id"},
				Cols: map[string]string{
					"ID": "id", "Email": "email", "Balance": "balance",
					"Nickname": "nickname", "CreatedAt": "created_at",
				},
			},
			zero: func() analysis.Fact { return &qlxvet.TableFact{} },
		},
		{
			name: "VersionFact",
			val:  &qlxvet.VersionFact{Since: 18, Until: 19},
			zero: func() analysis.Fact { return &qlxvet.VersionFact{} },
		},
		{
			name: "RowFact",
			val:  &qlxvet.RowFact{Fields: []string{"ID", "Email"}},
			zero: func() analysis.Fact { return &qlxvet.RowFact{} },
		},
		{
			name: "SelectFact",
			val: &qlxvet.SelectFact{
				Kind:  "Select",
				May:   qlxvet.ClWhere | qlxvet.ClOrderBy,
				Must:  qlxvet.ClWhere,
				Table: "users",
				Items: []qlxvet.ItemFact{{
					Text: "id", Name: "id", Known: true, Outer: false,
					Desc: qlxvet.ColDesc{Full: "int64", Inner: "int64", InnerShort: "int64", Class: "int", Null: false},
				}},
			},
			zero: func() analysis.Fact { return &qlxvet.SelectFact{} },
		},
		{
			name: "QueryFact",
			val: &qlxvet.QueryFact{
				Kind:  "Update",
				May:   qlxvet.ClSet | qlxvet.ClWhere,
				Must:  qlxvet.ClSet,
				Table: "users",
				Items: []qlxvet.ItemFact{{Text: "id", Name: "id", Known: true}},
			},
			zero: func() analysis.Fact { return &qlxvet.QueryFact{} },
		},
		{
			name: "ColsFact",
			val: &qlxvet.ColsFact{
				Items: []qlxvet.ItemFact{
					{Text: "id", Name: "id"},
					{Text: "email", Name: "email"},
				},
			},
			zero: func() analysis.Fact { return &qlxvet.ColsFact{} },
		},
	}

	for _, tc := range facts {
		encode := func() []byte {
			t.Helper()
			var buf bytes.Buffer
			if err := gob.NewEncoder(&buf).Encode(tc.val); err != nil {
				t.Fatalf("%s encode: %v", tc.name, err)
			}
			return buf.Bytes()
		}

		first := encode()
		for i := 0; i < 20; i++ {
			if got := encode(); !bytes.Equal(first, got) {
				t.Fatalf("%s gob encoding is not deterministic on iteration %d", tc.name, i)
			}
		}

		decoded := tc.zero()
		if err := gob.NewDecoder(bytes.NewReader(first)).Decode(decoded); err != nil {
			t.Fatalf("%s decode: %v", tc.name, err)
		}
		if !reflect.DeepEqual(tc.val, decoded) {
			t.Fatalf("%s round-trip mismatch: got %#v, want %#v", tc.name, decoded, tc.val)
		}
	}
}
