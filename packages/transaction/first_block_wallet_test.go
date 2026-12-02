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
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
)

// TestCreateFirstEcosystemWallet (B6 T14): the first block creates the wallet of ecosystem 1 at the
// id of its hash, skipping an occupied one with a warning: an account without a key whose
// conditions are the controller, and its row of 1_ecosystem_wallets
func TestCreateFirstEcosystemWallet(t *testing.T) {
	db := windowDB(t)
	crypto.InitHashAlgo(crypto.HashAlgo_SHA256.String())
	dbTx := sqldb.NewDbTransaction(db)
	require.NoError(t, db.Exec(`DELETE FROM "1_ecosystem_wallets" WHERE ecosystem = 1`).Error)
	h := crypto.Hash([]byte("the first block"))
	taken := crypto.EcosystemWalletID(h, 1, 0)
	require.NoError(t, db.Exec(`INSERT INTO "1_keys" (id, account, pub) VALUES (?, ?, ?)`,
		taken, converter.AddressToString(taken), []byte{7}).Error)
	logger, hook := logtest.NewNullLogger()

	require.NoError(t, createFirstEcosystemWallet(dbTx, h, "@1EcosystemWalletWithdraw", log.NewEntry(logger)))
	id := crypto.EcosystemWalletID(h, 1, 1)
	count := func(q string, args ...any) (n int64) {
		require.NoError(t, db.Raw(q, args...).Scan(&n).Error)
		return n
	}
	require.Equal(t, int64(1), count(`SELECT count(*) FROM "1_keys" WHERE id = ? AND ecosystem = 1 AND pub = ''
		AND conditions = '@1EcosystemWalletWithdraw' AND deleted = 0 AND blocked = 0`, id))
	require.Equal(t, int64(1), count(`SELECT count(*) FROM "1_ecosystem_wallets" WHERE ecosystem = 1 AND id = ?`, id))
	require.Len(t, hook.AllEntries(), 1)
	require.Equal(t, log.WarnLevel, hook.LastEntry().Level)
	require.Equal(t, taken, hook.LastEntry().Data["occupied_id"])
}
