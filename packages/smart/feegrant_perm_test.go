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

// TestFeeTablesWriters writes the fee tables of B6 (design §4) on the database of a node: only the
// contracts of fee_grant_writers write the grants and the categories, and only when they are the
// contract running; no contract writes the ecosystem wallets or the usage columns of a grant.
func TestFeeTablesWriters(t *testing.T) {
	tx, dbTx := feeTestTx(t)
	require.NoError(t, tx.Exec(`UPDATE "1_platform_parameters" SET value = ' @1FeeGrantProbe, @1FeeCategoryProbe '
		WHERE name = 'fee_grant_writers'`).Error)
	require.NoError(t, syspar.SysUpdate(dbTx))

	sc := func(stack ...any) *SmartContract {
		return &SmartContract{
			DbTransaction: dbTx,
			Key:           &sqldb.Key{},
			VM:            script.GetVM(),
			BlockHeader:   &types.BlockHeader{BlockId: 1},
			TxContract:    &Contract{Name: stack[0].(string), StackCont: stack},
			TxSmart:       &types.SmartTransaction{Header: &types.Header{EcosystemID: 1}},
		}
	}
	grant := func(identity string, account int64) *types.Map {
		return types.LoadMap(map[string]any{"payer": int64(-77), "identity": identity, "account": account,
			"categories": int64(1), "period_seconds": int64(86400), "period_limit": "1000000"})
	}
	with := func(m *types.Map, k string, v any) *types.Map { m.Set(k, v); return m }

	writer := sc("@1FeeGrantProbe")
	_, id, err := DBInsert(writer, "@1fee_grants", grant("person-1", 501))
	require.NoError(t, err, "a writer inserts a grant")
	_, err = DBUpdate(writer, "@1fee_grants", id, types.LoadMap(map[string]any{"account": int64(502), "suspended": int64(1)}))
	require.NoError(t, err, "a writer rebinds and suspends")

	for _, col := range []string{"period", "used", "token_used"} {
		_, _, err = DBInsert(writer, "@1fee_grants", with(grant("person-2", 503), col, int64(1)))
		require.ErrorIs(t, err, errEngineColumn, "insert naming "+col)
		_, err = DBUpdate(writer, "@1fee_grants", id, types.LoadMap(map[string]any{col: int64(0)}))
		require.ErrorIs(t, err, errEngineColumn, "update naming "+col)
	}
	full := sc("@1FeeGrantProbe")
	full.FullAccess = true
	_, _, err = DBInsert(full, "@1fee_grants", with(grant("person-3", 504), "used", int64(0)))
	require.ErrorIs(t, err, errEngineColumn, "full access does not write the usage")

	// the contract running decides: a writer that calls another contract does not lend it the right,
	// a contract that calls a writer does not take it away
	_, _, err = DBInsert(sc("@1FeeGrantProbe", "@1Other"), "@1fee_grants", grant("person-4", 505))
	require.ErrorIs(t, err, errAccessDenied)
	_, _, err = DBInsert(sc("@1Other", "@1FeeGrantProbe"), "@1fee_grants", grant("person-5", 506))
	require.NoError(t, err)

	other := sc("@1Other")
	_, _, err = DBInsert(other, "@1fee_grants", grant("person-6", 507))
	require.ErrorIs(t, err, errAccessDenied, "a contract not named inserts no grant")
	_, err = DBUpdate(other, "@1fee_grants", id, types.LoadMap(map[string]any{"suspended": int64(0)}))
	require.ErrorIs(t, err, errAccessDenied, "a contract not named changes no grant")
	_, err = DBDelete(other, "@1fee_grants", id)
	require.ErrorIs(t, err, errAccessDenied, "a contract not named deletes no grant")

	cat := sc("@1FeeCategoryProbe")
	_, cid, err := DBInsert(cat, "@1fee_categories", types.LoadMap(map[string]any{"contract": int64(9001), "category": int64(3)}))
	require.NoError(t, err, "a writer inserts a category")
	require.NoError(t, tx.Exec(`SAVEPOINT above`).Error)
	_, _, err = DBInsert(cat, "@1fee_categories", types.LoadMap(map[string]any{"contract": int64(9002), "category": int64(63)}))
	require.ErrorContains(t, err, "1_fee_categories_category_check", "category above 62")
	require.NoError(t, tx.Exec(`ROLLBACK TO SAVEPOINT above`).Error)
	_, _, err = DBInsert(other, "@1fee_categories", types.LoadMap(map[string]any{"contract": int64(9003), "category": int64(1)}))
	require.ErrorIs(t, err, errAccessDenied)
	_, err = DBDelete(cat, "@1fee_categories", cid)
	require.NoError(t, err, "a writer deletes a category")

	for _, s := range []*SmartContract{writer, cat, other} {
		_, _, err = DBInsert(s, "@1ecosystem_wallets", types.LoadMap(map[string]any{"ecosystem": int64(2), "id": int64(-5)}))
		require.ErrorIs(t, err, errAccessDenied, "no contract writes the ecosystem wallets")
	}

	_, err = DBDelete(writer, "@1fee_grants", id)
	require.NoError(t, err, "a writer deletes a grant")
}

// feeTestTx opens a transaction on the database of a node that IBAX_TEST_DSN names, rolled back at
// the end of the test with the parameters of the database as they were, and makes it the
// connection of sqldb.
func feeTestTx(t *testing.T) (*gorm.DB, *sqldb.DbTransaction) {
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
		// the parameters of the database as they were
		back := conn.Begin()
		syspar.SysUpdate(sqldb.NewDbTransaction(back))
		back.Rollback()
	})

	crypto.InitAsymAlgo(crypto.AsymAlgo_MLDSA65.String())
	crypto.InitHashAlgo(crypto.HashAlgo_SHA256.String())
	InitVM()
	dbTx := sqldb.NewDbTransaction(tx)
	return tx, dbTx
}

// TestFeeGrantWritersParameter updates fee_grant_writers as @1UpdatePlatformParam does: the
// value names existing contracts of ecosystem 1 by full name, each once.
func TestFeeGrantWritersParameter(t *testing.T) {
	tx, dbTx := feeTestTx(t)
	require.NoError(t, LoadContracts())
	sc := &SmartContract{
		DbTransaction: dbTx,
		Key:           &sqldb.Key{},
		VM:            script.GetVM(),
		BlockHeader:   &types.BlockHeader{BlockId: 1},
		TxContract:    &Contract{Name: "@1UpdatePlatformParam", StackCont: []any{"@1UpdatePlatformParam"}},
		TxSmart:       &types.SmartTransaction{Header: &types.Header{EcosystemID: 1}},
	}
	_, err := UpdatePlatformParam(sc, syspar.FeeGrantWriters, " @1MainCondition, @1NewUser ", "")
	require.NoError(t, err)
	require.True(t, syspar.IsFeeGrantWriter("@1NewUser"))
	for _, value := range []string{"MainCondition", "@2MainCondition", "@1NoSuchContract", "@1MainCondition,",
		"@1MainCondition, @1MainCondition"} {
		_, err = UpdatePlatformParam(sc, syspar.FeeGrantWriters, value, "")
		require.Error(t, err, value)
	}
	var stored string
	require.NoError(t, tx.Raw(`SELECT value FROM "1_platform_parameters" WHERE name = 'fee_grant_writers'`).Scan(&stored).Error)
	require.Equal(t, " @1MainCondition, @1NewUser ", stored, "a refused value is not written")

	other := *sc
	other.TxContract = &Contract{Name: "@1Other", StackCont: []any{"@1Other"}}
	_, err = UpdatePlatformParam(&other, syspar.FeeGrantWriters, "@1MainCondition", "")
	require.ErrorIs(t, err, errAccessDenied, "only @1UpdatePlatformParam updates it")
}

// TestCheckFeeGrantWriters: full names of ecosystem 1, deployed, each once
func TestCheckFeeGrantWriters(t *testing.T) {
	deployed := func(name string) bool { return name == "@1A" || name == "@1B" }
	require.NoError(t, checkFeeGrantWriters("@1A", deployed))
	require.NoError(t, checkFeeGrantWriters(" @1A , @1B ", deployed))
	for _, value := range []string{"A", "@1", "@2A", "@1C", "@1A,", ",@1A", "@1A,@1A"} {
		require.Error(t, checkFeeGrantWriters(value, deployed), value)
	}
	everything := func(string) bool { return true }
	for _, value := range []string{"@10Foo", "@11X", "@1", "@01Foo", "@1 Foo", "@1Foo Bar", "@1A,@10A"} {
		require.ErrorIs(t, checkFeeGrantWriters(value, everything), errFeeGrantWriter, value)
	}
}

// TestCheckEngineColumns: every form of a column name a write takes reaches the usage columns
func TestCheckEngineColumns(t *testing.T) {
	for _, col := range []string{"used", "+used", "-token_used", "timestamp period", " Used ", "used->x"} {
		require.ErrorIs(t, checkEngineColumns(feeGrantsTable, []string{"account", col}), errEngineColumn, col)
	}
	require.NoError(t, checkEngineColumns(feeGrantsTable, []string{"account", "suspended", "period_limit", "period_seconds"}))
	require.NoError(t, checkEngineColumns("1_keys", []string{"used"}))
}
