/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// seedTestTx opens a transaction on the database of a node (IBAX_TEST_DSN) that the test rolls
// back, with the parameters of the database put back after it
func seedTestTx(t *testing.T) (*gorm.DB, *sqldb.DbTransaction) {
	dsn := os.Getenv("IBAX_TEST_DSN")
	if dsn == "" {
		t.Skip("IBAX_TEST_DSN names no database of a node")
	}
	conn, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	tx := conn.Begin()
	require.NoError(t, tx.Error)
	saved := sqldb.DBConn
	sqldb.DBConn = tx
	t.Cleanup(func() {
		sqldb.DBConn = saved
		tx.Rollback()
		back := conn.Begin()
		syspar.SysUpdate(sqldb.NewDbTransaction(back))
		back.Rollback()
	})
	crypto.InitAsymAlgo(crypto.AsymAlgo_MLDSA65.String())
	crypto.InitHashAlgo(crypto.HashAlgo_SHA256.String())
	InitVM()
	return tx, sqldb.NewDbTransaction(tx)
}

// TestPlatformParamExecutorParameter sets platform_param_executor as @1UpdatePlatformParam does
// (seed hardening design S4, S8): once, to the full name of a deployed contract of ecosystem 1.
func TestPlatformParamExecutorParameter(t *testing.T) {
	tx, dbTx := seedTestTx(t)
	require.NoError(t, LoadContracts())
	// a database of a seed before this parameter: the row as the seed writes it
	require.NoError(t, tx.Exec(`INSERT INTO "1_platform_parameters" (id, name, value, conditions)
		SELECT max(id) + 1, 'platform_param_executor', '', 'ContractAccess("@1UpdatePlatformParam")' FROM "1_platform_parameters"
		HAVING NOT EXISTS (SELECT 1 FROM "1_platform_parameters" WHERE name = 'platform_param_executor')`).Error)
	require.NoError(t, tx.Exec(`UPDATE "1_platform_parameters" SET value = '' WHERE name = 'platform_param_executor'`).Error)
	require.NoError(t, syspar.SysUpdate(dbTx))

	sc := &SmartContract{
		DbTransaction: dbTx,
		Key:           &sqldb.Key{},
		VM:            script.GetVM(),
		BlockHeader:   &types.BlockHeader{BlockId: 1},
		TxContract:    &Contract{Name: "@1UpdatePlatformParam", StackCont: []any{"@1UpdatePlatformParam"}},
		TxSmart:       &types.SmartTransaction{Header: &types.Header{EcosystemID: 1}},
	}
	stored := func() string {
		var v string
		require.NoError(t, tx.Raw(`SELECT value FROM "1_platform_parameters" WHERE name = 'platform_param_executor'`).Scan(&v).Error)
		return v
	}
	for _, value := range []string{"MainCondition", "@2MainCondition", "@1NoSuchContract", "@1", " @1MainCondition",
		"@10MainCondition", "@11MainCondition", "@01MainCondition", "@1Main Condition"} {
		_, err := UpdatePlatformParam(sc, syspar.PlatformParamExecutor, value, "")
		require.ErrorIs(t, err, errExecutorName, value)
	}
	require.Equal(t, "", stored(), "a refused value is not written")

	_, err := UpdatePlatformParam(sc, syspar.PlatformParamExecutor, "@1MainCondition", "")
	require.NoError(t, err)
	require.Equal(t, "@1MainCondition", syspar.SysString(syspar.PlatformParamExecutor))

	for _, value := range []string{"@1NewUser", "@1MainCondition"} {
		_, err = UpdatePlatformParam(sc, syspar.PlatformParamExecutor, value, "")
		require.ErrorIs(t, err, errExecutorSet, value)
	}
	require.Equal(t, "@1MainCondition", stored(), "set once")
}

// TestCheckPlatformParamExecutor: from empty only, to a full deployed name of ecosystem 1
func TestCheckPlatformParamExecutor(t *testing.T) {
	deployed := func(name string) bool { return name == "@1A" }
	require.NoError(t, checkPlatformParamExecutor("", "@1A", deployed))
	for _, value := range []string{"A", "@1", "@2A", "@1B", "@1A ", " @1A", "@1A,@1A"} {
		require.ErrorIs(t, checkPlatformParamExecutor("", value, deployed), errExecutorName, value)
	}
	require.ErrorIs(t, checkPlatformParamExecutor("@1A", "@1A", deployed), errExecutorSet)
	require.ErrorIs(t, checkPlatformParamExecutor("@1A", "@1B", deployed), errExecutorSet)
	// a contract of ecosystem 10 is deployed under @10Foo, and VMGetContract(vm, "@10Foo", 1)
	// finds it: the name itself must be of ecosystem 1
	everything := func(string) bool { return true }
	for _, value := range []string{"@10Foo", "@11X", "@1", "@01Foo", "@1 Foo", "@1Foo Bar", " @1Foo", "@1Foo ", "@1\tFoo"} {
		require.ErrorIs(t, checkPlatformParamExecutor("", value, everything), errExecutorName, value)
	}
	require.NoError(t, checkPlatformParamExecutor("", "@1Foo", everything))
}

// TestBadBlockReport writes 1_bad_blocks as @1NewBadBlock does (seed hardening design S9-S11):
// only a transaction signed with a node's key, about that node as the reporter
func TestBadBlockReport(t *testing.T) {
	_, dbTx := seedTestTx(t)
	const nodeA, nodeB, account = int64(-1111), int64(-2222), int64(-3333)
	sc := func(signedBy int64) *SmartContract {
		return &SmartContract{
			DbTransaction: dbTx,
			Key:           &sqldb.Key{},
			VM:            script.GetVM(),
			BlockHeader:   &types.BlockHeader{BlockId: 1},
			TxContract:    &Contract{Name: "@1NewBadBlock", StackCont: []any{"@1NewBadBlock"}},
			TxSmart:       &types.SmartTransaction{Header: &types.Header{EcosystemID: 1, KeyID: account}, SignedBy: signedBy},
		}
	}
	report := func(consumer int64) *types.Map {
		return types.LoadMap(map[string]any{"producer_node_id": int64(-4444), "consumer_node_id": consumer,
			"block_id": int64(1), "timestamp block_time": int64(1), "reason": "probe"})
	}
	_, _, err := DBInsert(sc(0), "@1bad_blocks", report(account))
	require.ErrorIs(t, err, errBadBlockNode, "an ordinary account")
	_, _, err = DBInsert(sc(0), "@1bad_blocks", report(nodeA))
	require.ErrorIs(t, err, errBadBlockNode, "an ordinary account naming a node")
	_, _, err = DBInsert(sc(nodeA), "@1bad_blocks", report(nodeB))
	require.ErrorIs(t, err, errBadBlockNode, "node A reporting as node B")
	_, _, err = DBInsert(sc(nodeA), "@1bad_blocks", report(nodeA))
	require.NoError(t, err, "node A reporting as itself")
}

// TestCheckBadBlockReport: other tables are not touched; the reporter column decides
func TestCheckBadBlockReport(t *testing.T) {
	sc := &SmartContract{TxSmart: &types.SmartTransaction{Header: &types.Header{}, SignedBy: 7}}
	require.NoError(t, sc.checkBadBlockReport("1_keys", []string{"id"}, []any{int64(1)}))
	require.NoError(t, sc.checkBadBlockReport("1_bad_blocks", []string{"producer_node_id", "consumer_node_id"}, []any{int64(1), int64(7)}))
	require.NoError(t, sc.checkBadBlockReport("1_bad_blocks", []string{"consumer_node_id"}, []any{"7"}))
	require.ErrorIs(t, sc.checkBadBlockReport("1_bad_blocks", []string{"producer_node_id"}, []any{int64(7)}), errBadBlockNode)
	require.ErrorIs(t, sc.checkBadBlockReport("1_bad_blocks", []string{"consumer_node_id"}, []any{int64(8)}), errBadBlockNode)
	sc.TxSmart.SignedBy = 0
	require.ErrorIs(t, sc.checkBadBlockReport("1_bad_blocks", []string{"consumer_node_id"}, []any{int64(0)}), errBadBlockNode)
}
