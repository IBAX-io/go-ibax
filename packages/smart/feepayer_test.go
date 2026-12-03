/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
)

type fakeFeeReader struct {
	wallets map[int64]int64
	grants  map[[2]int64]*sqldb.FeeGrant
	cats    map[int64]int64
	ecos    map[int64]*sqldb.Ecosystem
	keyed   map[int64]bool
	err     error
	// grantReads counts the reads of a grant of an account
	grantReads int
}

func newFakeFeeReader() *fakeFeeReader {
	return &fakeFeeReader{wallets: map[int64]int64{}, grants: map[[2]int64]*sqldb.FeeGrant{},
		cats: map[int64]int64{}, ecos: map[int64]*sqldb.Ecosystem{}, keyed: map[int64]bool{}}
}

// WalletRow: every account is without a key under conditions but those keyed
func (r *fakeFeeReader) WalletRow(id int64) (WalletRow, error) {
	if r.keyed[id] {
		return WalletRowKeyed, r.err
	}
	return WalletRowControlled, r.err
}

func (r *fakeFeeReader) EcosystemWallet(eco int64) (int64, error) { return r.wallets[eco], r.err }
func (r *fakeFeeReader) HasGrants(wallet int64) (bool, error) {
	for k := range r.grants {
		if k[0] == wallet {
			return true, r.err
		}
	}
	return false, r.err
}
func (r *fakeFeeReader) FeeGrant(wallet, account int64) (*sqldb.FeeGrant, error) {
	r.grantReads++
	return r.grants[[2]int64{wallet, account}], r.err
}
func (r *fakeFeeReader) FeeCategory(contract int64) (int64, bool, error) {
	c, ok := r.cats[contract]
	return c, ok, r.err
}
func (r *fakeFeeReader) Ecosystem(eco int64) (*sqldb.Ecosystem, error) {
	if e, ok := r.ecos[eco]; ok {
		return e, r.err
	}
	return &sqldb.Ecosystem{ID: eco}, r.err
}

func (r *fakeFeeReader) grant(id, wallet, account, categories int64) *sqldb.FeeGrant {
	g := &sqldb.FeeGrant{ID: id, Payer: wallet, Account: account, Categories: categories, PeriodSeconds: 100,
		PeriodLimit: decimal.NewFromInt(10), TokenPeriodLimit: decimal.NewFromInt(10)}
	r.grants[[2]int64{wallet, account}] = g
	return g
}

// feeTx is a transaction of the signer in the ecosystem eco calling the contract of the id 7, which
// the wallet binds (0 for none), of the token ecosystem token
func feeTx(signer, eco, wallet, token int64, expedite string) *SmartContract {
	return &SmartContract{
		TxContract: &Contract{Name: "@1Any", Block: &script.CodeBlock{Info: &script.ContractInfo{
			Owner: &script.OwnerInfo{TableID: 7, WalletID: wallet, TokenID: token}}}},
		TxSmart: &types.SmartTransaction{Header: &types.Header{KeyID: signer, EcosystemID: eco}, Expedite: expedite},
	}
}

// TestResolveFeePayerReadsNoGrant: a wallet without grants pays for no signer, and its grant of
// the signer is not read; a wallet with grants of other accounts reads the one of the signer
func TestResolveFeePayerReadsNoGrant(t *testing.T) {
	const signer, ecoWallet, bound = 11, 21, 31
	r := newFakeFeeReader()
	r.wallets[5] = ecoWallet
	r.cats[7] = 3
	signerPays := FeePayer{Payer: signer, Type: PaymentType_ContractCaller, TokenEco: 1}
	for _, sc := range []*SmartContract{feeTx(signer, 5, 0, 0, ""), feeTx(signer, 5, bound, 5, "")} {
		got, err := sc.ResolveFeePayer(r, 1000)
		require.NoError(t, err)
		require.Equal(t, signerPays, got)
	}
	require.Zero(t, r.grantReads)

	r.grant(1, ecoWallet, 12, 1<<3)
	got, err := feeTx(signer, 5, 0, 0, "").ResolveFeePayer(r, 1000)
	require.NoError(t, err)
	require.Equal(t, signerPays, got)
	require.Equal(t, 1, r.grantReads)

	r.err = errors.New("down")
	_, err = feeTx(signer, 5, bound, 5, "").ResolveFeePayer(r, 1000)
	require.Error(t, err, "an error of whether the wallet has grants")
}

// TestResolveFeePayer (B6 T2): the wallet the contract binds, otherwise the wallet of the
// ecosystem, pays when it granted the signer, the grant is not suspended nor expired, and covers
// the category of the contract; otherwise the signer pays
func TestResolveFeePayer(t *testing.T) {
	const signer, ecoWallet, bound, at = 11, 21, 31, 1000
	r := newFakeFeeReader()
	r.wallets[5] = ecoWallet
	r.cats[7] = 3
	signerPays := FeePayer{Payer: signer, Type: PaymentType_ContractCaller, TokenEco: 1}

	check := func(name string, sc *SmartContract, want FeePayer) {
		t.Helper()
		got, err := sc.ResolveFeePayer(r, at)
		require.NoError(t, err, name)
		require.Equal(t, want, got, name)
	}
	// no wallet, no grant
	check("ecosystem 1 has no wallet", feeTx(signer, 1, 0, 0, ""), signerPays)
	check("no grant of the ecosystem wallet", feeTx(signer, 5, 0, 0, ""), signerPays)
	check("no grant of the bound wallet (D2)", feeTx(signer, 5, bound, 5, ""), signerPays)

	g := r.grant(1, ecoWallet, signer, 1<<3)
	check("a grant of the ecosystem wallet", feeTx(signer, 5, 0, 0, ""),
		FeePayer{Payer: ecoWallet, Type: PaymentType_EcosystemAddress, Grant: g, TokenEco: 5, Period: at / 100})
	check("a grant to another signer", feeTx(12, 5, 0, 0, ""), FeePayer{Payer: 12, Type: PaymentType_ContractCaller, TokenEco: 1})
	check("the ecosystem wallet does not pay for a contract a wallet binds", feeTx(signer, 5, bound, 5, ""), signerPays)
	r.keyed[ecoWallet] = true
	check("a wallet row of a keyed account is no wallet (6.2)", feeTx(signer, 5, 0, 0, ""), signerPays)
	delete(r.keyed, ecoWallet)

	b := r.grant(2, bound, signer, 1<<3)
	check("a grant of the bound wallet", feeTx(signer, 5, bound, 6, ""),
		FeePayer{Payer: bound, Type: PaymentType_ContractBinder, Grant: b, TokenEco: 6, Period: at / 100})

	g.Suspended = 1
	check("a suspended grant", feeTx(signer, 5, 0, 0, ""), signerPays)
	g.Suspended = 0
	g.ExpiresAt = at - 1
	check("an expired grant", feeTx(signer, 5, 0, 0, ""), signerPays)
	g.ExpiresAt = at
	check("a grant expiring at the time", feeTx(signer, 5, 0, 0, ""),
		FeePayer{Payer: ecoWallet, Type: PaymentType_EcosystemAddress, Grant: g, TokenEco: 5, Period: at / 100})
	g.Categories = 1<<2 | 1<<4
	check("a grant not covering the category", feeTx(signer, 5, 0, 0, ""), signerPays)
	g.Categories = 1 << 3
	delete(r.cats, 7)
	check("a contract of no category", feeTx(signer, 5, 0, 0, ""), signerPays)
	r.cats[7] = 3

	// the wallet signing for itself pays as a signer
	r.grant(3, ecoWallet, ecoWallet, 1<<3)
	check("the wallet signing", feeTx(ecoWallet, 5, 0, 0, ""),
		FeePayer{Payer: ecoWallet, Type: PaymentType_ContractCaller, TokenEco: 1})

	r.err = errors.New("down")
	_, err := feeTx(signer, 5, 0, 0, "").ResolveFeePayer(r, at)
	require.Error(t, err)
}

// categories is the fuel types of the categories of the leg and their fees
func categories(l *PaymentInfo) map[FuelType]string {
	m := map[FuelType]string{}
	for _, c := range l.FuelCategories {
		m[c.FuelType] = c.Fees().String()
	}
	return m
}

// TestFeeLegs (B6 T2): the signer pays one leg in ecosystem 1; under a grant the wallet pays every
// leg, in ecosystem 1 and in the token of a fee mode, and the payment of the signer to the wallet
// is left out (B6 design 5.1, decision 4)
func TestFeeLegs(t *testing.T) {
	const signer, wallet = 11, 21
	r := newFakeFeeReader()
	r.wallets[5] = wallet
	r.cats[7] = 0
	// storage and vmCost fees paid in the token, the expedite fee in ecosystem 1
	r.ecos[5] = &sqldb.Ecosystem{ID: 5, TokenSymbol: "FIVE", FeeModeInfo: `{"fee_mode_detail":{
		"vmCost_fee":{"flag":"2","conversion_rate":"200"},"storage_fee":{"flag":"2","conversion_rate":"200"},
		"expedite_fee":{"flag":"1","conversion_rate":"100"}},"combustion":{"flag":2,"percent":10},"follow_fuel":2}`}

	// the storage fee of 100 bytes as price_tx_size states it, of 0 digits
	st := storageFeeBy(100, 0).Floor()
	stored := st.String()
	sc := feeTx(signer, 5, 0, 0, "4")
	p, err := sc.ResolveFeePayer(r, 1)
	require.NoError(t, err)
	legs, err := sc.FeeLegs(r, p, 100)
	require.NoError(t, err)
	require.Len(t, legs, 1, "the signer pays in ecosystem 1 only")
	require.Equal(t, int64(1), legs[0].TokenEco)
	require.Equal(t, int64(signer), legs[0].FromID)
	require.Equal(t, PaymentType_ContractCaller, legs[0].PaymentType)
	require.Equal(t, map[FuelType]string{FuelType_vmCost_fee: "0", FuelType_storage_fee: stored, FuelType_expedite_fee: "4"}, categories(legs[0]))

	g := r.grant(1, wallet, signer, 1)
	p, err = sc.ResolveFeePayer(r, 1)
	require.NoError(t, err)
	legs, err = sc.FeeLegs(r, p, 100)
	require.NoError(t, err)
	require.Len(t, legs, 2)
	for _, l := range legs {
		require.Equal(t, int64(wallet), l.FromID, "the wallet pays every leg")
		require.Equal(t, PaymentType_EcosystemAddress, l.PaymentType)
	}
	require.Equal(t, int64(1), legs[0].TokenEco)
	require.Equal(t, map[FuelType]string{FuelType_vmCost_fee: "0", FuelType_storage_fee: stored, FuelType_expedite_fee: "4"}, categories(legs[0]))
	require.Equal(t, int64(5), legs[1].TokenEco)
	require.Equal(t, map[FuelType]string{FuelType_vmCost_fee: "0", FuelType_storage_fee: stored}, categories(legs[1]))
	require.Equal(t, Combustion{Flag: 2, Percent: 10}, *legs[1].Combustion)
	least, grant, grantToken := FeeLeast(p, legs)
	require.Len(t, least, 2)
	for i, want := range []FeeAmount{{1, wallet, st.Add(decimal.NewFromInt(4))}, {5, wallet, st}} {
		require.Equal(t, [2]int64{want.Ecosystem, want.Payer}, [2]int64{least[i].Ecosystem, least[i].Payer})
		require.Equal(t, want.Amount.String(), least[i].Amount.String())
	}
	require.Equal(t, st.Add(decimal.NewFromInt(4)).String(), grant.String())
	require.Equal(t, stored, grantToken.String())

	// a capable expedite fee is paid in ecosystem 1, of the follow fuel, and not in the token
	r.ecos[5].FeeModeInfo = `{"fee_mode_detail":{"storage_fee":{"flag":"1"},"expedite_fee":{"flag":"2"}},"follow_fuel":2}`
	legs, err = sc.FeeLegs(r, p, 100)
	require.NoError(t, err)
	require.Len(t, legs, 2)
	require.Equal(t, map[FuelType]string{FuelType_storage_fee: stored, FuelType_expedite_fee: "2"}, categories(legs[0]))
	require.Empty(t, legs[1].FuelCategories)

	// a fee mode that takes nothing in the token: one leg of ecosystem 1, paid by the wallet
	r.ecos[5].FeeModeInfo = `{"fee_mode_detail":{"storage_fee":{"flag":"1"}}}`
	legs, err = sc.FeeLegs(r, p, 100)
	require.NoError(t, err)
	require.Len(t, legs, 1)
	require.Equal(t, int64(wallet), legs[0].FromID)

	// the quota: the least fee fits in what the grant has left of its period, in both tokens
	r.ecos[5].FeeModeInfo = `{"fee_mode_detail":{"storage_fee":{"flag":"2"},"expedite_fee":{"flag":"1"}},"follow_fuel":1}`
	legs, err = sc.FeeLegs(r, p, 100)
	require.NoError(t, err)
	g.PeriodLimit, g.TokenPeriodLimit = st.Add(decimal.NewFromInt(4)), st
	require.NoError(t, checkGrantLeft(p, legs))
	g.Period, g.Used = p.Period, decimal.NewFromInt(1)
	require.ErrorIs(t, checkGrantLeft(p, legs), ErrFeeGrantQuota)
	g.Used, g.TokenUsed = decimal.Zero, decimal.NewFromInt(1)
	require.ErrorIs(t, checkGrantLeft(p, legs), ErrFeeGrantQuota, "the token quota")
	g.Period = p.Period - 1
	require.NoError(t, checkGrantLeft(p, legs), "the usage of an earlier period is not counted")
}

// TestFeeLegsTwoTokens (B6 E-2): when the ecosystem of the transaction and the token of the
// contract's owner (Owner.TokenID) differ and both have tokens whose fee modes take fees in them,
// the wallet still pays two legs, ecosystem 1 and one token ecosystem T, never three. The ecosystem
// wallet pays in the ecosystem of the transaction and drops the Owner.TokenID leg; a bound wallet
// pays in Owner.TokenID and drops the leg of the ecosystem of the transaction.
func TestFeeLegsTwoTokens(t *testing.T) {
	const signer, ecoWallet, bound, txEco, ownerToken = 11, 21, 31, 5, 6
	r := newFakeFeeReader()
	r.wallets[txEco] = ecoWallet
	r.cats[7] = 0
	mode := `{"fee_mode_detail":{"storage_fee":{"flag":"2"},"expedite_fee":{"flag":"1"}},"follow_fuel":1}`
	r.ecos[txEco] = &sqldb.Ecosystem{ID: txEco, TokenSymbol: "FIVE", FeeModeInfo: mode}
	r.ecos[ownerToken] = &sqldb.Ecosystem{ID: ownerToken, TokenSymbol: "SIX", FeeModeInfo: mode}
	r.grant(1, ecoWallet, signer, 1)
	r.grant(2, bound, signer, 1)

	legsOf := func(name string, sc *SmartContract, payer int64) []int64 {
		t.Helper()
		p, err := sc.ResolveFeePayer(r, 1)
		require.NoError(t, err, name)
		require.Equal(t, int64(payer), p.Payer, name)
		legs, err := sc.FeeLegs(r, p, 100)
		require.NoError(t, err, name)
		var ecos []int64
		for _, l := range legs {
			require.Equal(t, int64(payer), l.FromID, name)
			ecos = append(ecos, l.TokenEco)
		}
		return ecos
	}
	require.Equal(t, []int64{1, txEco}, legsOf("the ecosystem wallet: no leg of Owner.TokenID",
		feeTx(signer, txEco, 0, ownerToken, ""), ecoWallet))
	require.Equal(t, []int64{1, ownerToken}, legsOf("a bound wallet: no leg of the ecosystem of the transaction",
		feeTx(signer, txEco, bound, ownerToken, ""), bound))
}
