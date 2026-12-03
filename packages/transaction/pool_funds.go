/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package transaction

import (
	"errors"
	"fmt"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/faults"
	"github.com/IBAX-io/go-ibax/packages/smart"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
)

// ErrPoolNoFunds refuses a transaction of a client or another node whose account has less than a
// block takes of it, beyond what its transactions in the pool take
var ErrPoolNoFunds = errors.New("the account has not the funds of the transaction, beyond those of its transactions in the pool")

// errPoolLedger is an error of the node reading a balance, not of the transaction
var errPoolLedger = errors.New("reading the balance of the transaction")

func ledgerError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errPoolLedger, err)
}

// fundsBucket is a balance the transactions in the pool draw on: of an account, or of its unspent
// outputs, in an ecosystem; or what a fee grant has left in a period, in ecosystem 1 or in its
// token (B6 design 5.3), the grant key, the period eco
type fundsBucket struct {
	eco, key int64
	outputs  bool
	grant    bool
	token    bool
}

// grantBucket is the bucket of what the grant has left in the period, in its token for token
func grantBucket(grant, period int64, token bool) fundsBucket {
	return fundsBucket{eco: period, key: grant, grant: true, token: token}
}

// funds is what a transaction of a client or another node takes of balances, which the pool
// checks before it takes the transaction: a block runs the transaction only when each balance has
// as much. The least fee of a contract of each payer in each ecosystem, and of the grant that pays
// it; the value a transfer to oneself moves; a transfer of unspent outputs takes its fee of what
// they hold, so it needs some and holds none.
type funds struct {
	parts []fundsPart
}

// fundsPart is what the transaction takes of one balance
type fundsPart struct {
	bucket  fundsBucket
	amount  decimal.Decimal // what the transaction holds of the balance while it is in the pool
	limit   decimal.Decimal // the most the balance pays in a transaction
	balance decimal.Decimal
}

// ledger reads the balances the pool checks
type ledger interface {
	// account is the balance of the account and the most it pays in a transaction
	account(eco, key int64) (balance, limit decimal.Decimal, err error)
	// outputs is what the unspent outputs of the account hold, and how many they are
	outputs(eco, key int64) (decimal.Decimal, int64, error)
	// signer is the row of 1_keys of the account that signs a transaction
	signer(eco, key int64) (signerRow, error)
	// the reads of the payer of a fee, of the last block
	smart.FeeReader
}

type dbLedger struct{}

func (dbLedger) account(eco, key int64) (decimal.Decimal, decimal.Decimal, error) {
	k := &sqldb.Key{}
	found, err := k.SetTablePrefix(eco).GetState(nil, key)
	if err != nil || !found {
		return decimal.Zero, decimal.Zero, err
	}
	balance, _ := decimal.NewFromString(k.Amount)
	return balance, k.CapableAmount(), nil
}

func (dbLedger) outputs(eco, key int64) (decimal.Decimal, int64, error) {
	var row struct {
		Amount decimal.Decimal
		Count  int64
	}
	err := sqldb.GetDB(nil).Table((&sqldb.SpentInfo{}).TableName()).
		Select("coalesce(sum(output_value),'0') amount, count(*) count").
		Where("input_tx_hash is NULL AND output_key_id = ? AND ecosystem = ?", key, eco).Take(&row).Error
	return row.Amount, row.Count, err
}

func (dbLedger) signer(eco, key int64) (signerRow, error) { return readSignerRow(eco, key) }

func (dbLedger) EcosystemWallet(eco int64) (int64, error) { return sqldb.GetEcosystemWallet(nil, eco) }

func (l dbLedger) WalletRow(id int64) (smart.WalletRow, error) { return walletRow(l, id) }

// walletRow is what the row of the account in ecosystem 1 is, as the ledger reads the row of a
// signer
func walletRow(l interface {
	signer(eco, key int64) (signerRow, error)
}, id int64) (smart.WalletRow, error) {
	r, err := l.signer(consts.DefaultTokenEcosystem, id)
	return smart.ClassifyWalletRow(r.found, r.pub, r.controlled), err
}

func (dbLedger) HasGrants(wallet int64) (bool, error) { return sqldb.HasFeeGrants(nil, wallet) }

func (dbLedger) FeeGrant(wallet, account int64) (*sqldb.FeeGrant, error) {
	return sqldb.GetFeeGrant(nil, wallet, account)
}

func (dbLedger) FeeCategory(contract int64) (int64, bool, error) {
	return sqldb.GetFeeCategory(nil, contract)
}

func (dbLedger) Ecosystem(eco int64) (*sqldb.Ecosystem, error) {
	e := &sqldb.Ecosystem{}
	found, err := e.Get(nil, eco)
	if err == nil && !found {
		err = fmt.Errorf("ecosystem %d does not exist", eco)
	}
	return e, err
}

// poolLedger is the ledger of the pool of the node
var poolLedger ledger = dbLedger{}

// batchLedger reads each balance once for the transactions a batch brings; its errors are
// errPoolLedger
type batchLedger struct {
	ledger
	accounts map[fundsBucket][2]decimal.Decimal
	outs     map[fundsBucket]outputsRead
	signers  map[fundsBucket]signerRow
	wallets  map[int64]int64
	has      map[int64]bool
	grants   map[[2]int64]*sqldb.FeeGrant
	cats     map[int64]categoryRead
	ecos     map[int64]*sqldb.Ecosystem
}

type categoryRead struct {
	category int64
	found    bool
}

type outputsRead struct {
	amount decimal.Decimal
	count  int64
}

func newBatchLedger() *batchLedger {
	return &batchLedger{ledger: poolLedger, accounts: make(map[fundsBucket][2]decimal.Decimal),
		outs: make(map[fundsBucket]outputsRead), signers: make(map[fundsBucket]signerRow),
		wallets: make(map[int64]int64), has: make(map[int64]bool), grants: make(map[[2]int64]*sqldb.FeeGrant),
		cats: make(map[int64]categoryRead), ecos: make(map[int64]*sqldb.Ecosystem)}
}

func (b *batchLedger) account(eco, key int64) (decimal.Decimal, decimal.Decimal, error) {
	k := fundsBucket{eco: eco, key: key}
	if r, ok := b.accounts[k]; ok {
		return r[0], r[1], nil
	}
	balance, limit, err := b.ledger.account(eco, key)
	if err == nil {
		b.accounts[k] = [2]decimal.Decimal{balance, limit}
	}
	return balance, limit, ledgerError(err)
}

func (b *batchLedger) outputs(eco, key int64) (decimal.Decimal, int64, error) {
	k := fundsBucket{eco: eco, key: key, outputs: true}
	if r, ok := b.outs[k]; ok {
		return r.amount, r.count, nil
	}
	amount, count, err := b.ledger.outputs(eco, key)
	if err == nil {
		b.outs[k] = outputsRead{amount, count}
	}
	return amount, count, ledgerError(err)
}

func (b *batchLedger) signer(eco, key int64) (signerRow, error) {
	k := fundsBucket{eco: eco, key: key}
	if r, ok := b.signers[k]; ok {
		return r, nil
	}
	r, err := b.ledger.signer(eco, key)
	if err == nil {
		b.signers[k] = r
	}
	return r, ledgerError(err)
}

func (b *batchLedger) WalletRow(id int64) (smart.WalletRow, error) { return walletRow(b, id) }

func (b *batchLedger) EcosystemWallet(eco int64) (int64, error) {
	if w, ok := b.wallets[eco]; ok {
		return w, nil
	}
	w, err := b.ledger.EcosystemWallet(eco)
	if err == nil {
		b.wallets[eco] = w
	}
	return w, ledgerError(err)
}

func (b *batchLedger) HasGrants(wallet int64) (bool, error) {
	if has, ok := b.has[wallet]; ok {
		return has, nil
	}
	has, err := b.ledger.HasGrants(wallet)
	if err == nil {
		b.has[wallet] = has
	}
	return has, ledgerError(err)
}

func (b *batchLedger) FeeGrant(wallet, account int64) (*sqldb.FeeGrant, error) {
	k := [2]int64{wallet, account}
	if g, ok := b.grants[k]; ok {
		return g, nil
	}
	g, err := b.ledger.FeeGrant(wallet, account)
	if err == nil {
		b.grants[k] = g
	}
	return g, ledgerError(err)
}

func (b *batchLedger) FeeCategory(contract int64) (int64, bool, error) {
	if c, ok := b.cats[contract]; ok {
		return c.category, c.found, nil
	}
	category, found, err := b.ledger.FeeCategory(contract)
	if err == nil {
		b.cats[contract] = categoryRead{category, found}
	}
	return category, found, ledgerError(err)
}

func (b *batchLedger) Ecosystem(eco int64) (*sqldb.Ecosystem, error) {
	if e, ok := b.ecos[eco]; ok {
		return e, nil
	}
	e, err := b.ledger.Ecosystem(eco)
	if err == nil {
		b.ecos[eco] = e
	}
	return e, ledgerError(err)
}

// fundsOf is what the transaction takes of balances, nil if none; it is ErrPoolNoFunds when a
// balance has less than a block takes of it
func fundsOf(t *Transaction, l ledger) (*funds, error) {
	if !t.IsSmartContract() {
		return nil, nil
	}
	sc := t.SmartContract()
	ts := sc.TxSmart
	switch {
	case ts.TransferSelf != nil:
		self := ts.TransferSelf
		value, err := decimal.NewFromString(self.Value)
		if err != nil || !value.IsPositive() {
			return nil, ErrPoolNoFunds
		}
		f := fundsPart{bucket: fundsBucket{eco: ts.EcosystemID, key: ts.KeyID}, amount: value, limit: value}
		switch {
		case strings.EqualFold(self.Source, "Account") && strings.EqualFold(self.Target, "UTXO"):
			f.balance, _, err = l.account(f.bucket.eco, f.bucket.key)
		case strings.EqualFold(self.Source, "UTXO") && strings.EqualFold(self.Target, "Account"):
			f.bucket.outputs = true
			f.balance, _, err = l.outputs(f.bucket.eco, f.bucket.key)
		default:
			return nil, ErrPoolNoFunds
		}
		return &funds{parts: []fundsPart{f}}, err
	case ts.UTXO != nil:
		for _, eco := range []int64{ts.EcosystemID, consts.DefaultTokenEcosystem} {
			_, count, err := l.outputs(eco, ts.KeyID)
			if err != nil {
				return nil, err
			}
			if count == 0 {
				return nil, ErrPoolNoFunds
			}
		}
		return nil, nil
	}
	if !sc.PaysFee() {
		return nil, nil
	}
	// the one resolution of the payer and the legs the block takes (B6 design 5.1), at the time
	// of the node: the grant has not expired, and the period is that of now
	p, err := sc.ResolveFeePayer(l, faults.Now().Unix())
	if err != nil {
		return nil, err
	}
	legs, err := sc.FeeLegs(l, p, t.Inner.txSize())
	if err != nil {
		return nil, err
	}
	least, grant, grantToken := smart.FeeLeast(p, legs)
	f := &funds{parts: make([]fundsPart, 0, len(least)+2)}
	for _, a := range least {
		part := fundsPart{bucket: fundsBucket{eco: a.Ecosystem, key: a.Payer}, amount: a.Amount}
		if part.balance, part.limit, err = l.account(a.Ecosystem, a.Payer); err != nil {
			return nil, err
		}
		f.parts = append(f.parts, part)
	}
	if p.Grant != nil {
		left, tokenLeft := p.Left()
		f.parts = append(f.parts, fundsPart{bucket: grantBucket(p.Grant.ID, p.Period, false), amount: grant,
			limit: left, balance: left})
		if len(legs) > 1 {
			f.parts = append(f.parts, fundsPart{bucket: grantBucket(p.Grant.ID, p.Period, true), amount: grantToken,
				limit: tokenLeft, balance: tokenLeft})
		}
	}
	return f, nil
}

// refusal is how the pool takes an error of Check or of fundsOf: a bad transaction counts for the
// ban of its account, one without its funds does not, and an error of reading a balance is the
// node's, so the transaction is not bad, as one a block took already is not
func refusal(err error) (bad, ban bool) {
	switch {
	case errors.Is(err, errPoolLedger):
		return false, false
	case errors.Is(err, ErrPoolNoFunds):
		return true, false
	case errors.Is(err, ErrDuplicatedTx):
		// another node relays a transaction after the block that took it
		return false, false
	}
	return true, true
}

// hold reports whether each balance of the transaction has its funds, beyond what the
// transactions in the pool hold of it
func (p *Pool) hold(f *funds) bool {
	if f == nil {
		return true
	}
	for _, part := range f.parts {
		if !part.amount.LessThanOrEqual(part.limit) || !p.held[part.bucket].Add(part.amount).LessThanOrEqual(part.balance) {
			return false
		}
	}
	return true
}

// holdFunds adds what the transaction holds of each balance, or takes it back for sign -1
func (p *Pool) holdFunds(f *funds, sign int64) {
	for _, part := range f.parts {
		held := p.held[part.bucket].Add(part.amount.Mul(decimal.NewFromInt(sign)))
		if !held.IsPositive() {
			delete(p.held, part.bucket)
			continue
		}
		p.held[part.bucket] = held
	}
}
