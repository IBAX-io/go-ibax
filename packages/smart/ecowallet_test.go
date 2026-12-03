/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"encoding/hex"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// TestPickEcosystemWallet (T14): occupied ids are skipped with one WARN each, with the fields of
// design 6.2; when all nine are occupied, it fails
func TestPickEcosystemWallet(t *testing.T) {
	crypto.InitHashAlgo(crypto.HashAlgo_SHA256.String())
	h := crypto.Hash([]byte("a transaction"))
	logger, hook := logtest.NewNullLogger()
	occupiedBelow := func(k int) func(int64) (*sqldb.Key, error) {
		return func(id int64) (*sqldb.Key, error) {
			for n := range k {
				if id == crypto.EcosystemWalletID(h, 5, byte(n)) {
					return &sqldb.Key{ID: id, PublicKey: []byte{1, 2}, Conditions: "@1Somebody"}, nil
				}
			}
			return nil, nil
		}
	}
	for k := range EcosystemWalletAttempts {
		hook.Reset()
		id, n, err := PickEcosystemWallet(h, 5, occupiedBelow(k), log.NewEntry(logger))
		require.NoError(t, err, k)
		require.Equal(t, k, n, k)
		require.Equal(t, crypto.EcosystemWalletID(h, 5, byte(k)), id, k)
		recomputed, ok := crypto.EcosystemWalletAttempt(h, 5, id)
		require.True(t, ok, k)
		require.Equal(t, k, recomputed, k)
		require.Len(t, hook.AllEntries(), k, "one warning per occupied id")
		for n, e := range hook.AllEntries() {
			require.Equal(t, log.WarnLevel, e.Level)
			require.Equal(t, consts.EcosystemWalletSkip, e.Data["type"])
			require.Equal(t, int64(5), e.Data["ecosystem"])
			require.Equal(t, n, e.Data["counter"])
			require.Equal(t, crypto.EcosystemWalletID(h, 5, byte(n)), e.Data["occupied_id"])
			require.Equal(t, "@1Somebody", e.Data["conditions"])
			require.Equal(t, "0102", e.Data["pub"])
			require.Equal(t, hex.EncodeToString(h), e.Data["tx_hash"])
		}
	}
	hook.Reset()
	_, _, err := PickEcosystemWallet(h, 5, occupiedBelow(EcosystemWalletAttempts), log.NewEntry(logger))
	require.ErrorIs(t, err, errEcosystemWalletIDs)
	require.Len(t, hook.AllEntries(), EcosystemWalletAttempts)
}

// TestCheckEcosystemWalletController (T14): one full name of a deployed contract of ecosystem 1
func TestCheckEcosystemWalletController(t *testing.T) {
	deployed := func(name string) bool { return name == "@1Withdraw" }
	require.NoError(t, checkEcosystemWalletController("@1Withdraw", deployed))
	for _, value := range []string{"", "Withdraw", "@1", "@2Withdraw", "@1NoSuch", " @1Withdraw", "@1Withdraw,@1Withdraw",
		"@1With draw", "@11Withdraw"} {
		require.ErrorIs(t, checkEcosystemWalletController(value, deployed), errControllerName, value)
	}
}

// ecoWalletTestContract is the run of @1NewEcosystem on the database of a node, with
// ecosystem_wallet_controller set to controller as the first block sets it
func ecoWalletTestContract(t *testing.T, controller string) (*SmartContract, func(string, ...any) int64) {
	tx, dbTx := feeTestTx(t)
	require.NoError(t, LoadContracts())
	require.NoError(t, tx.Exec(`INSERT INTO "1_platform_parameters" (id, name, value, conditions)
		SELECT max(id) + 1, 'ecosystem_wallet_controller', '', 'ContractAccess("@1UpdatePlatformParam")' FROM "1_platform_parameters"
		HAVING NOT EXISTS (SELECT 1 FROM "1_platform_parameters" WHERE name = 'ecosystem_wallet_controller')`).Error)
	require.NoError(t, tx.Exec(`UPDATE "1_platform_parameters" SET value = ? WHERE name = 'ecosystem_wallet_controller'`, controller).Error)
	require.NoError(t, syspar.SysUpdate(dbTx))
	// the bytea columns, which a node reads at its start, bound as hex
	require.NoError(t, syspar.SysTableColType(dbTx))
	count := func(q string, args ...any) int64 {
		var n int64
		require.NoError(t, tx.Raw(q, args...).Scan(&n).Error)
		return n
	}
	return &SmartContract{
		DbTransaction: dbTx,
		Key:           &sqldb.Key{},
		VM:            script.GetVM(),
		Hash:          crypto.Hash([]byte("the transaction of a new ecosystem")),
		BlockHeader:   &types.BlockHeader{BlockId: 2},
		TxContract:    &Contract{Name: "@1NewEcosystem", StackCont: []any{"@1NewEcosystem"}},
		TxSmart:       &types.SmartTransaction{Header: &types.Header{EcosystemID: 1}},
	}, count
}

// TestCreateEcosystemWallet (T14, D3-2): CreateEcosystem creates the wallet of the new ecosystem, in
// ecosystem 1 and the new one, an account without a key under the controller, and its row of
// 1_ecosystem_wallets with the hash of the transaction, at the first id that is not occupied; it
// writes no ecosystem_wallet parameter. With the ids of n = 0 (ecosystem 1) and n = 1 (the new
// ecosystem) occupied, the counter is 2, the recomputation from the row gives 2, and exactly 2
// warnings of type EcosystemWalletSkip are logged.
func TestCreateEcosystemWallet(t *testing.T) {
	sc, count := ecoWalletTestContract(t, "@1MainCondition")
	eco := count(`SELECT max(id) + 1 FROM "1_ecosystems"`)
	taken := []int64{crypto.EcosystemWalletID(sc.Hash, eco, 0), crypto.EcosystemWalletID(sc.Hash, eco, 1)}
	for i, e := range []int64{1, eco} {
		require.NoError(t, sqldb.GetDB(sc.DbTransaction).Exec(`INSERT INTO "1_keys" (id, account, pub, ecosystem) VALUES (?, ?, ?, ?)`,
			taken[i], converter.AddressToString(taken[i]), []byte{9}, e).Error)
	}
	hook := logtest.NewGlobal()
	defer hook.Reset()

	founder := count(`SELECT id FROM "1_keys" WHERE ecosystem = 1 AND pub <> '' ORDER BY id LIMIT 1`)
	got, err := CreateEcosystem(sc, founder, "b6 wallet")
	require.NoError(t, err)
	require.Equal(t, eco, got)
	id := crypto.EcosystemWalletID(sc.Hash, eco, 2)
	for _, e := range []int64{1, eco} {
		require.Equal(t, int64(1), count(`SELECT count(*) FROM "1_keys" WHERE id = ? AND ecosystem = ? AND pub = ''
			AND conditions = '@1MainCondition' AND deleted = 0 AND blocked = 0`, id, e), e)
	}
	var row struct {
		ID     int64
		TxHash []byte
	}
	require.NoError(t, sqldb.GetDB(sc.DbTransaction).Raw(`SELECT id, tx_hash FROM "1_ecosystem_wallets" WHERE ecosystem = ?`, eco).Scan(&row).Error)
	require.Equal(t, id, row.ID)
	require.Equal(t, sc.Hash, row.TxHash)
	recomputed, ok := crypto.EcosystemWalletAttempt(row.TxHash, eco, row.ID)
	require.True(t, ok)
	require.Equal(t, 2, recomputed)
	require.Zero(t, count(`SELECT count(*) FROM "1_parameters" WHERE name = 'ecosystem_wallet' AND ecosystem = ?`, eco))
	var skips []int64
	for _, e := range hook.AllEntries() {
		if e.Data["type"] == consts.EcosystemWalletSkip {
			require.Equal(t, log.WarnLevel, e.Level)
			skips = append(skips, e.Data["occupied_id"].(int64))
		}
	}
	require.Equal(t, taken, skips, "exactly one warning per occupied id")
}

// TestCreateEcosystemWalletController (T14): with no controller set, no ecosystem is created
func TestCreateEcosystemWalletController(t *testing.T) {
	sc, _ := ecoWalletTestContract(t, "")
	_, err := CreateEcosystem(sc, sc.Key.ID, "b6 no controller")
	require.ErrorIs(t, err, errControllerUnset)
}

// TestCreateEcosystemControllerDeployed (B6 D3-5): with the controller set to the full name of a
// contract of ecosystem 1 that is not deployed, no ecosystem is created
func TestCreateEcosystemControllerDeployed(t *testing.T) {
	sc, _ := ecoWalletTestContract(t, "@1NoSuchController")
	_, err := CreateEcosystem(sc, sc.Key.ID, "b6 controller not deployed")
	require.ErrorIs(t, err, errControllerMissing)
}

// TestEcosystemWalletControllerParameter (T14): @1UpdatePlatformParam sets it to one full name of a
// deployed contract of ecosystem 1, and refuses a short or undeployed name
func TestEcosystemWalletControllerParameter(t *testing.T) {
	sc, _ := ecoWalletTestContract(t, "@1MainCondition")
	sc.TxContract = &Contract{Name: "@1UpdatePlatformParam", StackCont: []any{"@1UpdatePlatformParam"}}
	for _, value := range []string{"MainCondition", "@2MainCondition", "@1NoSuchContract", "@1MainCondition,@1NewUser"} {
		_, err := UpdatePlatformParam(sc, syspar.EcosystemWalletController, value, "")
		require.Error(t, err, value)
		require.Equal(t, "@1MainCondition", syspar.SysString(syspar.EcosystemWalletController), "a refused value is not written")
	}
	_, err := UpdatePlatformParam(sc, syspar.EcosystemWalletController, "@1NewUser", "")
	require.NoError(t, err)
	require.Equal(t, "@1NewUser", syspar.SysString(syspar.EcosystemWalletController))
}
