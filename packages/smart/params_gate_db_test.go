/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// paramsTable names the parameters of ecosystem eco as the permission table of a write names
// them, <ecosystem>_<name>, and nothing else
func TestParamsTableName(t *testing.T) {
	for _, c := range []struct {
		table string
		eco   int64
		want  bool
	}{
		{"1_parameters", 1, true},
		{"1_app_params", 1, true},
		{"2_parameters", 2, true},
		{"2_app_params", 2, true},
		{"2_parameters", 1, false},
		{"1_parameters", 2, false},
		{"01_parameters", 1, false},
		{"1_1_parameters", 1, false},
		{"parameters", 1, false},
		{"app_params", 1, false},
		{"1_platform_parameters", 1, false},
		{"1_keys", 1, false},
		{"1_parameters_x", 1, false},
		{"1_tables", 1, false},
	} {
		require.Equal(t, c.want, paramsTable(c.table, c.eco), "%s in ecosystem %d", c.table, c.eco)
	}
}

const (
	gateFounder = int64(8101)
	gateOther   = int64(8102)
)

// gateDB opens the database of a node in a transaction that is rolled back, with permissions of
// the tables parameters and app_params of ecosystem 1 that admit any write (perm), a parameter
// gate_probe and an application parameter gate_probe, and founder_account = founder. It gives the
// ids of the two rows.
func gateDB(t *testing.T, perm string, founder int64) (*gorm.DB, int64, int64) {
	tx, _ := feeTestTx(t)
	exec := func(q string, args ...any) { t.Helper(); require.NoError(t, tx.Exec(q, args...).Error) }
	for _, table := range []string{"parameters", "app_params"} {
		exec(`UPDATE "1_tables" SET permissions = permissions || jsonb_build_object('insert', ?::text, 'update', ?::text),
			columns = columns || jsonb_build_object('value', ?::text, 'conditions', ?::text)
			WHERE name = ? AND ecosystem = 1`, perm, perm, perm, perm, table)
	}
	var param, appParam int64
	require.NoError(t, tx.Raw(`INSERT INTO "1_parameters" (id, name, value, conditions, ecosystem)
		VALUES ((SELECT COALESCE(max(id), 0) + 1 FROM "1_parameters"), 'gate_probe', 'v0', 'true', 1) RETURNING id`).Scan(&param).Error)
	require.NoError(t, tx.Raw(`INSERT INTO "1_app_params" (id, app_id, name, value, conditions, ecosystem)
		VALUES ((SELECT COALESCE(max(id), 0) + 1 FROM "1_app_params"), 1, 'gate_probe', 'v0', 'true', 1) RETURNING id`).Scan(&appParam).Error)
	gateFounderIs(t, tx, founder)
	return tx, param, appParam
}

func gateFounderIs(t *testing.T, tx *gorm.DB, founder int64) {
	t.Helper()
	res := tx.Exec(`UPDATE "1_parameters" SET value = ? WHERE name = 'founder_account' AND ecosystem = 1`, strconv.FormatInt(founder, 10))
	require.NoError(t, res.Error)
	require.EqualValues(t, 1, res.RowsAffected, "ecosystem 1 has no founder_account")
}

// gateSC is a transaction of ecosystem 1 signed by key, running a contract that writes the
// parameters directly, on a database transaction of its own (a cache of its own)
func gateSC(tx *gorm.DB, key int64) *SmartContract {
	return &SmartContract{
		DbTransaction: sqldb.NewDbTransaction(tx),
		VM:            script.GetVM(),
		Key:           &sqldb.Key{ID: key},
		TxContract:    &Contract{Name: "@1GateProbe", StackCont: []any{"@1GateProbe"}},
		TxSmart:       &types.SmartTransaction{Header: &types.Header{EcosystemID: 1, KeyID: key}},
		BlockHeader:   &types.BlockHeader{BlockId: 2},
	}
}

// gateWrite updates the value of the row id of the table (a contract's name of it) to value
func gateWrite(sc *SmartContract, table string, id int64, value string) error {
	_, err := DBUpdate(sc, table, id, types.LoadMap(map[string]any{"value": value}))
	return err
}

func gateValue(t *testing.T, tx *gorm.DB, table string, id int64) string {
	t.Helper()
	var v string
	require.NoError(t, tx.Raw(`SELECT value FROM "`+table+`" WHERE id = ?`, id).Scan(&v).Error)
	return v
}

// The gate refuses with errAccessDenied itself; the permissions of a table or a column refuse with
// it wrapped ("table: access denied", "column: access denied"), which tells the two apart.
//
// The founder's gate holds on the direct writes of a contract to the parameters and the
// application parameters of ecosystem 1. The table and column permissions admit any write here,
// so a refusal is the gate's.
func TestParamsFounderGateContractWrite(t *testing.T) {
	tx, param, appParam := gateDB(t, "true", gateFounder)
	for _, c := range []struct {
		table, physical string
		id              int64
	}{
		{"parameters", "1_parameters", param},
		{"app_params", "1_app_params", appParam},
	} {
		// 1. the founder's transaction writes them
		require.NoError(t, gateWrite(gateSC(tx, gateFounder), c.table, c.id, "by founder"), c.table)
		require.Equal(t, "by founder", gateValue(t, tx, c.physical, c.id), c.table)

		// 2. another key's transaction is refused by the gate, the permissions admitting it
		err := gateWrite(gateSC(tx, gateOther), c.table, c.id, "by other")
		require.Same(t, errAccessDenied, err, "%s: other key: not the gate's refusal: %v", c.table, err)
		require.Equal(t, "by founder", gateValue(t, tx, c.physical, c.id), c.table)

		// the full name of the table is the same table
		err = gateWrite(gateSC(tx, gateOther), "@1"+c.table, c.id, "by other")
		require.Same(t, errAccessDenied, err, "@1%s: other key: not the gate's refusal: %v", c.table, err)
	}

	// an insert by another key is refused by the gate as well
	_, _, err := DBInsert(gateSC(tx, gateOther), "parameters", types.LoadMap(map[string]any{
		"name": "gate_probe_insert", "value": "x", "conditions": "true"}))
	require.Same(t, errAccessDenied, err, "insert by other key: not the gate's refusal: %v", err)
}

// 3. Once founder_account is 0 the gate is off: the permissions of the tables and their columns
// check the write, for any key, the former founder's included
func TestParamsFounderGateHandedOver(t *testing.T) {
	t.Run("permissions admit", func(t *testing.T) {
		tx, param, _ := gateDB(t, "true", 0)
		require.NoError(t, gateWrite(gateSC(tx, gateOther), "parameters", param, "by other"))
		require.Equal(t, "by other", gateValue(t, tx, "1_parameters", param))
	})
	t.Run("permissions refuse", func(t *testing.T) {
		tx, param, _ := gateDB(t, "false", 0)
		for _, key := range []int64{gateOther, gateFounder} {
			err := gateWrite(gateSC(tx, key), "parameters", param, "refused")
			require.True(t, errors.Is(err, errAccessDenied), "key %d: %v", key, err)
			require.NotSame(t, errAccessDenied, err, "key %d: the gate refused, not the permissions: %v", key, err)
		}
		require.Equal(t, "v0", gateValue(t, tx, "1_parameters", param))
	})
}

// The founder's gate is of the writes: a read of the parameters is checked by the permissions as
// before
func TestParamsFounderGateReads(t *testing.T) {
	tx, _, _ := gateDB(t, "true", gateFounder)
	sc := gateSC(tx, gateOther)
	_, err := sc.AccessTablePerm("1_parameters", "read")
	require.NoError(t, err)
	cols := []string{"value"}
	require.NoError(t, sc.AccessColumns("1_parameters", &cols, false))
	for _, table := range []string{"parameters", "app_params", "@1parameters"} {
		_, err = sc.AccessTablePerm(table, "read")
		require.NoError(t, err, table)
		require.NoError(t, sc.AccessColumns(table, &cols, false), table)
	}
}
