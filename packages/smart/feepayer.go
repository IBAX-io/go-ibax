/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"errors"
	"fmt"
	"sort"

	"github.com/shopspring/decimal"
	log "github.com/sirupsen/logrus"

	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// ErrFeeGrantQuota is the error of a transaction a grant pays whose least fee does not fit in what
// the grant has left of its period: the transaction is left out of the block, at no fee
var ErrFeeGrantQuota = errors.New("the fee grant has not the least fee of the transaction left in its period")

// FeeReader reads what the payer of a fee is resolved of: in a block, the state of the
// transaction; in the pool of a node, the last block
type FeeReader interface {
	// EcosystemWallet is the wallet of the ecosystem, 0 for none
	EcosystemWallet(eco int64) (int64, error)
	// HasGrants tells whether the wallet granted any account; FeeGrant of a wallet without grants
	// is nil for each account
	HasGrants(wallet int64) (bool, error)
	// FeeGrant is the grant of the wallet to the account, nil for none
	FeeGrant(wallet, account int64) (*sqldb.FeeGrant, error)
	// FeeCategory is the category of the contract of the id, and whether it has one
	FeeCategory(contract int64) (int64, bool, error)
	// Ecosystem is the row of the ecosystem
	Ecosystem(eco int64) (*sqldb.Ecosystem, error)
	// WalletRow is what the row of 1_keys of the account in ecosystem 1 is: an ecosystem wallet is
	// an account without a key under conditions (B6 design 6.1)
	WalletRow(id int64) (WalletRow, error)
}

// WalletRow is what the row of 1_keys of an ecosystem wallet in ecosystem 1 is (B6 design 6.2, E-8)
type WalletRow int

const (
	// WalletRowControlled is a row without a key under conditions: the form of a wallet
	WalletRowControlled WalletRow = iota
	// WalletRowMissing is no row
	WalletRowMissing
	// WalletRowKeyed is a row with a key
	WalletRowKeyed
	// WalletRowNoConditions is a row without a key and without conditions
	WalletRowNoConditions
)

// ClassifyWalletRow is what a row of 1_keys is, from whether it exists, its key and whether it
// has conditions; a keyed row is keyed whatever its conditions
func ClassifyWalletRow(found bool, pub []byte, conditions bool) WalletRow {
	switch {
	case !found:
		return WalletRowMissing
	case len(pub) != 0:
		return WalletRowKeyed
	case !conditions:
		return WalletRowNoConditions
	}
	return WalletRowControlled
}

func (w WalletRow) String() string {
	switch w {
	case WalletRowControlled:
		return "controlled"
	case WalletRowMissing:
		return "missing"
	case WalletRowKeyed:
		return "keyed"
	case WalletRowNoConditions:
		return "conditions empty"
	}
	return fmt.Sprintf("WalletRow(%d)", int(w))
}

// FeePayer is who pays the fee of a contract transaction (B6 design 5.1): the wallet of a grant
// that applies, otherwise the signer
type FeePayer struct {
	Payer int64
	Type  PaymentType
	// Grant is the grant the wallet pays under, nil when the signer pays
	Grant *sqldb.FeeGrant
	// TokenEco is the ecosystem of the token legs the wallet pays under the grant: that of the
	// transaction for the wallet of an ecosystem, of the token of the contract for a bound wallet.
	// It is 1 when the legs are all of ecosystem 1.
	TokenEco int64
	// Period is the period of the grant at the time of the resolution
	Period int64
}

// Used is what the grant has paid in ecosystem 1 and in the token in the period of the payer: none
// when the grant last paid in an earlier period
func (p FeePayer) Used() (used, tokenUsed decimal.Decimal) {
	if p.Grant == nil || p.Grant.Period != p.Period {
		return decimal.Zero, decimal.Zero
	}
	return p.Grant.Used, p.Grant.TokenUsed
}

// Left is what the grant may still pay in its period in ecosystem 1 and in the token
func (p FeePayer) Left() (left, tokenLeft decimal.Decimal) {
	used, tokenUsed := p.Used()
	return p.Grant.PeriodLimit.Sub(used), p.Grant.TokenPeriodLimit.Sub(tokenUsed)
}

// PaysFee tells the transaction pays a fee: a contract transaction of an ecosystem of a public
// chain, unless pay_free_contract names its contract
func (sc *SmartContract) PaysFee() bool {
	return sc.TxContract != nil && sc.TxSmart.EcosystemID > 0 && !syspar.IsPrivateBlockchain() && sc.payFreeContract()
}

// ResolveFeePayer is who pays the fee of the transaction at the time at, in Unix seconds (B6 design
// 5.1). The candidate wallet is the wallet the contract binds, otherwise the wallet of the
// ecosystem of the transaction. It pays when it granted the signer, the grant is not suspended nor
// expired at the time, and its categories cover the contract; otherwise the signer pays.
func (sc *SmartContract) ResolveFeePayer(r FeeReader, at int64) (FeePayer, error) {
	signer := FeePayer{Payer: sc.TxSmart.KeyID, Type: PaymentType_ContractCaller, TokenEco: consts.DefaultTokenEcosystem}
	var (
		owner    = sc.TxContract.Info().Owner
		wallet   int64
		kind     PaymentType
		tokenEco int64
		err      error
	)
	if owner.WalletID != 0 {
		wallet, kind, tokenEco = owner.WalletID, PaymentType_ContractBinder, owner.TokenID
	} else {
		if wallet, err = r.EcosystemWallet(sc.TxSmart.EcosystemID); err != nil {
			return signer, err
		}
		// a row of the wallet that is not of an account without a key under its conditions makes no
		// keyed account the wallet (B6 design 6.2); it is never silent: each one is a warning of
		// type EcosystemWalletInvalid (E-8)
		if wallet != 0 {
			row, err := r.WalletRow(wallet)
			if err != nil {
				return signer, err
			}
			if row != WalletRowControlled {
				sc.GetLogger().WithFields(log.Fields{"type": consts.EcosystemWalletInvalid, "ecosystem": sc.TxSmart.EcosystemID,
					"wallet": wallet, "reason": row.String()}).Warn("the row of the ecosystem wallet is not of an account without a key under conditions, the signer pays")
				wallet = 0
			}
		}
		kind, tokenEco = PaymentType_EcosystemAddress, sc.TxSmart.EcosystemID
	}
	if wallet == 0 || wallet == signer.Payer {
		return signer, nil
	}
	// a wallet without grants has none of the signer: the transactions of a chain without grants
	// read no grant of their signers, only whether the wallet has any, which is of the block
	if has, err := r.HasGrants(wallet); err != nil || !has {
		return signer, err
	}
	g, err := r.FeeGrant(wallet, signer.Payer)
	if err != nil || g == nil || g.Suspended != 0 || g.ExpiresAt != 0 && at > g.ExpiresAt || g.PeriodSeconds < 1 {
		return signer, err
	}
	category, found, err := r.FeeCategory(owner.TableID)
	if err != nil || !found || category < 0 || category > 62 || g.Categories&(1<<category) == 0 {
		return signer, err
	}
	if tokenEco < consts.DefaultTokenEcosystem {
		tokenEco = consts.DefaultTokenEcosystem
	}
	return FeePayer{Payer: wallet, Type: kind, Grant: g, TokenEco: tokenEco, Period: at / g.PeriodSeconds}, nil
}

// FeeLegs are the payments of the fee of the transaction of txSize bytes the payer makes, with
// their fuel categories and the least of each, vmCost excluded (GetEstimate). They are one leg in
// ecosystem 1 of the storage, expedite and vmCost fees, unless a grant pays and the ecosystem of
// its token has a fee mode that pays the validators in the token for a category: then the wallet
// pays in ecosystem 1 every category, as the fee mode converts them, and in the token the
// categories the fee mode takes in it (B6 design 5.1, decision 4). Each leg is of another
// ecosystem, so a payer has one leg in an ecosystem. The pool and the block take the same legs; the
// block adds the recipients and the fuel rates (fillLeg).
func (sc *SmartContract) FeeLegs(r FeeReader, p FeePayer, txSize int64) ([]*PaymentInfo, error) {
	native, err := r.Ecosystem(consts.DefaultTokenEcosystem)
	if err != nil {
		return nil, err
	}
	leg := func(e *sqldb.Ecosystem) *PaymentInfo {
		return &PaymentInfo{TokenEco: e.ID, FromID: p.Payer, PaymentType: p.Type, Ecosystem: e,
			PayWallet: new(sqldb.Key), Combustion: new(Combustion), FuelCategories: make([]FuelCategory, 0, 3)}
	}
	main := leg(native)
	var feeMode *sqldb.FeeModeInfo
	var token *sqldb.Ecosystem
	if p.Grant != nil && p.TokenEco != consts.DefaultTokenEcosystem {
		if token, err = r.Ecosystem(p.TokenEco); err != nil {
			return nil, err
		}
		if feeMode, err = token.FeeMode(); err != nil {
			return nil, err
		}
	}
	keys := capableKeys(feeMode)
	if keys == nil {
		storage := storageFeeBy(txSize, int32(native.Digits))
		expedite, err := expediteFeeBy(sc.TxSmart.Expedite, int32(native.Digits))
		if err != nil {
			return nil, err
		}
		main.PushFuelCategories(
			NewFuelCategory(FuelType_vmCost_fee, decimal.Zero, GasPayAbleType_Unable, 100),
			NewFuelCategory(FuelType_storage_fee, storage, GasPayAbleType_Unable, 100),
			NewFuelCategory(FuelType_expedite_fee, expedite, GasPayAbleType_Unable, 100),
		)
		return []*PaymentInfo{main}, nil
	}
	// the fees of the categories are of the digits of the token, as the fee mode states them
	storage := storageFeeBy(txSize, int32(token.Digits))
	expedite, err := expediteFeeBy(sc.TxSmart.Expedite, int32(token.Digits))
	if err != nil {
		return nil, err
	}
	shift := int32(native.Digits - token.Digits)
	inToken := leg(token)
	inToken.Combustion = newCombustion(feeMode.Combustion.Flag, feeMode.Combustion.Percent)
	for _, k := range keys {
		flag := feeMode.FeeModeDetail[k]
		var fee decimal.Decimal
		switch k {
		case FuelType_vmCost_fee.String():
		case FuelType_storage_fee.String():
			fee = storage
		case FuelType_expedite_fee.String():
			fee = expedite
		}
		category := NewFuelCategory(FuelType(FuelType_value[k]), fee, GasPayAbleType(flag.FlagToInt()), flag.ConversionRateToFloat())
		if category.Flag == GasPayAbleType_Capable {
			// the validators are paid in the token too, as the fee mode states the fee, but for the
			// expedite fee; the conversion rate applied to the payment of the signer to the wallet,
			// which a grant leaves out
			if category.FuelType != FuelType_expedite_fee {
				inToken.PushFuelCategories(category)
			}
			category.writeDecimal(category.Decimal.Shift(shift))
			if category.FuelType == FuelType_expedite_fee {
				category.writeDecimal(category.Decimal.Div(decimal.NewFromFloat(feeMode.FollowFuel)))
			}
		} else {
			category.writeDecimal(category.Decimal.Shift(shift))
		}
		main.PushFuelCategories(category)
	}
	return []*PaymentInfo{main, inToken}, nil
}

// capableKeys are the fuel categories of the fee mode, sorted, when it takes one of them in its
// token; nil otherwise
func capableKeys(feeMode *sqldb.FeeModeInfo) []string {
	if feeMode == nil {
		return nil
	}
	keys := make([]string, 0, len(feeMode.FeeModeDetail))
	capable := false
	for k, flag := range feeMode.FeeModeDetail {
		if _, ok := FuelType_value[k]; !ok || k == FuelType_UNKNOWN.String() {
			continue
		}
		keys = append(keys, k)
		capable = capable || GasPayAbleType(flag.FlagToInt()) == GasPayAbleType_Capable
	}
	if !capable {
		return nil
	}
	sort.Strings(keys)
	return keys
}

// FeeLeast is the least the legs take of each payer in each ecosystem, vmCost excluded, and of a
// grant in ecosystem 1 and in its token: what a block checks before the transaction runs and the
// pool holds while it waits (B6 design 5.2, 5.3)
func FeeLeast(p FeePayer, legs []*PaymentInfo) (least []FeeAmount, grant, grantToken decimal.Decimal) {
	for _, l := range legs {
		amount := l.GetEstimate()
		least = append(least, FeeAmount{Ecosystem: l.TokenEco, Payer: l.FromID, Amount: amount})
		if p.Grant == nil || l.FromID != p.Payer {
			continue
		}
		if l.TokenEco == consts.DefaultTokenEcosystem {
			grant = grant.Add(amount)
		} else {
			grantToken = grantToken.Add(amount)
		}
	}
	return
}

// FeeAmount is an amount a payer pays in an ecosystem
type FeeAmount struct {
	Ecosystem, Payer int64
	Amount           decimal.Decimal
}

// checkGrantLeft refuses a transaction whose least fee does not fit in what its grant has left
func checkGrantLeft(p FeePayer, legs []*PaymentInfo) error {
	if p.Grant == nil {
		return nil
	}
	_, least, leastToken := FeeLeast(p, legs)
	left, tokenLeft := p.Left()
	if least.GreaterThan(left) || leastToken.GreaterThan(tokenLeft) {
		return fmt.Errorf("%w: grant %d, %s of %s left, %s of %s left in the token", ErrFeeGrantQuota, p.Grant.ID,
			least, left, leastToken, tokenLeft)
	}
	return nil
}

// scFeeReader reads what the payer is resolved of in the state of the transaction
type scFeeReader struct{ sc *SmartContract }

func (r scFeeReader) EcosystemWallet(eco int64) (int64, error) {
	return sqldb.GetEcosystemWallet(r.sc.DbTransaction, eco)
}

func (r scFeeReader) HasGrants(wallet int64) (bool, error) {
	return sqldb.HasFeeGrants(r.sc.DbTransaction, wallet)
}

func (r scFeeReader) FeeGrant(wallet, account int64) (*sqldb.FeeGrant, error) {
	return sqldb.GetFeeGrant(r.sc.DbTransaction, wallet, account)
}

func (r scFeeReader) FeeCategory(contract int64) (int64, bool, error) {
	return sqldb.GetFeeCategory(r.sc.DbTransaction, contract)
}

func (r scFeeReader) WalletRow(id int64) (WalletRow, error) {
	key := &sqldb.Key{}
	found, err := r.sc.keys.Get(r.sc.DbTransaction, key.SetTablePrefix(consts.DefaultTokenEcosystem), id)
	return ClassifyWalletRow(found, key.PublicKey, len(key.Conditions) > 0), err
}

func (r scFeeReader) Ecosystem(eco int64) (*sqldb.Ecosystem, error) {
	e := &sqldb.Ecosystem{}
	found, err := e.Get(r.sc.DbTransaction, eco)
	if err == nil && !found {
		err = fmt.Errorf("ecosystem %d does not exist", eco)
	}
	return e, err
}

// prepareMultiPay resolves the payer of the fee and its legs, before the contract runs (B6 design
// 5.2): each payer has its least fee in each ecosystem, and a grant has it left in its period, or
// the transaction is left out of the block
func (sc *SmartContract) prepareMultiPay() error {
	r := scFeeReader{sc}
	p, err := sc.ResolveFeePayer(r, sc.blockTime())
	if err != nil {
		return err
	}
	legs, err := sc.FeeLegs(r, p, sc.TxSize)
	if err != nil {
		return err
	}
	for _, leg := range legs {
		if err = sc.fillLeg(leg); err != nil {
			return err
		}
		if err = leg.checkVerify(sc); err != nil {
			return err
		}
	}
	if err = checkGrantLeft(p, legs); err != nil {
		return err
	}
	sc.feePayer, sc.multiPays = p, legs
	return nil
}

// fillLeg sets what the block pays the leg to: the validator of the block, the taxes wallet and
// the fuel rate of the ecosystem
func (sc *SmartContract) fillLeg(leg *PaymentInfo) error {
	var follow float64
	if feeMode, err := leg.Ecosystem.FeeMode(); err != nil {
		return err
	} else if feeMode != nil {
		follow = feeMode.FollowFuel
	}
	var err error
	if leg.FuelRate, err = sc.fuelRate(leg.TokenEco, follow); err != nil {
		return err
	}
	if leg.TaxesID, err = sc.taxesWallet(leg.TokenEco); err != nil {
		return err
	}
	leg.ToID = sc.BlockHeader.KeyId
	leg.TaxesSize = syspar.SysInt64(syspar.TaxesSize)
	return nil
}

// updateGrantUsage adds what the wallet paid under the grant, in ecosystem 1 and in the token, to
// the usage of the grant in the period of the transaction (B6 design 5.4), in the success and the
// penalty path alike. A grant the contract deleted is not written.
func (sc *SmartContract) updateGrantUsage(paid, tokenPaid decimal.Decimal) error {
	p := sc.feePayer
	if p.Grant == nil || paid.IsZero() && tokenPaid.IsZero() {
		return nil
	}
	g, err := sqldb.GetFeeGrantByID(sc.DbTransaction, p.Grant.ID)
	if err != nil || g == nil {
		return err
	}
	used, tokenUsed := decimal.Zero, decimal.Zero
	if g.Period == p.Period {
		used, tokenUsed = g.Used, g.TokenUsed
	}
	_, _, _, err = sc.engineWriteRows(purposeFeeGrantUsage, "1_fee_grants", noTarget,
		[]string{"period", "used", "token_used"},
		[]any{p.Period, used.Add(paid).String(), tokenUsed.Add(tokenPaid).String()},
		types.LoadMap(map[string]any{"id": g.ID}), !sc.ChildChain && sc.Rollback, true)
	return err
}
