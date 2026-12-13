package fixture_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

// The fixture is the generator's contract kept by hand. These typed
// assignments fail to compile when a generated shape (table, row, insert
// constructor signature, patch, constraint, the members/member_tiers
// relations, the enum type symbol, a foreign key or a function wrapper)
// is dropped from it again, or when its signature changes.
var (
	_ fixture.UsersT       = fixture.Users
	_ fixture.OrdersT      = fixture.Orders
	_ fixture.AccountsT    = fixture.Accounts
	_ fixture.MembersT     = fixture.Members
	_ fixture.MemberTiersT = fixture.MemberTiers

	_ fixture.User       = fixture.User{}
	_ fixture.Order      = fixture.Order{}
	_ fixture.Account    = fixture.Account{}
	_ fixture.Member     = fixture.Member{}
	_ fixture.MemberTier = fixture.MemberTier{}

	_ fixture.Tier             = fixture.TierFree
	_ fixture.Tier             = fixture.TierPro
	_ fixture.Tier             = fixture.TierEnterprise
	_ []fixture.Tier           = fixture.TierValues
	_ qlx.PgType[fixture.Tier] = fixture.TierType

	_ qlx.Constraint = fixture.UsersUsersEmailKey
	_ qlx.Constraint = fixture.UsersUsersPkey
	_ qlx.Constraint = fixture.OrdersOrdersPkey
	_ qlx.Constraint = fixture.AccountsAccountsPkey
	_ qlx.Constraint = fixture.MembersMembersPkey

	_ func(string) fixture.UserInsert                = fixture.NewUserInsert
	_ func(int64, int64, string) fixture.OrderInsert = fixture.NewOrderInsert
	_ func(int64, int64) fixture.AccountInsert       = fixture.NewAccountInsert
	_ func(int32) fixture.MemberInsert               = fixture.NewMemberInsert
	_ func() fixture.MemberTierInsert                = fixture.NewMemberTierInsert
	_ fixture.UserInsert                             = fixture.UserInsert{}
	_ fixture.OrderInsert                            = fixture.OrderInsert{}
	_ fixture.AccountInsert                          = fixture.AccountInsert{}
	_ fixture.MemberInsert                           = fixture.MemberInsert{}
	_ fixture.MemberTierInsert                       = fixture.MemberTierInsert{}
	_ fixture.UserPatch                              = fixture.UserPatch{}
	_ fixture.OrderPatch                             = fixture.OrderPatch{}
	_ fixture.AccountPatch                           = fixture.AccountPatch{}
	_ fixture.MemberPatch                            = fixture.MemberPatch{}
	_ fixture.MemberTierPatch                        = fixture.MemberTierPatch{}

	_ func(fixture.UsersT) qlx.ForeignKey = fixture.Orders.FKOrdersUserIDFkey

	_ func(qlx.Operand[int32], qlx.Operand[int32]) qlx.Expr[qt.Null[int32]] = fixture.AddSeats
	_ func(qlx.Operand[int32]) qlx.Command                                  = fixture.RefreshStats
)

// Every label TierValues lists must be Valid, listed once, and the three
// named constants must all be among them.
func TestEnumLabels(t *testing.T) {
	if len(fixture.TierValues) == 0 {
		t.Fatal("TierValues is empty")
	}
	seen := map[fixture.Tier]bool{}
	for _, v := range fixture.TierValues {
		if !v.Valid() {
			t.Errorf("TierValues contains %q, which Valid() refuses", v)
		}
		if seen[v] {
			t.Errorf("TierValues lists %q twice", v)
		}
		seen[v] = true
	}
	for _, v := range []fixture.Tier{fixture.TierFree, fixture.TierPro, fixture.TierEnterprise} {
		if !seen[v] {
			t.Errorf("TierValues is missing the constant %q", v)
		}
	}
}

var (
	_ interface{ ScanTargets() []any } = (*fixture.User)(nil)
	_ interface{ ScanTargets() []any } = (*fixture.Order)(nil)
	_ interface{ ScanTargets() []any } = (*fixture.Account)(nil)
	_ interface{ ScanTargets() []any } = (*fixture.Member)(nil)
	_ interface{ ScanTargets() []any } = (*fixture.MemberTier)(nil)

	_ interface{ Assignments() []qlx.Assignment } = fixture.UserInsert{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.OrderInsert{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.AccountInsert{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.MemberInsert{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.MemberTierInsert{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.UserPatch{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.OrderPatch{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.AccountPatch{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.MemberPatch{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.MemberTierPatch{}
)

// The column wrappers follow schema.sql, except where a library test pins the
// older shape (see the comments in fixture.go).
var (
	_ qlx.NumCol[int64]                                = fixture.Users.ID
	_ qlx.TextCol[string]                              = fixture.Users.Email
	_ qlx.TextCol[qt.Null[string]]                     = fixture.Users.Nickname
	_ qlx.Col[string]                                  = fixture.Users.Tier
	_ qlx.TimeCol[time.Time]                           = fixture.Users.CreatedAt
	_ qlx.TextCol[string]                              = fixture.Orders.Status
	_ qlx.ArrayCol[string]                             = fixture.Members.Tags
	_ qlx.JSONBCol[qt.Null[qt.JSONB[json.RawMessage]]] = fixture.Members.Settings
)
