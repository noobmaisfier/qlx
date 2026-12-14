package scoped

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

func use(...any) {}

func f() {
	// Scoped ignore suppresses only V002, not V006 on the same statement.
	//qlx:ignore V002 intentional unbounded update
	use(q.Update(Users).Set(Users.Balance.ToX(Orders.Total))) // want `V006`

	// Scoped ignore suppresses both listed codes.
	//qlx:ignore V002,V006 both intentional
	use(q.Update(Users).Set(Users.Balance.ToX(Orders.Total)))

	// Unused ignore triggers V034.
	//qlx:ignore V002 never triggered here // want `V034`
	use(q.Select(Users.ID).From(Users))

	// V009-only ignore is exempt from V034 (may apply to another -targets).
	//qlx:ignore V009 tested on pg16 elsewhere
	use(q.Select(Users.ID).From(Users))
}
