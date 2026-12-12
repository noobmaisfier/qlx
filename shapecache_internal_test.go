package qlx

import (
	"strings"
	"testing"
)

// textStmt renders fixed text with one argument; the text is the shape.
type textStmt struct{ sql string }

func (s textStmt) render(b *builder) {
	b.write(s.sql)
	b.write(" ")
	b.arg(1)
}

func lookup(c *ShapeCache, s Statement, d Dialect) (*shapeEntry, shapeKey) {
	hb := &builder{hash: true, version: d.version(), h1: hashSeed1, h2: hashSeed2}
	s.render(hb)
	key := shapeKey{hb.version, hb.h1, hb.h2}
	sh := &c.shards[key.h1%shapeShards]
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	return sh.m[key], key
}

// An entry that does not match what the statement renders (a hash collision,
// or anything else) is replaced by the fresh render rather than served or
// left to force a full render forever.
func TestShapeCacheRepairsMismatchedEntry(t *testing.T) {
	c := NewShapeCache(64)
	d := Dialect{Version: PG18}
	st := textStmt{"SELECT x"}
	if _, _, err := c.Resolve(d, st); err != nil {
		t.Fatal(err)
	}
	e, key := lookup(c, st, d)
	if e == nil {
		t.Fatal("not cached")
	}
	sh := &c.shards[key.h1%shapeShards]
	sh.mu.Lock()
	sh.m[key] = &shapeEntry{sql: "SELECT forged", nslots: 7}
	sh.mu.Unlock()

	for i := 0; i < 2; i++ {
		sql, args, err := c.Resolve(d, st)
		if err != nil || !strings.HasPrefix(sql, "SELECT x") || len(args) != 1 {
			t.Fatalf("pass %d: %q %v %v", i, sql, args, err)
		}
	}
	if e, _ := lookup(c, st, d); e == nil || strings.Contains(e.sql, "forged") {
		t.Fatalf("entry not repaired: %+v", e)
	}
	if h := c.Stats().Hits; h != 1 {
		t.Fatalf("hits = %d: the second pass should hit the repaired entry", h)
	}
}

// Second chance: an entry that is hit survives the pressure that evicts
// entries nobody asks for.
func TestShapeCacheKeepsHotEntries(t *testing.T) {
	c := NewShapeCache(shapeShards * 4) // four entries per shard
	d := Dialect{Version: PG18}
	hot := textStmt{"SELECT hot"}
	_, _, _ = c.Resolve(d, hot)
	for i := 0; i < 2000; i++ {
		_, _, _ = c.Resolve(d, hot) // keeps its bit set
		_, _, _ = c.Resolve(d, textStmt{"SELECT cold" + strings.Repeat("x", i%500) + string(rune('a'+i%26))})
	}
	if c.Stats().Evictions == 0 {
		t.Fatal("expected evictions")
	}
	if e, _ := lookup(c, hot, d); e == nil {
		t.Fatal("the hot entry was evicted")
	}
}

func TestShapeCacheSkipsOversizeStatements(t *testing.T) {
	c := NewShapeCache(64)
	d := Dialect{Version: PG18}
	big := textStmt{"SELECT " + strings.Repeat("a", maxCachedSQL)}
	for i := 0; i < 3; i++ {
		sql, _, err := c.Resolve(d, big)
		if err != nil || len(sql) <= maxCachedSQL {
			t.Fatalf("%d %v", len(sql), err)
		}
	}
	s := c.Stats()
	if s.Size != 0 || s.Oversize != 3 {
		t.Fatalf("stats %+v", s)
	}
}

func TestShapeCacheReset(t *testing.T) {
	c := NewShapeCache(64)
	d := Dialect{Version: PG18}
	for _, s := range []string{"SELECT a", "SELECT b"} {
		_, _, _ = c.Resolve(d, textStmt{s})
		_, _, _ = c.Resolve(d, textStmt{s})
	}
	if s := c.Stats(); s.Size != 2 || s.Hits != 2 {
		t.Fatalf("before: %+v", s)
	}
	c.Reset()
	if s := c.Stats(); s != (ShapeStats{}) {
		t.Fatalf("after Reset: %+v", s)
	}
	if _, _, err := c.Resolve(d, textStmt{"SELECT a"}); err != nil || c.Stats().Misses != 1 {
		t.Fatalf("a reset cache must work: %v %+v", err, c.Stats())
	}
}

// Two processes must not hash alike; within one, the seeds are not the
// published constants.
func TestHashSeedsArePerProcess(t *testing.T) {
	if hashSeed1 == 14695981039346656037 || hashSeed2 == 0x9E3779B97F4A7C15 {
		t.Fatal("seeds were not randomized")
	}
}

// Regression: a 7-byte tail packed with its length in the top byte used
// to hash exactly like an 8-byte chunk whose 8th byte is 0x07, so the
// aliases "1234567" and "1234567\x07" collided and the cache served the
// wrong SQL for one of them.
func TestMixTailDoesNotCollideWithFullChunk(t *testing.T) {
	b1 := &builder{hash: true, h1: hashSeed1, h2: hashSeed2}
	b2 := &builder{hash: true, h1: hashSeed1, h2: hashSeed2}
	b1.mix("1234567")
	b2.mix("1234567\x07")
	if b1.h1 == b2.h1 && b1.h2 == b2.h2 {
		t.Fatal("mix collided: 7-byte tail vs 8-byte chunk ending in 0x07")
	}
	// "ab" vs "ab\x00" must differ too.
	b1 = &builder{hash: true, h1: hashSeed1, h2: hashSeed2}
	b2 = &builder{hash: true, h1: hashSeed1, h2: hashSeed2}
	b1.mix("ab")
	b2.mix("ab\x00")
	if b1.h1 == b2.h1 && b1.h2 == b2.h2 {
		t.Fatal("mix collided: trailing zero byte lost")
	}
}

func TestShapeCacheDistinguishesAliasesThatCollided(t *testing.T) {
	tr := TableRef{Schema: "public", Name: "users", PK: []string{"id"}}
	id := NewNumCol[int64](tr, "id")
	q1 := Select(id.As("1234567")).From(tr)
	q2 := Select(id.As("1234567\x07")).From(tr)
	c := NewShapeCache(64)
	d := Dialect{Version: PG18}

	sql1, _, err := c.Resolve(d, q1)
	if err != nil {
		t.Fatal(err)
	}
	sql2, _, err := c.Resolve(d, q2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql1, `"1234567"`) || strings.Contains(sql1, "1234567\x07") {
		t.Errorf("first statement served wrong SQL: %q", sql1)
	}
	if !strings.Contains(sql2, "\"1234567\x07\"") {
		t.Errorf("second statement served wrong SQL: %q", sql2)
	}
	_, k1 := lookup(c, q1, d)
	_, k2 := lookup(c, q2, d)
	if k1 == k2 {
		t.Fatal("shape keys collided")
	}
	// Second pass must hit each entry and still serve its own SQL.
	sql1b, _, err := c.Resolve(d, q1)
	if err != nil || sql1b != sql1 {
		t.Errorf("cached first: %q %v", sql1b, err)
	}
	sql2b, _, err := c.Resolve(d, q2)
	if err != nil || sql2b != sql2 {
		t.Errorf("cached second: %q %v", sql2b, err)
	}
	// Direct mix-level distinction of the two names.
	e1, _ := lookup(c, q1, d)
	e2, _ := lookup(c, q2, d)
	if e1 == nil || e2 == nil || e1.sql != sql1 || e2.sql != sql2 {
		t.Fatalf("entries: %v / %v", e1, e2)
	}
}

func TestMixIntNegative(t *testing.T) {
	b1 := &builder{hash: true, h1: hashSeed1, h2: hashSeed2}
	b2 := &builder{hash: true, h1: hashSeed1, h2: hashSeed2}
	b1.mixInt(-1)
	b2.mixInt(1)
	if b1.h1 == hashSeed1 && b1.h2 == hashSeed2 {
		t.Fatal("mixInt(-1) did not mix any bytes")
	}
	if b1.h1 == b2.h1 && b1.h2 == b2.h2 {
		t.Fatal("mixInt(-1) collided with mixInt(1)")
	}
}
