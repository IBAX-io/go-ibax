/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package sqldb

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// parentReads are the reads of the tests of the parent: by the primary key, by the unique key, by
// a condition and of the highest id
type parentReads struct {
	V1    string
	Has2  []int64
	Id6   []int64
	ByK3  []int64
	ByK3x []int64
	ByA   []int64
	Max   int64
}

func readParent(t *testing.T, st *BlockState, i int) parentReads {
	v := st.NewOrderedView(i, "")
	c := v.Transaction().conn
	var r parentReads
	require.NoError(t, c.Raw(`SELECT v FROM "parent_t" WHERE id = ?`, 1).Scan(&r.V1).Error)
	require.NoError(t, c.Raw(`SELECT id FROM "parent_t" WHERE id = ?`, 2).Scan(&r.Has2).Error)
	require.NoError(t, c.Raw(`SELECT id FROM "parent_t" WHERE id = ?`, 6).Scan(&r.Id6).Error)
	require.NoError(t, c.Raw(`SELECT id FROM "parent_t" WHERE k = ?`, "k3").Scan(&r.ByK3).Error)
	require.NoError(t, c.Raw(`SELECT id FROM "parent_t" WHERE k = ?`, "k3x").Scan(&r.ByK3x).Error)
	require.NoError(t, c.Raw(`SELECT id FROM "parent_t" WHERE v = ? ORDER BY id`, "a").Scan(&r.ByA).Error)
	require.NoError(t, c.Raw(`SELECT id FROM "parent_t" ORDER BY id DESC LIMIT 1`).Scan(&r.Max).Error)
	require.False(t, v.Restart())
	return r
}

// parentChain makes the table of the tests and a block N that changed it in its state and has
// not committed: N updated row 1, deleted row 2, moved the unique key of row 3 and inserted row 6
func parentChain(t *testing.T) (gdb *gorm.DB, tx1 *gorm.DB, st1 *BlockState, p *Pending) {
	dsn := os.Getenv("IBAX_TEST_DSN")
	if dsn == "" {
		t.Skip("IBAX_TEST_DSN names no database of a node")
	}
	ctx := context.Background()
	plain := testConn(t)
	for _, q := range []string{
		`DROP TABLE IF EXISTS parent_t`,
		`CREATE TABLE parent_t (id bigint PRIMARY KEY, k text NOT NULL, v text NOT NULL DEFAULT '', UNIQUE (k))`,
		`INSERT INTO parent_t (id, k, v) SELECT i, 'k' || i, 'a' FROM generate_series(1, 5) i`,
	} {
		_, err := plain.ExecContext(ctx, q)
		require.NoError(t, err)
	}
	t.Cleanup(func() { plain.ExecContext(ctx, `DROP TABLE IF EXISTS parent_t`) })
	bumpSchema()

	db, err := openDB(dsn, nil)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	gdb, err = gorm.Open(postgres.New(postgres.Config{Conn: db}), &gorm.Config{})
	require.NoError(t, err)
	tx1 = gdb.Begin()
	require.NoError(t, tx1.Error)
	t.Cleanup(func() { tx1.Rollback() })
	st1, err = NewBlockState(NewDbTransaction(tx1), []string{""})
	require.NoError(t, err)
	st1.SetHeight(10)

	v := st1.NewOrderedView(0, "")
	c := v.Transaction().conn
	var max int64
	require.NoError(t, c.Raw(`SELECT id FROM "parent_t" ORDER BY id DESC LIMIT 1`).Scan(&max).Error)
	require.Equal(t, int64(5), max)
	require.NoError(t, c.Exec(`UPDATE "parent_t" SET v = 'n' WHERE id = 1`).Error)
	require.NoError(t, c.Exec(`DELETE FROM "parent_t" WHERE id = 2`).Error)
	require.NoError(t, c.Exec(`UPDATE "parent_t" SET k = 'k3x' WHERE id = 3`).Error)
	require.NoError(t, c.Exec(`INSERT INTO "parent_t" (id, k, v) VALUES (6, 'k6', 'a')`).Error)
	require.False(t, v.Restart())
	st1.Commit(0, v)
	p, err = st1.Pending()
	require.NoError(t, err)
	require.False(t, p.Exclusive())
	require.True(t, p.Touches("parent_t"))
	return gdb, tx1, st1, p
}

// commitParent writes the state of N, commits it and tells the next block
func commitParent(t *testing.T, tx1 *gorm.DB, st1 *BlockState, p *Pending) {
	require.NoError(t, st1.Flush())
	st1.End()
	require.NoError(t, tx1.Commit().Error)
	p.Done(nil)
}

// within runs f, failing the test when it waits on the parent longer than five seconds
func within(t *testing.T, f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the read waited for the parent")
	}
}

// TestParentOverlay checks the state of a block N+1 reads through the state of N, which has not
// committed, the rows N changed: by the primary key, by a unique key a row of N moved, rows N
// deleted, rows by a condition and the highest id, without waiting for N; the same rows once N
// committed in the middle of N+1, and as a block reads them after N without a parent. What N+1
// writes after it lands in PostgreSQL over what N wrote.
func TestParentOverlay(t *testing.T) {
	gdb, tx1, st1, p := parentChain(t)
	want := parentReads{V1: "n", Id6: []int64{6}, ByK3x: []int64{3}, ByA: []int64{3, 4, 5, 6}, Max: 6}

	tx2 := gdb.Begin()
	require.NoError(t, tx2.Error)
	t.Cleanup(func() { tx2.Rollback() })
	st2, err := NewBlockState(NewDbTransaction(tx2), []string{"", "", ""})
	require.NoError(t, err)
	st2.SetParent(p)
	st2.SetHeight(11)

	var pending parentReads
	within(t, func() { pending = readParent(t, st2, 0) })
	require.Equal(t, want, normReads(pending))

	// N+1 writes rows N changed and a row of the next id, while N has not committed
	within(t, func() {
		v := st2.NewOrderedView(1, "")
		c := v.Transaction().conn
		require.NoError(t, c.Exec(`UPDATE "parent_t" SET v = 'm' WHERE id = 6`).Error)
		require.NoError(t, c.Exec(`UPDATE "parent_t" SET v = 'o' WHERE id = 1`).Error)
		require.NoError(t, c.Exec(`INSERT INTO "parent_t" (id, k, v) VALUES (7, 'k3', 'a')`).Error)
		require.False(t, v.Restart())
		st2.Commit(1, v)
	})

	// N commits in the middle of N+1: N+1 reads what it read before, with its own writes
	commitParent(t, tx1, st1, p)
	after := normReads(readParent(t, st2, 2))
	require.Equal(t, parentReads{V1: "o", Id6: []int64{6}, ByK3: []int64{7}, ByK3x: []int64{3}, ByA: []int64{3, 4, 5, 7}, Max: 7}, after)

	// a block after N without a parent reads what N+1 read before its own writes
	tx3 := gdb.Begin()
	require.NoError(t, tx3.Error)
	st3, err := NewBlockState(NewDbTransaction(tx3), []string{""})
	require.NoError(t, err)
	require.Equal(t, want, normReads(readParent(t, st3, 0)))
	st3.End()
	require.NoError(t, tx3.Rollback().Error)

	// what N+1 writes lands over what N wrote
	require.NoError(t, st2.Flush())
	st2.End()
	require.NoError(t, tx2.Commit().Error)
	type row struct {
		ID   int64
		K, V string
	}
	var rows []row
	require.NoError(t, gdb.Raw(`SELECT id, k, v FROM "parent_t" ORDER BY id`).Scan(&rows).Error)
	require.Equal(t, []row{{1, "k1", "o"}, {3, "k3x", "a"}, {4, "k4", "a"}, {5, "k5", "a"}, {6, "k6", "m"}, {7, "k3", "a"}}, rows)
}

// normReads makes empty reads nil, as require.Equal tells nil from empty
func normReads(r parentReads) parentReads {
	for _, s := range []*[]int64{&r.Has2, &r.Id6, &r.ByK3, &r.ByK3x, &r.ByA} {
		if len(*s) == 0 {
			*s = nil
		}
	}
	return r
}

// TestParentStatementWaits checks a statement N+1 runs in PostgreSQL on a table N changed waits
// until N committed, and reads what N wrote then; one on a table N did not touch does not wait
func TestParentStatementWaits(t *testing.T) {
	gdb, tx1, st1, p := parentChain(t)
	ctx := context.Background()
	plain := testConn(t)
	for _, q := range []string{
		`DROP TABLE IF EXISTS parent_u`,
		`CREATE TABLE parent_u (id bigint PRIMARY KEY, v text NOT NULL DEFAULT '')`,
		`INSERT INTO parent_u (id, v) VALUES (1, 'x')`,
	} {
		_, err := plain.ExecContext(ctx, q)
		require.NoError(t, err)
	}
	t.Cleanup(func() { plain.ExecContext(ctx, `DROP TABLE IF EXISTS parent_u`) })
	bumpSchema()

	tx2 := gdb.Begin()
	require.NoError(t, tx2.Error)
	t.Cleanup(func() { tx2.Rollback() })
	st2, err := NewBlockState(NewDbTransaction(tx2), []string{"", ""})
	require.NoError(t, err)
	st2.SetParent(p)
	st2.SetHeight(11)

	// a read the state does not run, of a table N did not touch
	within(t, func() {
		v := st2.NewOrderedView(0, "")
		var ids []int64
		require.NoError(t, v.Transaction().conn.Raw(`SELECT id FROM "parent_u" WHERE lower(v) = 'x'`).Scan(&ids).Error)
		require.Equal(t, []int64{1}, ids)
		require.False(t, v.Restart())
		st2.Commit(0, v)
	})

	// one of the table N changed waits for N
	got := make(chan []int64, 1)
	go func() {
		v := st2.NewOrderedView(1, "")
		var ids []int64
		err := v.Transaction().conn.Raw(`SELECT id FROM "parent_t" WHERE lower(v) = 'n' ORDER BY id`).Scan(&ids).Error
		if err != nil || v.Restart() {
			got <- nil
			return
		}
		got <- ids
	}()
	select {
	case ids := <-got:
		t.Fatalf("the statement did not wait for the parent: %v", ids)
	case <-time.After(300 * time.Millisecond):
	}
	commitParent(t, tx1, st1, p)
	select {
	case ids := <-got:
		require.Equal(t, []int64{1}, ids)
	case <-time.After(5 * time.Second):
		t.Fatal("the statement waits after the parent committed")
	}
}

// TestParentFailed checks a read that waits for a parent whose end failed fails with
// ErrParentFailed
func TestParentFailed(t *testing.T) {
	p := &Pending{st: &BlockState{}, done: make(chan struct{})}
	require.False(t, p.Committed())
	p.Done(context.Canceled)
	require.False(t, p.Committed())
	require.ErrorIs(t, p.Wait(), ErrParentFailed)
	require.ErrorIs(t, p.Wait(), context.Canceled)
	// the first end counts
	p.Done(nil)
	require.ErrorIs(t, p.Wait(), ErrParentFailed)
	var none *Pending
	require.NoError(t, none.WaitFor("test", "parent_t"))
}

// TestParentOutputs checks the outputs N+1 reads of PostgreSQL through N: those N spent are gone,
// those N made are there, in the order of GetTxOutputs, whether PostgreSQL has N or not
func TestParentOutputs(t *testing.T) {
	const height = 10
	out := func(hash string, key, block int64) SpentInfo {
		return SpentInfo{OutputTxHash: []byte(hash), OutputKeyId: key, BlockId: block, Ecosystem: 1}
	}
	a, b, c := out("a", 1, 3), out("b", 1, 4), out("c", 2, 5)
	// N spent b, made d for key 1 and e for key 2, and made and spent f
	spentB := b
	spentB.InputTxHash, spentB.SpentBlock = []byte("tx"), height
	d, e := out("d", 1, height), out("e", 2, height)
	f := out("f", 1, height)
	f.InputTxHash, f.SpentBlock = []byte("tx2"), height
	st := &BlockState{height: height, outputs: map[KeyUTXO][]SpentInfo{
		{Ecosystem: 1, KeyId: 1}: {a, spentB, d, f},
		{Ecosystem: 1, KeyId: 2}: {c, e},
	}}
	p := &Pending{st: st, done: make(chan struct{})}
	want := []SpentInfo{a, d, c, e}

	// PostgreSQL before N: a, b, c
	require.Equal(t, want, p.Outputs([]SpentInfo{a, b, c}, []int64{1, 2}))
	// PostgreSQL after N: a, c, d, e in the order of the query
	require.Equal(t, want, p.Outputs([]SpentInfo{a, d, c, e}, []int64{1, 2}))
	// an account not asked for
	require.Equal(t, []SpentInfo{c, e}, p.Outputs([]SpentInfo{c}, []int64{2}))
}
