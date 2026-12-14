package app

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

var A = q.Register("a", q.Select(Users.ID).From(Users))        // want A:"select id"
var EmptyName = q.Register("", q.Select(Users.ID).From(Users)) // want EmptyName:"select id" `V003 Register with an empty name panics`
var B = q.Register("a", q.Select(Orders.ID).From(Orders))      // want B:"select id" `V003 statement name "a" is already registered`

func discard() {
	s := q.Select(Users.ID).From(Users)
	s.Where(Users.ID.Eq(1)) // want `V001`
	_ = s
}

func render(s q.Statement) {
	q.Render(q.Dialect{}, s)        // want `V004`
	_, _ = q.Render(q.Dialect{}, s) // want `V004`
	q.Render(q.Dialect{}, s)        //qlx:ignore fixture exercises suppression
	/* want `V010` */        //qlx:ignore
	q.Render(q.Dialect{}, s) // want `V004`
}

var scopeBad = q.Select(Users.ID, Orders.ID).From(Users) // want `V006 column Orders.ID`

var scopeOK = q.Select(Users.ID, Orders.ID).From(Users).Join(Orders).On(Orders.UserID.EqX(Users.ID))

// Only() is the same table for scope: its columns resolve, others still don't.
var scopeOnlyBad = q.Select(Orders.ID).From(Users.Only()) // want `V006 column Orders.ID`

var scopeOnlyOK = q.Select(Users.ID).From(Users.Only())

// Only() also resolves in an UPDATE target (otherwise the scope would be
// unknown and V006 silently skipped).
var onlyUpdateBad = q.Update(Users.Only()).Set(Users.Balance.To(1)).Where(Orders.ID.Eq(1)) // want `V006 column Orders.ID`

// A variable holding Users.Only() (type TableRef) is Users for scope.
func onlyVarScope() {
	usersOnly := Users.Only()
	use(q.Select(Users.ID).From(usersOnly))  // fine
	use(q.Select(Orders.ID).From(usersOnly)) // want `V006 column Orders.ID`
}

// An inline TableSample is its table for scope.
var sampleBad = q.Select(Orders.ID).From(Users.TableSample(q.System(10))) // want `V006 column Orders.ID`

var sampleOK = q.Select(Users.ID).From(Users.TableSample(q.System(10)))

func use(...any) {}

var groupBad = q.Select(Users.Tier, q.CountAll()).From(Users) // want `V007`

var groupBadMaxN = q.Select(Users.Nickname, q.MaxN(Users.Nickname)).From(Users) // want `V007 column Users.Nickname is selected next to an aggregate but the query has no GroupBy`

var groupBadMinN = q.Select(Users.Nickname, q.MinN(Users.Nickname)).From(Users) // want `V007 column Users.Nickname is selected next to an aggregate but the query has no GroupBy`

var groupOK = q.Select(Users.Tier, q.CountAll()).From(Users).GroupBy(Users.Tier)

var insBad = q.InsertInto(Users).Row(Users.Balance.To(1)) // want `V008 INSERT INTO users does not set required column\(s\) email`

// Parentheses around intermediate builder links still track the chain and GroupBy.
var parenGroupOK = (q.Select(Users.Tier, q.CountAll())).From(Users).GroupBy(Users.Tier)
var parenGroupBad = (q.Select(Users.Tier, q.CountAll())).From(Users) // want `V007`
