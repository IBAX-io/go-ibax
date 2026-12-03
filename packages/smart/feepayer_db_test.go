/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"testing"

	"github.com/shopspring/decimal"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
)

const (
	feeSigner    = int64(7101)
	feeWallet    = int64(7201)
	feeValidator = int64(7301)
	feeContract  = int64(7401)
	feeToken     = int64(7501)
	feeBlockTime = int64(1_000_000)
)

var feeSignerPub = []byte{7, 1, 0, 1}

// feeDB is the database of a node with ecosystem 1, the token ecosystem feeToken of the fee mode
// feeMode (none for ""), a signer without funds, a wallet of the token ecosystem holding amount in
// both, and the contract feeContract of the category 0
func feeDB(t *testing.T, feeMode string, amount int64) (*gorm.DB, *sqldb.DbTransaction) {
	tx, dbTx := feeTestTx(t)
	var mode any
	if feeMode != "" {
		mode = feeMode
	}
	exec := func(q string, args ...any) { t.Helper(); require.NoError(t, tx.Exec(q, args...).Error) }
	exec(`INSERT INTO "1_ecosystems" (id, name, digits, token_symbol, fee_mode_info) VALUES (?, 'b6 token', 6, 'TOK', ?)`, feeToken, mode)
	for _, e := range []int64{1, feeToken} {
		exec(`INSERT INTO "1_keys" (id, account, pub, amount, ecosystem) VALUES (?, ?, ?, 0, ?)`,
			feeSigner, converter.AddressToString(feeSigner), feeSignerPub, e)
		exec(`INSERT INTO "1_keys" (id, account, pub, amount, ecosystem, conditions) VALUES (?, ?, '', ?, ?, '@1MainCondition')`,
			feeWallet, converter.AddressToString(feeWallet), amount, e)
	}
	exec(`INSERT INTO "1_ecosystem_wallets" (ecosystem, id) VALUES (?, ?)`, feeToken, feeWallet)
	exec(`INSERT INTO "1_fee_categories" (id, contract, category) VALUES (1, ?, 0)`, feeContract)
	require.NoError(t, syspar.SysUpdate(dbTx))
	require.NoError(t, syspar.SysTableColType(dbTx))
	return tx, dbTx
}

// feeGrant grants the signer the fees of the category 0 of the wallet, within the limits per
// period of 100 seconds
func feeGrant(t *testing.T, tx *gorm.DB, limit, tokenLimit int64) {
	require.NoError(t, tx.Exec(`INSERT INTO "1_fee_grants" (id, payer, identity, account, categories, period_seconds,
		period_limit, token_period_limit) VALUES (1, ?, 'b6', ?, 1, 100, ?, ?)`, feeWallet, feeSigner, limit, tokenLimit).Error)
}

// feeRun is the transaction of the signer in the token ecosystem calling the contract feeContract
func feeRun(dbTx *sqldb.DbTransaction) *SmartContract {
	return &SmartContract{
		DbTransaction: dbTx,
		Key:           &sqldb.Key{ID: feeSigner, PublicKey: feeSignerPub},
		VM:            script.GetVM(),
		Hash:          crypto.Hash([]byte("a sponsored transaction")),
		Timestamp:     feeBlockTime,
		TxSize:        200,
		TxUsedCost:    decimal.NewFromInt(1000),
		BlockHeader:   &types.BlockHeader{BlockId: 2, KeyId: feeValidator, Timestamp: feeBlockTime},
		TxContract: &Contract{Name: "@1Sponsored", Block: &script.CodeBlock{Info: &script.ContractInfo{
			Name: "@1Sponsored", Owner: &script.OwnerInfo{TableID: feeContract}}}},
		TxSmart: &types.SmartTransaction{Header: &types.Header{KeyID: feeSigner, EcosystemID: feeToken}},
	}
}

func feeAmount(t *testing.T, tx *gorm.DB, eco, id int64) decimal.Decimal {
	var s string
	require.NoError(t, tx.Raw(`SELECT amount::text FROM "1_keys" WHERE id = ? AND ecosystem = ?`, id, eco).Scan(&s).Error)
	return decimal.RequireFromString(s)
}

func feeUsage(t *testing.T, tx *gorm.DB) (period int64, used, tokenUsed decimal.Decimal) {
	var row struct {
		Period          int64
		Used, TokenUsed string
	}
	require.NoError(t, tx.Raw(`SELECT period, used::text, token_used::text FROM "1_fee_grants" WHERE id = 1`).Scan(&row).Error)
	return row.Period, decimal.RequireFromString(row.Used), decimal.RequireFromString(row.TokenUsed)
}

// TestFeeSignerPays (B6 T1): with no grant, a signer without funds is refused before the contract
// runs, as it was before B6
func TestFeeSignerPays(t *testing.T) {
	_, dbTx := feeDB(t, "", 1e15)
	sc := feeRun(dbTx)
	err := sc.prepareMultiPay()
	require.ErrorContains(t, err, "current balance is not enough")
}

// TestFeeGrantPays (B6 T3, T5): under a grant the wallet pays the fee of the signer, which keeps its
// balance, and the usage of the grant in the period of the block is what the wallet paid
func TestFeeGrantPays(t *testing.T) {
	tx, dbTx := feeDB(t, "", 1e15)
	feeGrant(t, tx, 1e15, 0)
	sc := feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	require.Len(t, sc.multiPays, 1)
	require.Equal(t, feeWallet, sc.multiPays[0].FromID)
	require.NoError(t, sc.payContract(false))
	paid := decimal.NewFromInt(1e15).Sub(feeAmount(t, tx, 1, feeWallet))
	require.True(t, paid.IsPositive(), "the wallet paid")
	require.True(t, feeAmount(t, tx, 1, feeSigner).IsZero(), "the signer paid nothing")
	period, used, tokenUsed := feeUsage(t, tx)
	require.Equal(t, feeBlockTime/100, period)
	require.Equal(t, paid.String(), used.String())
	require.True(t, tokenUsed.IsZero())
	var senders []int64
	require.NoError(t, tx.Raw(`SELECT DISTINCT sender_id FROM "1_history" WHERE txhash = ?`, sc.Hash).Scan(&senders).Error)
	require.Equal(t, []int64{feeWallet}, senders, "the history names the wallet as the sender")

	// a second transaction adds to the usage of the period
	sc = feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	require.NoError(t, sc.payContract(false))
	_, used, _ = feeUsage(t, tx)
	require.Equal(t, paid.Mul(decimal.NewFromInt(2)).String(), used.String())
}

// TestFeeWalletKeyed (B6 design 6.2): a wallet row whose account has a key, or no conditions, pays
// for no one, grant or not
func TestFeeWalletKeyed(t *testing.T) {
	tx, dbTx := feeDB(t, "", 1e15)
	feeGrant(t, tx, 1e15, 0)
	require.NoError(t, feeRun(dbTx).prepareMultiPay())
	require.NoError(t, tx.Exec(`UPDATE "1_keys" SET pub = ? WHERE id = ? AND ecosystem = 1`, []byte{9}, feeWallet).Error)
	require.ErrorContains(t, feeRun(dbTx).prepareMultiPay(), "current balance is not enough")
	require.NoError(t, tx.Exec(`UPDATE "1_keys" SET pub = '', conditions = '' WHERE id = ? AND ecosystem = 1`, feeWallet).Error)
	require.ErrorContains(t, feeRun(dbTx).prepareMultiPay(), "current balance is not enough")
}

// TestFeeGrantPenalty (B6 T7): a contract that fails is charged as a penalty, which the wallet pays
// and the grant counts
func TestFeeGrantPenalty(t *testing.T) {
	tx, dbTx := feeDB(t, "", 1e15)
	feeGrant(t, tx, 1e15, 0)
	sc := feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	require.NoError(t, sc.payContract(true))
	paid := decimal.NewFromInt(1e15).Sub(feeAmount(t, tx, 1, feeWallet))
	require.True(t, paid.IsPositive())
	_, used, _ := feeUsage(t, tx)
	require.Equal(t, paid.String(), used.String())
	require.True(t, feeAmount(t, tx, 1, feeSigner).IsZero())
}

// TestFeeGrantQuota (B6 T4): a transaction whose least fee is beyond what the grant has left of its
// period is left out; the usage of an earlier period is not counted, and the write starts the new
// period from what the wallet paid
func TestFeeGrantQuota(t *testing.T) {
	tx, dbTx := feeDB(t, "", 1e15)
	feeGrant(t, tx, 1e15, 0)
	sc := feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	least, _, _ := FeeLeast(sc.feePayer, sc.multiPays)
	require.Len(t, least, 1)

	// the limit is one below the least fee
	require.NoError(t, tx.Exec(`UPDATE "1_fee_grants" SET period_limit = ?`, least[0].Amount.Sub(decimal.NewFromInt(1)).String()).Error)
	require.ErrorIs(t, feeRun(dbTx).prepareMultiPay(), ErrFeeGrantQuota)

	// the limit is the least fee, of which the period used one
	require.NoError(t, tx.Exec(`UPDATE "1_fee_grants" SET period_limit = ?, period = ?, used = 1`,
		least[0].Amount.String(), feeBlockTime/100).Error)
	require.ErrorIs(t, feeRun(dbTx).prepareMultiPay(), ErrFeeGrantQuota)

	// the usage is of the period before
	require.NoError(t, tx.Exec(`UPDATE "1_fee_grants" SET period = ?, used = ?`, feeBlockTime/100-1, least[0].Amount.String()).Error)
	sc = feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	require.NoError(t, sc.payContract(false))
	paid := decimal.NewFromInt(1e15).Sub(feeAmount(t, tx, 1, feeWallet))
	period, used, _ := feeUsage(t, tx)
	require.Equal(t, feeBlockTime/100, period)
	require.Equal(t, paid.String(), used.String(), "the new period counts what the wallet paid in it")

	// a suspended or expired grant pays nothing: the signer without funds is refused
	require.NoError(t, tx.Exec(`UPDATE "1_fee_grants" SET period_limit = 1e15, suspended = 1`).Error)
	require.ErrorContains(t, feeRun(dbTx).prepareMultiPay(), "current balance is not enough")
	require.NoError(t, tx.Exec(`UPDATE "1_fee_grants" SET suspended = 0, expires_at = ?`, feeBlockTime-1).Error)
	require.ErrorContains(t, feeRun(dbTx).prepareMultiPay(), "current balance is not enough")
}

// TestFeeGrantToken (B6 T3, T4b): in a token ecosystem whose fee mode takes the fees in the token,
// the wallet pays both legs, the token quota bounds the token leg, and the usage of each is what the
// wallet paid in it
func TestFeeGrantToken(t *testing.T) {
	mode := `{"fee_mode_detail":{"vmCost_fee":{"flag":"2","conversion_rate":"200"},"storage_fee":{"flag":"2","conversion_rate":"200"},
		"expedite_fee":{"flag":"1","conversion_rate":"100"}},"combustion":{"flag":2,"percent":10},"follow_fuel":2}`
	tx, dbTx := feeDB(t, mode, 1e15)
	feeGrant(t, tx, 1e15, 1e15)
	sc := feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	require.Len(t, sc.multiPays, 2)
	least, _, grantToken := FeeLeast(sc.feePayer, sc.multiPays)
	require.Len(t, least, 2)
	require.True(t, grantToken.IsPositive())
	// B6 T10: what the pool holds per bucket is what execution checks of each leg
	for i, leg := range sc.multiPays {
		require.Equal(t, [2]int64{leg.TokenEco, leg.FromID}, [2]int64{least[i].Ecosystem, least[i].Payer})
		require.Equal(t, leg.GetEstimate().String(), least[i].Amount.String(), leg.TokenEco)
	}
	require.NoError(t, sc.payContract(false))
	paid := decimal.NewFromInt(1e15).Sub(feeAmount(t, tx, 1, feeWallet))
	tokenPaid := decimal.NewFromInt(1e15).Sub(feeAmount(t, tx, feeToken, feeWallet))
	require.True(t, tokenPaid.IsPositive(), "the wallet paid in the token")
	_, used, tokenUsed := feeUsage(t, tx)
	require.Equal(t, paid.String(), used.String())
	require.Equal(t, tokenPaid.String(), tokenUsed.String())
	for _, e := range []int64{1, feeToken} {
		require.True(t, feeAmount(t, tx, e, feeSigner).IsZero(), e)
	}

	// the token limit below the least fee in the token
	require.NoError(t, tx.Exec(`UPDATE "1_fee_grants" SET period = 0, used = 0, token_used = 0, token_period_limit = ?`,
		grantToken.Sub(decimal.NewFromInt(1)).String()).Error)
	require.ErrorIs(t, feeRun(dbTx).prepareMultiPay(), ErrFeeGrantQuota)
}

// TestFeeGrantFunds (B6 T3): a wallet without the least fee is refused as a signer is
func TestFeeGrantFunds(t *testing.T) {
	tx, dbTx := feeDB(t, "", 0)
	feeGrant(t, tx, 1e15, 0)
	require.ErrorContains(t, feeRun(dbTx).prepareMultiPay(), "current balance is not enough")
}

// TestFeeGrantRebind (B6 T5): a grant moved to another account of the identity covers it with the
// usage of the period; a deleted grant does not apply
func TestFeeGrantRebind(t *testing.T) {
	const other = int64(7102)
	tx, dbTx := feeDB(t, "", 1e15)
	feeGrant(t, tx, 1e15, 0)
	for _, e := range []int64{1, feeToken} {
		require.NoError(t, tx.Exec(`INSERT INTO "1_keys" (id, account, pub, amount, ecosystem) VALUES (?, ?, ?, 0, ?)`,
			other, converter.AddressToString(other), []byte{7, 1, 0, 2}, e).Error)
	}
	sc := feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	require.NoError(t, sc.payContract(false))
	_, used, _ := feeUsage(t, tx)

	require.NoError(t, tx.Exec(`UPDATE "1_fee_grants" SET account = ?`, other).Error)
	require.ErrorContains(t, feeRun(dbTx).prepareMultiPay(), "current balance is not enough", "the old account is not covered")
	sc = feeRun(dbTx)
	sc.Key = &sqldb.Key{ID: other, PublicKey: []byte{7, 1, 0, 2}}
	sc.TxSmart.KeyID = other
	require.NoError(t, sc.prepareMultiPay())
	require.Equal(t, feeWallet, sc.feePayer.Payer)
	require.Equal(t, used.String(), sc.feePayer.Grant.Used.String(), "the grant keeps its usage")
	require.NoError(t, sc.payContract(false))
	_, after, _ := feeUsage(t, tx)
	require.True(t, after.GreaterThan(used))

	require.NoError(t, tx.Exec(`DELETE FROM "1_fee_grants"`).Error)
	sc = feeRun(dbTx)
	sc.Key = &sqldb.Key{ID: other, PublicKey: []byte{7, 1, 0, 2}}
	sc.TxSmart.KeyID = other
	require.ErrorContains(t, sc.prepareMultiPay(), "current balance is not enough")
}

// TestFeeBoundNoGrant (B6 T8, D2): a contract a wallet binds is not paid by the wallet for a signer it
// did not grant; with the grant it is
func TestFeeBoundNoGrant(t *testing.T) {
	tx, dbTx := feeDB(t, "", 1e15)
	bound := func() *SmartContract {
		sc := feeRun(dbTx)
		owner := sc.TxContract.Info().Owner
		owner.WalletID, owner.TokenID = feeWallet, 1
		return sc
	}
	require.ErrorContains(t, bound().prepareMultiPay(), "current balance is not enough")
	feeGrant(t, tx, 1e15, 0)
	sc := bound()
	require.NoError(t, sc.prepareMultiPay())
	require.Equal(t, PaymentType_ContractBinder, sc.feePayer.Type)
	require.Equal(t, feeWallet, sc.multiPays[0].FromID)
}

// TestFeeGrantOvershoot (B6 T4b): a transaction that passes the quota check may charge its compute
// cost beyond the limit, by at most V(1) = max_fuel_tx x fuel_rate(1); every later transaction of the
// period is refused
func TestFeeGrantOvershoot(t *testing.T) {
	tx, dbTx := feeDB(t, "", 1e18)
	feeGrant(t, tx, 1e15, 0)
	sc := feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	least, _, _ := FeeLeast(sc.feePayer, sc.multiPays)
	limit := decimal.NewFromInt(1e15)
	require.NoError(t, tx.Exec(`UPDATE "1_fee_grants" SET period = ?, used = ?`, feeBlockTime/100, limit.Sub(least[0].Amount).String()).Error)

	sc = feeRun(dbTx)
	sc.TxUsedCost = decimal.NewFromInt(syspar.GetMaxTxFuel())
	require.NoError(t, sc.prepareMultiPay(), "the least fee fits exactly")
	require.NoError(t, sc.payContract(false))
	_, used, _ := feeUsage(t, tx)
	v := decimal.NewFromInt(syspar.GetMaxTxFuel()).Mul(sc.multiPays[0].FuelRate)
	over := used.Sub(limit)
	require.True(t, over.IsPositive(), "the compute cost goes past the limit")
	require.True(t, over.LessThanOrEqual(v), "over %s, V(1) %s", over, v)
	require.ErrorIs(t, feeRun(dbTx).prepareMultiPay(), ErrFeeGrantQuota)
}

// TestFeeGrantVmCostRate (B6 E-1): under a grant, the conversion_rate of the vmCost category of the
// fee mode does not scale what the wallet pays. The rate applied to the payment of the signer to
// the wallet, which a grant removes. With the rate at 200, the vmCost of each leg the wallet pays
// is TxUsedCost × fuel_rate(e) × 10^(digits(e) − digits(1)), and the wallet's balance in e falls by
// exactly the fees of the leg, so V(e) = max_fuel_tx × fuel_rate(e) × 10^(digits(e) − digits(1)).
func TestFeeGrantVmCostRate(t *testing.T) {
	mode := `{"fee_mode_detail":{"vmCost_fee":{"flag":"2","conversion_rate":"200"},"storage_fee":{"flag":"2","conversion_rate":"200"},
		"expedite_fee":{"flag":"1","conversion_rate":"100"}},"follow_fuel":1}`
	tx, dbTx := feeDB(t, mode, 1e15)
	feeGrant(t, tx, 1e15, 1e15)
	sc := feeRun(dbTx)
	require.NoError(t, sc.prepareMultiPay())
	require.Len(t, sc.multiPays, 2)
	require.NoError(t, sc.payContract(false))
	digits1 := sc.multiPays[0].Ecosystem.Digits
	for _, leg := range sc.multiPays {
		want := sc.TxUsedCost.Mul(leg.FuelRate).Mul(decimal.New(1, int32(leg.Ecosystem.Digits-digits1))).Floor()
		require.True(t, want.IsPositive(), leg.TokenEco)
		var vm *FuelCategory
		for i := range leg.FuelCategories {
			if leg.FuelCategories[i].FuelType == FuelType_vmCost_fee {
				vm = &leg.FuelCategories[i]
			}
		}
		require.NotNil(t, vm, leg.TokenEco)
		require.Equal(t, 200.0, vm.ConversionRate, "the fee mode states the rate")
		require.Equal(t, want.String(), vm.Fees().String(), "vmCost of ecosystem %d at the native rate", leg.TokenEco)
		paid := decimal.NewFromInt(1e15).Sub(feeAmount(t, tx, leg.TokenEco, feeWallet))
		require.Equal(t, leg.GetPayMoney().String(), paid.String(), "the wallet pays the fees of the leg in %d", leg.TokenEco)
	}
}

// TestFeeWalletInvalidLog (B6 E-8): a row of the ecosystem wallet that is keyed, or without a key
// and without conditions, is a warning of type EcosystemWalletInvalid with the fields ecosystem,
// wallet and reason, and the signer pays
func TestFeeWalletInvalidLog(t *testing.T) {
	tx, dbTx := feeDB(t, "", 1e15)
	feeGrant(t, tx, 1e15, 0)
	hook := logtest.NewGlobal()
	defer hook.Reset()
	for _, c := range []struct{ sql, reason string }{
		{`UPDATE "1_keys" SET pub = '\x09' WHERE id = ? AND ecosystem = 1`, "keyed"},
		{`UPDATE "1_keys" SET pub = '', conditions = '' WHERE id = ? AND ecosystem = 1`, "conditions empty"},
	} {
		require.NoError(t, tx.Exec(c.sql, feeWallet).Error)
		hook.Reset()
		sc := feeRun(dbTx)
		p, err := sc.ResolveFeePayer(scFeeReader{sc}, sc.blockTime())
		require.NoError(t, err)
		require.Nil(t, p.Grant, c.reason)
		var found bool
		for _, e := range hook.AllEntries() {
			if e.Data["type"] == consts.EcosystemWalletInvalid {
				found = true
				require.Equal(t, log.WarnLevel, e.Level)
				require.Equal(t, c.reason, e.Data["reason"])
				require.Equal(t, feeWallet, e.Data["wallet"])
				require.Equal(t, sc.TxSmart.EcosystemID, e.Data["ecosystem"])
			}
		}
		require.True(t, found, c.reason)
	}
}
