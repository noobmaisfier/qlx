// Window functions in DISTINCT ON below PostgreSQL 18 (run with
// -targets=17 by TestDistinctOnWindowTargets).
package distinctwin

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

func use(...any) {}

func windows() {
	use(q.Select(Users.ID).From(Users).DistinctOn(q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc())))) // want `V009 window functions in DISTINCT ON requires PostgreSQL 18 but the targets include 17`
	use(q.Select(Users.ID).From(Users).DistinctOn(Users.ID))                                               // fine
}
