// Window functions in DISTINCT ON are accepted across PostgreSQL 16+ (run
// with -targets=16 by TestDistinctOnWindowTargets).
package distinctwin

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

func use(...any) {}

func windows(doc q.Operand[qt.RawJSON]) {
	use(q.Select(Users.ID).From(Users).DistinctOn(q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc())))) // fine
	use(q.Select(Users.ID).From(Users).DistinctOn(Users.ID))                                               // fine
	use(q.JSONSerializeBytea(doc))                                                                         // want `V009 JSONSerializeBytea requires PostgreSQL 17`
}
