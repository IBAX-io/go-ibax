/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package transaction

import (
	"errors"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/smart"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
)

type fakeLedger struct {
	balances map[fundsBucket]decimal.Decimal
	limits   map[fundsBucket]decimal.Decimal
	counts   map[fundsBucket]int64
	signers  map[fundsBucket]signerRow
	wallets  map[int64]int64
	grants   map[[2]int64]*sqldb.FeeGrant
	cats     map[int64]int64
	ecos     map[int64]*sqldb.Ecosystem
	reads    int
	err      error
}

func newFakeLedger() *fakeLedger {
	return &fakeLedger{balances: map[fundsBucket]decimal.Decimal{}, limits: map[fundsBucket]decimal.Decimal{},
		counts: map[fundsBucket]int64{}, signers: map[fundsBucket]signerRow{}, wallets: map[int64]int64{},
		grants: map[[2]int64]*sqldb.FeeGrant{}, cats: map[int64]int64{}, ecos: map[int64]*sqldb.Ecosystem{}}
}

func (l *fakeLedger) EcosystemWallet(eco int64) (int64, error) {
	l.reads++
	return l.wallets[eco], l.err
}

func (l *fakeLedger) WalletRow(id int64) (smart.WalletRow, error) { return walletRow(l, id) }

// ecosystemWallet makes the account the wallet of the ecosystem, an account without a key under
// conditions
func (l *fakeLedger) ecosystemWallet(eco, id int64) {
	l.wallets[eco] = id
	l.signers[account(id)] = signerRow{found: true, controlled: true}
}

func (l *fakeLedger) HasGrants(wallet int64) (bool, error) {
	l.reads++
	for k := range l.grants {
		if k[0] == wallet {
			return true, l.err
		}
	}
	return false, l.err
}

func (l *fakeLedger) FeeGrant(wallet, account int64) (*sqldb.FeeGrant, error) {
	l.reads++
	return l.grants[[2]int64{wallet, account}], l.err
}

func (l *fakeLedger) FeeCategory(contract int64) (int64, bool, error) {
	l.reads++
	c, ok := l.cats[contract]
	return c, ok, l.err
}

// Ecosystem is of 0 digits and no fee mode unless set
func (l *fakeLedger) Ecosystem(eco int64) (*sqldb.Ecosystem, error) {
	l.reads++
	if e, ok := l.ecos[eco]; ok {
		return e, l.err
	}
	return &sqldb.Ecosystem{ID: eco}, l.err
}

// grant is a grant of the wallet to the account of the categories, with limits of ecosystem 1 and
// of the token, a period of a day
func (l *fakeLedger) grant(id, wallet, account, categories int64, limit, tokenLimit int64) *sqldb.FeeGrant {
	g := &sqldb.FeeGrant{ID: id, Payer: wallet, Account: account, Categories: categories, PeriodSeconds: 86400,
		PeriodLimit: decimal.NewFromInt(limit), TokenPeriodLimit: decimal.NewFromInt(tokenLimit)}
	l.grants[[2]int64{wallet, account}] = g
	return g
}

func (l *fakeLedger) account(eco, key int64) (decimal.Decimal, decimal.Decimal, error) {
	l.reads++
	k := fundsBucket{eco: eco, key: key}
	limit, ok := l.limits[k]
	if !ok {
		limit = l.balances[k]
	}
	return l.balances[k], limit, l.err
}

func (l *fakeLedger) outputs(eco, key int64) (decimal.Decimal, int64, error) {
	l.reads++
	k := fundsBucket{eco: eco, key: key, outputs: true}
	return l.balances[k], l.counts[k], l.err
}

func (l *fakeLedger) signer(eco, key int64) (signerRow, error) {
	l.reads++
	return l.signers[fundsBucket{eco: eco, key: key}], l.err
}

// smartTx is a transaction of the key that calls a contract the wallet binds, 0 for none
func smartTx(hash string, key, wallet int64, contract, expedite string) *Transaction {
	now := time.Now().Unix()
	return &Transaction{
		FullData: []byte("data of " + hash),
		Inner: &SmartTransactionParser{SmartContract: &smart.SmartContract{
			Hash:      []byte(hash),
			Timestamp: now * 1000,
			TxContract: &smart.Contract{Name: contract, Block: &script.CodeBlock{
				Info: &script.ContractInfo{Owner: &script.OwnerInfo{WalletID: wallet}}}},
			TxSmart: &types.SmartTransaction{Header: &types.Header{KeyID: key, Time: now, EcosystemID: 1},
				Expedite: expedite},
		}},
	}
}

func selfTx(hash string, key int64, value, source, target string) *Transaction {
	t := smartTx(hash, key, 0, "", "")
	ts := t.SmartContract().TxSmart
	ts.TransferSelf = &types.TransferSelf{Value: value, Source: source, Target: target}
	t.SmartContract().TxContract = nil
	return t
}

func utxoTx(hash string, key, eco int64) *Transaction {
	t := smartTx(hash, key, 0, "", "")
	ts := t.SmartContract().TxSmart
	ts.UTXO = &types.UTXO{ToID: 1, Value: "1"}
	ts.EcosystemID = eco
	t.SmartContract().TxContract = nil
	return t
}

func admitFunded(t *testing.T, p *Pool, l ledger, tx *Transaction, want error) {
	t.Helper()
	f, err := fundsOf(tx, l)
	taken := err == nil
	if taken {
		err = p.take(tx, RateClient, time.Now().Unix(), f)
	}
	if !errors.Is(err, want) {
		t.Fatalf("%s: %v, want %v", tx.Hash(), err, want)
	}
	if taken {
		requireStatus(t, p, tx, want)
	}
}

func account(key int64) fundsBucket { return fundsBucket{eco: 1, key: key} }

// A contract transaction holds its least fee of the account of the signer, or of the wallet the
// contract binds when it granted the signer, while it is in the pool: the account takes as many as
// its balance pays for. A bound wallet pays for no signer it did not grant (B6 D2, T8).
func TestPoolFundsContract(t *testing.T) {
	poolLimits(t, 100, 1<<20, 100, 10)
	l := newFakeLedger()
	// the least fee is 1 of the size, 2 with an expedite of 1, of 0 digits
	l.balances[account(1)] = decimal.NewFromInt(3)
	l.balances[account(9)] = decimal.NewFromInt(1)
	l.cats[0] = 0
	l.grant(1, 9, 2, 1, 100, 0)
	l.grant(2, 9, 3, 1, 100, 0)
	p := NewPool()
	admitFunded(t, p, l, smartTx("a", 1, 0, "Any", "1"), nil)
	admitFunded(t, p, l, smartTx("b", 1, 0, "Any", ""), nil)
	admitFunded(t, p, l, smartTx("c", 1, 0, "Any", ""), ErrPoolNoFunds)
	admitFunded(t, p, l, smartTx("none", 2, 0, "Any", ""), ErrPoolNoFunds)
	admitFunded(t, p, l, smartTx("not granted", 4, 9, "Any", ""), ErrPoolNoFunds)
	admitFunded(t, p, l, smartTx("bound", 2, 9, "Any", ""), nil)
	admitFunded(t, p, l, smartTx("bound2", 3, 9, "Any", ""), ErrPoolNoFunds)
	if got := p.held[account(1)]; !got.Equal(decimal.NewFromInt(3)) {
		t.Fatalf("held %v", got)
	}
	p.Remove([][]byte{[]byte("a")})
	if got := p.held[account(1)]; !got.Equal(decimal.NewFromInt(1)) {
		t.Fatalf("held after the block of a %v", got)
	}
	admitFunded(t, p, l, smartTx("c", 1, 0, "Any", ""), nil)
	p.Bad([]byte("b"), "bad")
	p.Remove([][]byte{[]byte("c"), []byte("bound")})
	if len(p.held) != 0 {
		t.Fatalf("held after removal %v", p.held)
	}
}

// The most an account pays in a transaction bounds the fee of each, not of all
func TestPoolFundsLimit(t *testing.T) {
	poolLimits(t, 100, 1<<20, 100, 10)
	l := newFakeLedger()
	l.balances[account(1)] = decimal.NewFromInt(10)
	l.limits[account(1)] = decimal.NewFromInt(1)
	p := NewPool()
	admitFunded(t, p, l, smartTx("a", 1, 0, "Any", "1"), ErrPoolNoFunds)
	for _, h := range []string{"b", "c", "d"} {
		admitFunded(t, p, l, smartTx(h, 1, 0, "Any", ""), nil)
	}
}

// An evidence a validator signs pays nothing, so it needs no balance, as a block runs it
func TestPoolFundsFree(t *testing.T) {
	poolLimits(t, 100, 1<<20, 100, 10)
	l := newFakeLedger()
	p := NewPool()
	tx := smartTx("evidence", 1, 0, smart.BftEvidenceContract, "")
	tx.SmartContract().TxSmart.SignedBy = 5
	admitFunded(t, p, l, tx, nil)
	if p.Len() != 1 || len(p.held) != 0 {
		t.Fatalf("pool %d, held %v", p.Len(), p.held)
	}
}

// A transfer to oneself holds its value of the balance it moves
func TestPoolFundsTransferSelf(t *testing.T) {
	poolLimits(t, 100, 1<<20, 100, 10)
	l := newFakeLedger()
	l.balances[account(1)] = decimal.NewFromInt(5)
	l.balances[fundsBucket{eco: 1, key: 1, outputs: true}] = decimal.NewFromInt(2)
	p := NewPool()
	admitFunded(t, p, l, selfTx("a", 1, "3", "Account", "UTXO"), nil)
	admitFunded(t, p, l, selfTx("b", 1, "3", "Account", "UTXO"), ErrPoolNoFunds)
	admitFunded(t, p, l, selfTx("c", 1, "2", "account", "utxo"), nil)
	admitFunded(t, p, l, selfTx("d", 1, "2", "UTXO", "Account"), nil)
	admitFunded(t, p, l, selfTx("e", 1, "1", "UTXO", "Account"), ErrPoolNoFunds)
	admitFunded(t, p, l, selfTx("zero", 1, "0", "Account", "UTXO"), ErrPoolNoFunds)
	admitFunded(t, p, l, selfTx("nan", 1, "x", "Account", "UTXO"), ErrPoolNoFunds)
	admitFunded(t, p, l, selfTx("where", 1, "1", "Account", "Account"), ErrPoolNoFunds)
}

// A transfer of unspent outputs takes its fee of them, so the account needs some in ecosystem 1
// and in that of the transfer
func TestPoolFundsUTXO(t *testing.T) {
	poolLimits(t, 100, 1<<20, 100, 10)
	l := newFakeLedger()
	l.counts[fundsBucket{eco: 1, key: 1, outputs: true}] = 1
	l.counts[fundsBucket{eco: 2, key: 2, outputs: true}] = 1
	l.counts[fundsBucket{eco: 1, key: 3, outputs: true}] = 1
	l.counts[fundsBucket{eco: 2, key: 3, outputs: true}] = 1
	p := NewPool()
	admitFunded(t, p, l, utxoTx("a", 1, 1), nil)
	admitFunded(t, p, l, utxoTx("b", 1, 2), ErrPoolNoFunds)
	admitFunded(t, p, l, utxoTx("c", 2, 2), ErrPoolNoFunds)
	admitFunded(t, p, l, utxoTx("d", 3, 2), nil)
	admitFunded(t, p, l, utxoTx("e", 4, 1), ErrPoolNoFunds)
}

// Under grants the wallet holds the least fees of all the signers it pays for in one bucket (B6
// T6), and each grant holds them within what it has left of its period, apart from the balance of
// the wallet (B6 design 5.3)
func TestPoolFundsGrant(t *testing.T) {
	poolLimits(t, 100, 1<<20, 100, 10)
	l := newFakeLedger()
	const ecoWallet, bound = 50, 60
	l.ecosystemWallet(1, ecoWallet)
	l.cats[0] = 0
	l.balances[account(ecoWallet)] = decimal.NewFromInt(2)
	l.balances[account(bound)] = decimal.NewFromInt(100)
	for _, k := range []int64{11, 12, 13} {
		l.grant(k, ecoWallet, k, 1, 100, 0)
	}
	l.grant(14, bound, 14, 1, 2, 0)
	p := NewPool()

	f, err := fundsOf(smartTx("parts", 11, 0, "Any", ""), l)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.parts) != 2 || f.parts[0].bucket != account(ecoWallet) || !f.parts[0].amount.Equal(decimal.NewFromInt(1)) ||
		f.parts[1].bucket != grantBucket(11, time.Now().Unix()/86400, false) || !f.parts[1].limit.Equal(decimal.NewFromInt(100)) {
		t.Fatalf("the parts of a granted transaction: %+v", f.parts)
	}

	admitFunded(t, p, l, smartTx("s11", 11, 0, "Any", ""), nil)
	admitFunded(t, p, l, smartTx("s12", 12, 0, "Any", ""), nil)
	admitFunded(t, p, l, smartTx("s13", 13, 0, "Any", ""), ErrPoolNoFunds)

	// the grant of 2 a period takes two transactions of 1, the wallet has more
	admitFunded(t, p, l, smartTx("g1", 14, bound, "Any", ""), nil)
	admitFunded(t, p, l, smartTx("g2", 14, bound, "Any", ""), nil)
	admitFunded(t, p, l, smartTx("g3", 14, bound, "Any", ""), ErrPoolNoFunds)

	// what the grant used of its period is not left to hold
	g := l.grants[[2]int64{bound, 14}]
	g.Period, g.Used = time.Now().Unix()/86400, decimal.NewFromInt(2)
	if f, err = fundsOf(smartTx("g4", 14, bound, "Any", ""), l); err != nil {
		t.Fatal(err)
	}
	if !f.parts[1].limit.IsZero() {
		t.Fatalf("left %s", f.parts[1].limit)
	}
}

// A batch reads each balance once, and an error of reading one is the node's, not the
// transaction's
func TestPoolFundsLedger(t *testing.T) {
	l := newFakeLedger()
	l.balances[account(1)] = decimal.NewFromInt(5)
	saved := poolLedger
	t.Cleanup(func() { poolLedger = saved })
	poolLedger = l
	b := newBatchLedger()
	for _, h := range []string{"a", "b", "c"} {
		if _, err := fundsOf(smartTx(h, 1, 0, "Any", ""), b); err != nil {
			t.Fatal(err)
		}
	}
	// the wallet of the ecosystem, the ecosystem, the balance of the signer
	if l.reads != 3 {
		t.Fatalf("reads %d", l.reads)
	}
	l.err = errors.New("no database")
	_, err := fundsOf(smartTx("d", 2, 0, "Any", ""), b)
	if !errors.Is(err, errPoolLedger) {
		t.Fatalf("an error of the ledger: %v", err)
	}
	for _, c := range []struct {
		err       error
		bad, bans bool
	}{{err, false, false}, {ErrPoolNoFunds, true, false}, {ErrDuplicatedTx, false, false}, {ErrEarlyTime, true, true}} {
		if bad, ban := refusal(c.err); bad != c.bad || ban != c.bans {
			t.Fatalf("%v: bad %v, ban %v", c.err, bad, ban)
		}
	}
}
