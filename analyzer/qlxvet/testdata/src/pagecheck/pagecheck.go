// Cursor pagination (V032, V033).
package pagecheck

import (
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qpage"
	"github.com/noobmaisfier/qlx/qt"
	"testdata/src/pgxexec"
)

type Row struct {
	ID        int64     `db:"id"`
	CreatedAt time.Time `db:"created_at"`
}

var ok = qpage.Sorts[Row](
	qpage.Sort("created", qpage.Desc(Users.CreatedAt)),
	qpage.Tiebreak(qpage.Desc(Users.ID)),
)

var noTiebreak = qpage.Sorts[Row](qpage.Sort("created", qpage.Desc(Users.CreatedAt))) // want `V033 qpage.Sorts without a Tiebreak`

// An empty Tiebreak() adds no key: it does not make the order total.
var emptyTiebreak = qpage.Sorts[Row](qpage.Sort("created", qpage.Desc(Users.CreatedAt)), qpage.Tiebreak()) // want `V033 qpage.Sorts without a Tiebreak`

// A later Tiebreak with a key is enough; the empty one before it is harmless.
var emptyThenReal = qpage.Sorts[Row](qpage.Sort("created", qpage.Desc(Users.CreatedAt)), qpage.Tiebreak(), qpage.Tiebreak(qpage.Desc(Users.ID)))

//qlx:ignore the only sort ends with the primary key
var ignored = qpage.Sorts[Row](qpage.Sort("id", qpage.Asc(Users.ID)))

var opts = []qpage.Option{qpage.Sort("created", qpage.Desc(Users.CreatedAt)), qpage.Tiebreak(qpage.Desc(Users.ID))}

var spread = qpage.Sorts[Row](opts...) // the options are not readable here: no finding

func helperOption() qpage.Option { return qpage.Tiebreak(qpage.Desc(Users.ID)) }

// A helper call may build the tiebreak: silent, like a variable option.
var helperTiebreak = qpage.Sorts[Row](qpage.Sort("created", qpage.Desc(Users.CreatedAt)), helperOption())

func list(c *pgxexec.Client, tx *pgxexec.Tx, w qpage.Window) {
	c.Page(nil, q.Select(Users.ID, Users.CreatedAt).From(Users), ok, nil)
	c.Page(nil, q.Select(Users.ID, Users.CreatedAt).From(Users).Where(Users.Tier.Eq("pro")), ok, nil)

	c.Page(nil, q.Select(Users.ID, Users.CreatedAt).From(Users).OrderBy(Users.ID.Asc()), ok, nil) // want `V032 OrderBy on the SELECT given to Page`
	tx.Page(nil, q.Select(Users.ID, Users.CreatedAt).From(Users).Limit(10), ok, nil)              // want `V032 Limit on the SELECT given to Page`
	c.Page(nil, q.Select(Users.ID, Users.CreatedAt).From(Users).Offset(10), ok, nil)              // want `V032 Offset on the SELECT given to Page`

	_, _ = w.Apply(q.Select(Users.ID, Users.CreatedAt).From(Users))
	_, _ = w.Apply(q.Select(Users.ID, Users.CreatedAt).From(Users).OrderBy(Users.ID.Asc())) // want `V032 OrderBy on the SELECT given to Apply`

	//qlx:ignore a fixed order is wanted here
	c.Page(nil, q.Select(Users.ID, Users.CreatedAt).From(Users).OrderBy(Users.ID.Asc()), ok, nil)

	base := q.Select(Users.ID, Users.CreatedAt).From(Users).OrderBy(Users.ID.Asc())
	c.Page(nil, base, ok, nil) // want `V032 OrderBy on the SELECT given to Page`

	c.Page(nil, limitedBase(), ok, nil) // want `V032 Limit on the SELECT given to Page`
}

func limitedBase() q.SelectQuery {
	return q.Select(Users.ID, Users.CreatedAt).From(Users).Limit(3)
}

type nullableKeyRow struct {
	ID       int64           `db:"id"`
	Nickname qt.Null[string] `db:"nickname"`
}

type dupRow struct {
	A int64 `db:"id"`
	B int64 `db:"id"`
}

var (
	dupTiebreak = qpage.Sorts[Row](qpage.Sort("created", qpage.Asc(Users.CreatedAt)), qpage.Tiebreak(qpage.Desc(Users.ID), qpage.Asc(Users.ID))) // want `V033 qpage.Tiebreak: column Users.ID is a key twice`
	dupSortKey  = qpage.Sorts[Row](qpage.Sort("id", qpage.Asc(Users.ID), qpage.Desc(Users.ID)), qpage.Tiebreak(qpage.Asc(Users.ID)))             // want `V033 qpage.Sort: column Users.ID is a key twice`
	nullKey     = qpage.Sorts[nullableKeyRow](qpage.Sort("nick", qpage.Asc(Users.Nickname)), qpage.Tiebreak(qpage.Asc(Users.ID)))                // want `V033 key Users.Nickname is nullable`
	dupFields   = qpage.Sorts[dupRow](qpage.Sort("id", qpage.Asc(Users.ID)), qpage.Tiebreak(qpage.Asc(Users.ID)))                                // want `V033 qpage.Sorts row type`
)
