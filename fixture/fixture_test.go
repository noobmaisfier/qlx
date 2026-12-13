package fixture_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

// The fixture is the generator's contract kept by hand. These references
// fail to compile when a generated shape (row, insert, patch, constraint,
// the members/member_tiers relations) is dropped from it again.
var (
	_ = fixture.Users
	_ = fixture.Orders
	_ = fixture.Accounts
	_ = fixture.Members
	_ = fixture.MemberTiers

	_ = fixture.TierFree
	_ = fixture.TierType
	_ = fixture.UsersUsersEmailKey
	_ = fixture.UsersUsersPkey
	_ = fixture.OrdersOrdersPkey
	_ = fixture.AccountsAccountsPkey
	_ = fixture.MembersMembersPkey

	_ = fixture.NewUserInsert
	_ = fixture.NewOrderInsert
	_ = fixture.NewAccountInsert
	_ = fixture.NewMemberInsert
	_ = fixture.NewMemberTierInsert
	_ = fixture.UserPatch{}
	_ = fixture.OrderPatch{}
	_ = fixture.AccountPatch{}
	_ = fixture.MemberPatch{}
	_ = fixture.MemberTierPatch{}

	_ = fixture.Orders.FKOrdersUserIDFkey
)

func TestEnumLabels(t *testing.T) {
	if !fixture.TierEnterprise.Valid() {
		t.Fatal("TierEnterprise is not a valid tier")
	}
}

var (
	_ interface{ ScanTargets() []any } = (*fixture.User)(nil)
	_ interface{ ScanTargets() []any } = (*fixture.Order)(nil)
	_ interface{ ScanTargets() []any } = (*fixture.Account)(nil)
	_ interface{ ScanTargets() []any } = (*fixture.Member)(nil)
	_ interface{ ScanTargets() []any } = (*fixture.MemberTier)(nil)

	_ interface{ Assignments() []qlx.Assignment } = fixture.UserInsert{}
	_ interface{ Assignments() []qlx.Assignment } = fixture.UserPatch{}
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
