/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package sqldb

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestHasFeeGrantsInBlock: whether a wallet has grants is read in the state of the block, by a view
// run in parallel without running it in order. A view that read a wallet without grants does not
// hold once a transaction before it committed a grant of the wallet, and a view after the commit
// reads the grant; a reader of another wallet holds.
func TestHasFeeGrantsInBlock(t *testing.T) {
	dsn := os.Getenv("IBAX_TEST_DSN")
	if dsn == "" {
		t.Skip("IBAX_TEST_DSN names no database of a node")
	}
	const wallet, other, account = -7101, -7102, -7103
	db, err := openDB(dsn, nil)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: db}), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, registerStatementCount(gdb))
	require.NoError(t, registerTxCache(gdb))
	saved := DBConn
	DBConn = gdb
	t.Cleanup(func() { DBConn = saved })
	tx := gdb.Begin()
	require.NoError(t, tx.Error)
	t.Cleanup(func() { tx.Rollback() })
	st, err := NewBlockState(NewDbTransaction(tx), []string{""})
	require.NoError(t, err)
	t.Cleanup(st.End)
	// the connection of a worker, of the driver of the state
	pconn, err := db.Conn(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { pconn.Close() })

	has := func(v *TxView, w int64) bool {
		t.Helper()
		ok, err := HasFeeGrants(v.Transaction(), w)
		require.NoError(t, err, v.reason)
		return ok
	}
	reader := st.NewParallelView(1, "", pconn)
	require.False(t, has(reader, wallet))
	bystander := st.NewParallelView(2, "", pconn)
	require.False(t, has(bystander, other))
	// the reads are of the state, not a reason to run in order
	require.False(t, reader.needsOrder, reader.reason)
	require.False(t, bystander.needsOrder, bystander.reason)

	writer := st.NewOrderedView(0, "")
	wtx := writer.Transaction()
	require.NoError(t, wtx.Savepoint("run"))
	require.NoError(t, wtx.conn.Exec(`INSERT INTO "1_fee_grants" (id, payer, identity, account) VALUES (?, ?, '', ?)`,
		int64(9_000_000_101), wallet, account).Error)
	require.True(t, has(writer, wallet))
	require.False(t, writer.Restart())
	st.Commit(0, writer)

	require.False(t, st.Holds(reader), "the reader of the wallet ran before its grant")
	require.True(t, st.Holds(bystander), "the reader of another wallet")
	again := st.NewParallelView(1, "", pconn)
	require.True(t, has(again, wallet))
	require.True(t, st.Holds(again))
}
