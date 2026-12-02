/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package transaction

import (
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
)

// TestCreateFirstEcosystemWallet (B6 T14, D3-2): the first block creates the wallet of ecosystem 1
// at the id of its hash, skipping occupied ones with a warning each: an account without a key whose
// conditions are the controller, and its row of 1_ecosystem_wallets with the hash. With two ids
// occupied, the counter is 2, the recomputation from the row gives 2, and exactly 2 warnings of
// type EcosystemWalletSkip are logged.
func TestCreateFirstEcosystemWallet(t *testing.T) {
	db := windowDB(t)
	crypto.InitHashAlgo(crypto.HashAlgo_SHA256.String())
	dbTx := sqldb.NewDbTransaction(db)
	require.NoError(t, db.Exec(`DELETE FROM "1_ecosystem_wallets" WHERE ecosystem = 1`).Error)
	h := crypto.Hash([]byte("the first block"))
	taken := []int64{crypto.EcosystemWalletID(h, 1, 0), crypto.EcosystemWalletID(h, 1, 1)}
	for i, pub := range [][]byte{{7}, {}} {
		require.NoError(t, db.Exec(`INSERT INTO "1_keys" (id, account, pub, conditions) VALUES (?, ?, ?, ?)`,
			taken[i], converter.AddressToString(taken[i]), pub, "@1Somebody").Error)
	}
	logger, hook := logtest.NewNullLogger()

	require.NoError(t, createFirstEcosystemWallet(dbTx, h, "@1EcosystemWalletWithdraw", log.NewEntry(logger)))
	id := crypto.EcosystemWalletID(h, 1, 2)
	count := func(q string, args ...any) (n int64) {
		require.NoError(t, db.Raw(q, args...).Scan(&n).Error)
		return n
	}
	require.Equal(t, int64(1), count(`SELECT count(*) FROM "1_keys" WHERE id = ? AND ecosystem = 1 AND pub = ''
		AND conditions = '@1EcosystemWalletWithdraw' AND deleted = 0 AND blocked = 0`, id))
	var row struct {
		ID     int64
		TxHash []byte
	}
	require.NoError(t, db.Raw(`SELECT id, tx_hash FROM "1_ecosystem_wallets" WHERE ecosystem = 1`).Scan(&row).Error)
	require.Equal(t, id, row.ID)
	require.Equal(t, h, row.TxHash)
	recomputed, ok := crypto.EcosystemWalletAttempt(row.TxHash, 1, row.ID)
	require.True(t, ok)
	require.Equal(t, 2, recomputed)
	require.Len(t, hook.AllEntries(), 2)
	for n, e := range hook.AllEntries() {
		require.Equal(t, log.WarnLevel, e.Level)
		require.Equal(t, consts.EcosystemWalletSkip, e.Data["type"])
		require.Equal(t, taken[n], e.Data["occupied_id"])
		require.Equal(t, n, e.Data["counter"])
	}
}
