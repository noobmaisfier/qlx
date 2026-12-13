// Package fixture is the hand-written mirror of the code the generator
// emits for schema.sql. It exists so the core library can be tested end to
// end without a database, and it documents the generated-code contract.
//
// It is reconciled with the generator by hand: where a library test pins an
// older shape (the compile-fail corpus relies on users.tier having no Gt and
// on created_at accepting time.Time), the column keeps that shape and the
// exception is noted at the declaration rather than silently diverging.
// register.go's Spec is omitted: the fixture mirrors the relation, row and
// function surface the library tests use, not the schema fingerprint. The
// Patch structs tag their qt.Opt[qt.Null[T]] fields with omitzero (the
// generator does not): the analyzer's V031 rule cannot tell a hand-written
// patch from a JSON DTO, and the tag is harmless on a non-DTO.
package fixture

import (
	_ "embed"
	"encoding/json"
	"time"
	"uuid"

	"github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/qt"
)

// SchemaSQL is the DDL the fixture tables mirror.
//
//go:embed schema.sql
var SchemaSQL string

// Tier is the PostgreSQL enum public.tier.
type Tier string

const (
	TierFree       Tier = "free"
	TierPro        Tier = "pro"
	TierEnterprise Tier = "enterprise"
)

// TierValues lists every label in sort order.
var TierValues = []Tier{TierFree, TierPro, TierEnterprise}

// Valid reports whether v is a label of the enum.
func (v Tier) Valid() bool {
	switch v {
	case TierFree, TierPro, TierEnterprise:
		return true
	}
	return false
}

// TierType is the type symbol, for casts.
var TierType = qlx.NewPgType[Tier]("public", "tier")

// UsersT is the table public.users. Users.As("x") returns an aliased copy.
type UsersT struct {
	qlx.TableRef
	ID       qlx.NumCol[int64]
	Email    qlx.TextCol[string]
	Nickname qlx.TextCol[qt.Null[string]]
	// Tier stays a plain Col: the compile-fail corpus relies on it having
	// no Gt (users.tier is text, so the generator would emit TextCol).
	Tier    qlx.Col[string]
	Balance qlx.NumCol[int64]
	// CreatedAt stays time.Time: library tests pin BetweenIf with time.Time
	// (the generator emits qt.Timestamptz by default).
	CreatedAt qlx.TimeCol[time.Time]
}

func newUsers(alias string) UsersT {
	t := qlx.TableRef{Schema: "public", Name: "users", Alias: alias, Required: []string{"email"}, PK: []string{"id"}}
	return UsersT{
		TableRef:  t,
		ID:        qlx.NewNumCol[int64](t, "id"),
		Email:     qlx.NewTextCol[string](t, "email"),
		Nickname:  qlx.NewTextCol[qt.Null[string]](t, "nickname"),
		Tier:      qlx.NewCol[string](t, "tier"),
		Balance:   qlx.NewNumCol[int64](t, "balance"),
		CreatedAt: qlx.NewTimeCol[time.Time](t, "created_at"),
	}
}

// Users is the table symbol.
var Users = newUsers("")

// As returns the table under an alias, with every column rebound to it.
func (UsersT) As(alias string) UsersT { return newUsers(alias) }

// User is one row of public.users, for scanning by column name.
type User struct {
	ID        int64           `db:"id"`
	Email     string          `db:"email"`
	Nickname  qt.Null[string] `db:"nickname"`
	Tier      string          `db:"tier"`
	Balance   int64           `db:"balance"`
	CreatedAt time.Time       `db:"created_at"`
}

// All lists every column in table order, for SELECT; scan the rows into User.
func (t UsersT) All() []qlx.Selectable {
	return []qlx.Selectable{t.ID, t.Email, t.Nickname, t.Tier, t.Balance, t.CreatedAt}
}

// ReturningAll lists every column in table order, for RETURNING; scan the rows into User.
func (t UsersT) ReturningAll() []qlx.ReturningItem {
	return []qlx.ReturningItem{t.ID, t.Email, t.Nickname, t.Tier, t.Balance, t.CreatedAt}
}

// ScanTargets implements pgxexec.Scannable: pointers to the fields in the
// order of UsersT.All(), so rows scan without reflection.
func (r *User) ScanTargets() []any {
	return []any{&r.ID, &r.Email, &r.Nickname, &r.Tier, &r.Balance, &r.CreatedAt}
}

// UsersUsersEmailKey is the unique constraint users_email_key, for ON CONFLICT ON CONSTRAINT.
var UsersUsersEmailKey = qlx.Constraint{Name: "users_email_key"}

// UsersUsersPkey is the primary key constraint users_pkey, for ON CONFLICT ON CONSTRAINT.
var UsersUsersPkey = qlx.Constraint{Name: "users_pkey"}

// UserInsert is a row to insert. Build it with NewUserInsert, which takes the columns
// that have no default, then chain setters for the rest. For DTOs carrying
// qt.Opt fields, SQL expressions (ToX), or symmetric bulk inserts, prefer
// InsertInto(...).Row(...) or qlx.RowValues(...).
type UserInsert struct{ as []qlx.Assignment }

// NewUserInsert starts an insert with its required columns.
func NewUserInsert(email string) UserInsert {
	return UserInsert{as: []qlx.Assignment{Users.Email.To(email)}}
}

// ID sets id.
func (i UserInsert) ID(v int64) UserInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Users.ID.To(v))
	return i
}

// Nickname sets nickname.
func (i UserInsert) Nickname(v qt.Null[string]) UserInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Users.Nickname.To(v))
	return i
}

// Tier sets tier.
func (i UserInsert) Tier(v string) UserInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Users.Tier.To(v))
	return i
}

// Balance sets balance.
func (i UserInsert) Balance(v int64) UserInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Users.Balance.To(v))
	return i
}

// CreatedAt sets created_at.
func (i UserInsert) CreatedAt(v time.Time) UserInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Users.CreatedAt.To(v))
	return i
}

// Assignments implements qlx.RowAssigner.
func (i UserInsert) Assignments() []qlx.Assignment { return i.as }

// UserPatch is a partial update: only the fields that are set are written.
type UserPatch struct {
	ID        qt.Opt[int64]
	Email     qt.Opt[string]
	Nickname  qt.Opt[qt.Null[string]] `json:"nickname,omitzero"`
	Tier      qt.Opt[string]
	Balance   qt.Opt[int64]
	CreatedAt qt.Opt[time.Time]
}

// Assignments implements qlx.RowAssigner.
func (p UserPatch) Assignments() []qlx.Assignment {
	var as []qlx.Assignment
	if p.ID.Set {
		as = append(as, Users.ID.To(p.ID.V))
	}
	if p.Email.Set {
		as = append(as, Users.Email.To(p.Email.V))
	}
	if p.Nickname.Set {
		as = append(as, Users.Nickname.To(p.Nickname.V))
	}
	if p.Tier.Set {
		as = append(as, Users.Tier.To(p.Tier.V))
	}
	if p.Balance.Set {
		as = append(as, Users.Balance.To(p.Balance.V))
	}
	if p.CreatedAt.Set {
		as = append(as, Users.CreatedAt.To(p.CreatedAt.V))
	}
	return as
}

// OrdersT is the table public.orders. Orders.As("x") returns an aliased copy.
type OrdersT struct {
	qlx.TableRef
	ID     qlx.NumCol[int64]
	UserID qlx.NumCol[int64]
	Total  qlx.NumCol[int64]
	Status qlx.TextCol[string]
}

func newOrders(alias string) OrdersT {
	t := qlx.TableRef{Schema: "public", Name: "orders", Alias: alias, Required: []string{"user_id", "total", "status"}, PK: []string{"id"}}
	return OrdersT{
		TableRef: t,
		ID:       qlx.NewNumCol[int64](t, "id"),
		UserID:   qlx.NewNumCol[int64](t, "user_id"),
		Total:    qlx.NewNumCol[int64](t, "total"),
		Status:   qlx.NewTextCol[string](t, "status"),
	}
}

// Orders is the table symbol.
var Orders = newOrders("")

// As returns the table under an alias, with every column rebound to it.
func (OrdersT) As(alias string) OrdersT { return newOrders(alias) }

// Order is one row of public.orders, for scanning by column name.
type Order struct {
	ID     int64  `db:"id"`
	UserID int64  `db:"user_id"`
	Total  int64  `db:"total"`
	Status string `db:"status"`
}

// All lists every column in table order, for SELECT; scan the rows into Order.
func (t OrdersT) All() []qlx.Selectable {
	return []qlx.Selectable{t.ID, t.UserID, t.Total, t.Status}
}

// ReturningAll lists every column in table order, for RETURNING; scan the rows into Order.
func (t OrdersT) ReturningAll() []qlx.ReturningItem {
	return []qlx.ReturningItem{t.ID, t.UserID, t.Total, t.Status}
}

// ScanTargets implements pgxexec.Scannable: pointers to the fields in the
// order of OrdersT.All(), so rows scan without reflection.
func (r *Order) ScanTargets() []any {
	return []any{&r.ID, &r.UserID, &r.Total, &r.Status}
}

// OrdersOrdersPkey is the primary key constraint orders_pkey, for ON CONFLICT ON CONSTRAINT.
var OrdersOrdersPkey = qlx.Constraint{Name: "orders_pkey"}

// FKOrdersUserIDFkey is the foreign key orders_user_id_fkey to public.users: join with .OnFK(a.FKOrdersUserIDFkey(b)).
func (t OrdersT) FKOrdersUserIDFkey(to UsersT) qlx.ForeignKey {
	return qlx.NewForeignKey("orders_user_id_fkey", qlx.FKPair(t.UserID, to.ID))
}

// OrderInsert is a row to insert. Build it with NewOrderInsert, which takes the columns
// that have no default, then chain setters for the rest. For DTOs carrying
// qt.Opt fields, SQL expressions (ToX), or symmetric bulk inserts, prefer
// InsertInto(...).Row(...) or qlx.RowValues(...).
type OrderInsert struct{ as []qlx.Assignment }

// NewOrderInsert starts an insert with its required columns.
func NewOrderInsert(userID int64, total int64, status string) OrderInsert {
	return OrderInsert{as: []qlx.Assignment{Orders.UserID.To(userID), Orders.Total.To(total), Orders.Status.To(status)}}
}

// ID sets id.
func (i OrderInsert) ID(v int64) OrderInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Orders.ID.To(v))
	return i
}

// Assignments implements qlx.RowAssigner.
func (i OrderInsert) Assignments() []qlx.Assignment { return i.as }

// OrderPatch is a partial update: only the fields that are set are written.
type OrderPatch struct {
	ID     qt.Opt[int64]
	UserID qt.Opt[int64]
	Total  qt.Opt[int64]
	Status qt.Opt[string]
}

// Assignments implements qlx.RowAssigner.
func (p OrderPatch) Assignments() []qlx.Assignment {
	var as []qlx.Assignment
	if p.ID.Set {
		as = append(as, Orders.ID.To(p.ID.V))
	}
	if p.UserID.Set {
		as = append(as, Orders.UserID.To(p.UserID.V))
	}
	if p.Total.Set {
		as = append(as, Orders.Total.To(p.Total.V))
	}
	if p.Status.Set {
		as = append(as, Orders.Status.To(p.Status.V))
	}
	return as
}

// AccountsT is the table public.accounts. Accounts.As("x") returns an aliased copy.
type AccountsT struct {
	qlx.TableRef
	ID      qlx.NumCol[int64]
	Balance qlx.NumCol[int64]
	Owner   qlx.TextCol[qt.Null[string]]
}

func newAccounts(alias string) AccountsT {
	t := qlx.TableRef{Schema: "public", Name: "accounts", Alias: alias, Required: []string{"id", "balance"}, PK: []string{"id"}}
	return AccountsT{
		TableRef: t,
		ID:       qlx.NewNumCol[int64](t, "id"),
		Balance:  qlx.NewNumCol[int64](t, "balance"),
		Owner:    qlx.NewTextCol[qt.Null[string]](t, "owner"),
	}
}

// Accounts is the table symbol.
var Accounts = newAccounts("")

// As returns the table under an alias, with every column rebound to it.
func (AccountsT) As(alias string) AccountsT { return newAccounts(alias) }

// Account is one row of public.accounts, for scanning by column name.
type Account struct {
	ID      int64           `db:"id"`
	Balance int64           `db:"balance"`
	Owner   qt.Null[string] `db:"owner"`
}

// All lists every column in table order, for SELECT; scan the rows into Account.
func (t AccountsT) All() []qlx.Selectable {
	return []qlx.Selectable{t.ID, t.Balance, t.Owner}
}

// ReturningAll lists every column in table order, for RETURNING; scan the rows into Account.
func (t AccountsT) ReturningAll() []qlx.ReturningItem {
	return []qlx.ReturningItem{t.ID, t.Balance, t.Owner}
}

// ScanTargets implements pgxexec.Scannable: pointers to the fields in the
// order of AccountsT.All(), so rows scan without reflection.
func (r *Account) ScanTargets() []any {
	return []any{&r.ID, &r.Balance, &r.Owner}
}

// AccountsAccountsPkey is the primary key constraint accounts_pkey, for ON CONFLICT ON CONSTRAINT.
var AccountsAccountsPkey = qlx.Constraint{Name: "accounts_pkey"}

// AccountInsert is a row to insert. Build it with NewAccountInsert, which takes the columns
// that have no default, then chain setters for the rest. For DTOs carrying
// qt.Opt fields, SQL expressions (ToX), or symmetric bulk inserts, prefer
// InsertInto(...).Row(...) or qlx.RowValues(...).
type AccountInsert struct{ as []qlx.Assignment }

// NewAccountInsert starts an insert with its required columns.
func NewAccountInsert(id int64, balance int64) AccountInsert {
	return AccountInsert{as: []qlx.Assignment{Accounts.ID.To(id), Accounts.Balance.To(balance)}}
}

// Owner sets owner.
func (i AccountInsert) Owner(v qt.Null[string]) AccountInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Accounts.Owner.To(v))
	return i
}

// Assignments implements qlx.RowAssigner.
func (i AccountInsert) Assignments() []qlx.Assignment { return i.as }

// AccountPatch is a partial update: only the fields that are set are written.
type AccountPatch struct {
	ID      qt.Opt[int64]
	Balance qt.Opt[int64]
	Owner   qt.Opt[qt.Null[string]] `json:"owner,omitzero"`
}

// Assignments implements qlx.RowAssigner.
func (p AccountPatch) Assignments() []qlx.Assignment {
	var as []qlx.Assignment
	if p.ID.Set {
		as = append(as, Accounts.ID.To(p.ID.V))
	}
	if p.Balance.Set {
		as = append(as, Accounts.Balance.To(p.Balance.V))
	}
	if p.Owner.Set {
		as = append(as, Accounts.Owner.To(p.Owner.V))
	}
	return as
}

// MembersT is the table public.members. Members.As("x") returns an aliased copy.
type MembersT struct {
	qlx.TableRef
	ID       qlx.Col[uuid.UUID]
	Tier     qlx.Col[Tier]
	Seats    qlx.NumCol[int32]
	Tags     qlx.ArrayCol[string]
	Settings qlx.JSONBCol[qt.Null[qt.JSONB[json.RawMessage]]]
	Active   qlx.BoolCol
	Score    qlx.NumCol[qt.Null[float64]]
	Period   qlx.Col[qt.Range[qt.Timestamptz]]
	JoinedAt qlx.TimeCol[qt.LocalTime]
	Slug     qlx.TextCol[qt.Null[string]]
	Ref      qlx.NumCol[int64]
}

func newMembers(alias string) MembersT {
	t := qlx.TableRef{Schema: "public", Name: "members", Alias: alias, Required: []string{"seats"}, PK: []string{"id"}}
	return MembersT{
		TableRef: t,
		ID:       qlx.NewCol[uuid.UUID](t, "id"),
		Tier:     qlx.NewCol[Tier](t, "tier"),
		Seats:    qlx.NewNumCol[int32](t, "seats"),
		Tags:     qlx.NewArrayCol[string](t, "tags"),
		Settings: qlx.NewJSONBCol[qt.Null[qt.JSONB[json.RawMessage]]](t, "settings"),
		Active:   qlx.NewBoolCol(t, "active"),
		Score:    qlx.NewNumCol[qt.Null[float64]](t, "score"),
		Period:   qlx.NewCol[qt.Range[qt.Timestamptz]](t, "period"),
		JoinedAt: qlx.NewTimeCol[qt.LocalTime](t, "joined_at"),
		Slug:     qlx.NewTextCol[qt.Null[string]](t, "slug"),
		Ref:      qlx.NewNumCol[int64](t, "ref"),
	}
}

// Members is the table symbol.
var Members = newMembers("")

// As returns the table under an alias, with every column rebound to it.
func (MembersT) As(alias string) MembersT { return newMembers(alias) }

// Member is one row of public.members, for scanning by column name.
type Member struct {
	ID       uuid.UUID                          `db:"id"`
	Tier     Tier                               `db:"tier"`
	Seats    int32                              `db:"seats"`
	Tags     []string                           `db:"tags"`
	Settings qt.Null[qt.JSONB[json.RawMessage]] `db:"settings"`
	Active   bool                               `db:"active"`
	Score    qt.Null[float64]                   `db:"score"`
	Period   qt.Range[qt.Timestamptz]           `db:"period"`
	JoinedAt qt.LocalTime                       `db:"joined_at"`
	Slug     qt.Null[string]                    `db:"slug"`
	Ref      int64                              `db:"ref"`
}

// All lists every column in table order, for SELECT; scan the rows into Member.
func (t MembersT) All() []qlx.Selectable {
	return []qlx.Selectable{t.ID, t.Tier, t.Seats, t.Tags, t.Settings, t.Active, t.Score, t.Period, t.JoinedAt, t.Slug, t.Ref}
}

// ReturningAll lists every column in table order, for RETURNING; scan the rows into Member.
func (t MembersT) ReturningAll() []qlx.ReturningItem {
	return []qlx.ReturningItem{t.ID, t.Tier, t.Seats, t.Tags, t.Settings, t.Active, t.Score, t.Period, t.JoinedAt, t.Slug, t.Ref}
}

// ScanTargets implements pgxexec.Scannable: pointers to the fields in the
// order of MembersT.All(), so rows scan without reflection.
func (r *Member) ScanTargets() []any {
	return []any{&r.ID, &r.Tier, &r.Seats, &r.Tags, &r.Settings, &r.Active, &r.Score, &r.Period, &r.JoinedAt, &r.Slug, &r.Ref}
}

// MembersMembersPkey is the primary key constraint members_pkey, for ON CONFLICT ON CONSTRAINT.
var MembersMembersPkey = qlx.Constraint{Name: "members_pkey"}

// MemberInsert is a row to insert. Build it with NewMemberInsert, which takes the columns
// that have no default, then chain setters for the rest. For DTOs carrying
// qt.Opt fields, SQL expressions (ToX), or symmetric bulk inserts, prefer
// InsertInto(...).Row(...) or qlx.RowValues(...).
type MemberInsert struct{ as []qlx.Assignment }

// NewMemberInsert starts an insert with its required columns.
func NewMemberInsert(seats int32) MemberInsert {
	return MemberInsert{as: []qlx.Assignment{Members.Seats.To(seats)}}
}

// ID sets id.
func (i MemberInsert) ID(v uuid.UUID) MemberInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Members.ID.To(v))
	return i
}

// Tier sets tier.
func (i MemberInsert) Tier(v Tier) MemberInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Members.Tier.To(v))
	return i
}

// Tags sets tags.
func (i MemberInsert) Tags(v []string) MemberInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Members.Tags.To(v))
	return i
}

// Settings sets settings.
func (i MemberInsert) Settings(v qt.Null[qt.JSONB[json.RawMessage]]) MemberInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Members.Settings.To(v))
	return i
}

// Active sets active.
func (i MemberInsert) Active(v bool) MemberInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Members.Active.To(v))
	return i
}

// Score sets score.
func (i MemberInsert) Score(v qt.Null[float64]) MemberInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Members.Score.To(v))
	return i
}

// Period sets period.
func (i MemberInsert) Period(v qt.Range[qt.Timestamptz]) MemberInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Members.Period.To(v))
	return i
}

// JoinedAt sets joined_at.
func (i MemberInsert) JoinedAt(v qt.LocalTime) MemberInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], Members.JoinedAt.To(v))
	return i
}

// Assignments implements qlx.RowAssigner.
func (i MemberInsert) Assignments() []qlx.Assignment { return i.as }

// MemberPatch is a partial update: only the fields that are set are written.
type MemberPatch struct {
	ID       qt.Opt[uuid.UUID]
	Tier     qt.Opt[Tier]
	Seats    qt.Opt[int32]
	Tags     qt.Opt[[]string]
	Settings qt.Opt[qt.Null[qt.JSONB[json.RawMessage]]] `json:"settings,omitzero"`
	Active   qt.Opt[bool]
	Score    qt.Opt[qt.Null[float64]] `json:"score,omitzero"`
	Period   qt.Opt[qt.Range[qt.Timestamptz]]
	JoinedAt qt.Opt[qt.LocalTime]
}

// Assignments implements qlx.RowAssigner.
func (p MemberPatch) Assignments() []qlx.Assignment {
	var as []qlx.Assignment
	if p.ID.Set {
		as = append(as, Members.ID.To(p.ID.V))
	}
	if p.Tier.Set {
		as = append(as, Members.Tier.To(p.Tier.V))
	}
	if p.Seats.Set {
		as = append(as, Members.Seats.To(p.Seats.V))
	}
	if p.Tags.Set {
		as = append(as, Members.Tags.To(p.Tags.V))
	}
	if p.Settings.Set {
		as = append(as, Members.Settings.To(p.Settings.V))
	}
	if p.Active.Set {
		as = append(as, Members.Active.To(p.Active.V))
	}
	if p.Score.Set {
		as = append(as, Members.Score.To(p.Score.V))
	}
	if p.Period.Set {
		as = append(as, Members.Period.To(p.Period.V))
	}
	if p.JoinedAt.Set {
		as = append(as, Members.JoinedAt.To(p.JoinedAt.V))
	}
	return as
}

// MemberTiersT is the view public.member_tiers. MemberTiers.As("x") returns an aliased copy.
type MemberTiersT struct {
	qlx.TableRef
	ID   qlx.Col[uuid.UUID]
	Tier qlx.Col[Tier]
}

func newMemberTiers(alias string) MemberTiersT {
	t := qlx.TableRef{Schema: "public", Name: "member_tiers", Alias: alias}
	return MemberTiersT{
		TableRef: t,
		ID:       qlx.NewCol[uuid.UUID](t, "id"),
		Tier:     qlx.NewCol[Tier](t, "tier"),
	}
}

// MemberTiers is the table symbol.
var MemberTiers = newMemberTiers("")

// As returns the view under an alias, with every column rebound to it.
func (MemberTiersT) As(alias string) MemberTiersT { return newMemberTiers(alias) }

// MemberTier is one row of public.member_tiers, for scanning by column name.
type MemberTier struct {
	ID   uuid.UUID `db:"id"`
	Tier Tier      `db:"tier"`
}

// All lists every column in table order, for SELECT; scan the rows into MemberTier.
func (t MemberTiersT) All() []qlx.Selectable {
	return []qlx.Selectable{t.ID, t.Tier}
}

// ReturningAll lists every column in table order, for RETURNING; scan the rows into MemberTier.
func (t MemberTiersT) ReturningAll() []qlx.ReturningItem {
	return []qlx.ReturningItem{t.ID, t.Tier}
}

// ScanTargets implements pgxexec.Scannable: pointers to the fields in the
// order of MemberTiersT.All(), so rows scan without reflection.
func (r *MemberTier) ScanTargets() []any {
	return []any{&r.ID, &r.Tier}
}

// MemberTierInsert is a row to insert. Build it with NewMemberTierInsert, which takes the columns
// that have no default, then chain setters for the rest. For DTOs carrying
// qt.Opt fields, SQL expressions (ToX), or symmetric bulk inserts, prefer
// InsertInto(...).Row(...) or qlx.RowValues(...).
type MemberTierInsert struct{ as []qlx.Assignment }

// NewMemberTierInsert starts an insert with its required columns.
func NewMemberTierInsert() MemberTierInsert {
	return MemberTierInsert{as: []qlx.Assignment{}}
}

// ID sets id.
func (i MemberTierInsert) ID(v uuid.UUID) MemberTierInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], MemberTiers.ID.To(v))
	return i
}

// Tier sets tier.
func (i MemberTierInsert) Tier(v Tier) MemberTierInsert {
	i.as = append(i.as[:len(i.as):len(i.as)], MemberTiers.Tier.To(v))
	return i
}

// Assignments implements qlx.RowAssigner.
func (i MemberTierInsert) Assignments() []qlx.Assignment { return i.as }

// MemberTierPatch is a partial update: only the fields that are set are written.
type MemberTierPatch struct {
	ID   qt.Opt[uuid.UUID]
	Tier qt.Opt[Tier]
}

// Assignments implements qlx.RowAssigner.
func (p MemberTierPatch) Assignments() []qlx.Assignment {
	var as []qlx.Assignment
	if p.ID.Set {
		as = append(as, MemberTiers.ID.To(p.ID.V))
	}
	if p.Tier.Set {
		as = append(as, MemberTiers.Tier.To(p.Tier.V))
	}
	return as
}

// AddSeats calls public.add_seats. It is STRICT (NULL input gives NULL), but the result may still be NULL.
func AddSeats(a qlx.Operand[int32], b qlx.Operand[int32]) qlx.Expr[qt.Null[int32]] {
	return qlx.FuncCall[qt.Null[int32]]("public", "add_seats", qlx.Arg(a), qlx.Arg(b))
}

// RefreshStats is the procedure public.refresh_stats.
func RefreshStats(n qlx.Operand[int32]) qlx.Command {
	return qlx.Call(qlx.Procedure{Schema: "public", Name: "refresh_stats"}, qlx.Arg(n))
}
