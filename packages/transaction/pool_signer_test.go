/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package transaction

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/converter"
)

// signerTx is smartTx signed by priv, with the key in the header when header is not nil
func signerTx(t *testing.T, hash string, key, wallet int64, priv []byte, header []byte) *Transaction {
	t.Helper()
	tx := smartTx(hash, key, wallet, "Any", "")
	sc := tx.SmartContract()
	sig, err := crypto.AccountPrivateKey{Algo: crypto.AsymAlgo_ECC_P256, Raw: priv}.Sign(sc.Hash)
	if err != nil {
		t.Fatal(err)
	}
	sc.TxSignature = append(converter.EncodeLength(int64(len(sig))), sig...)
	sc.TxSmart.PublicKey = header
	return tx
}

// admitSigned is the admission of the pool: the signer, then the funds
func admitSigned(t *testing.T, p *Pool, l ledger, tx *Transaction, want error) {
	t.Helper()
	err := checkSigner(tx, l)
	if err == nil {
		admitFunded(t, p, l, tx, want)
		return
	}
	if !errors.Is(err, want) {
		t.Fatalf("%s: %v, want %v", tx.Hash(), err, want)
	}
	if bad, ban := refusal(err); !bad || !ban {
		t.Fatalf("%s: a refusal of the signer rule is a bad transaction", tx.Hash())
	}
}

// TestPoolSignerRule (B6 T13b, D4, D4-1): admission refuses what the signer rule refuses when the
// transaction runs, and nothing else. A granted signer calling a contract a wallet binds, and a
// member whose transaction acts on an account of contracts through CallContractAs, are admitted;
// the account of contracts, or a disabled one, signing for itself is refused, and holds neither
// funds nor a place of its key; a key in the header other than the one the account registered is
// refused unless the registered key makes the signature.
func TestPoolSignerRule(t *testing.T) {
	crypto.InitHashAlgo(crypto.HashAlgo_SHA256.String())
	poolLimits(t, 100, 1<<20, 100, 10)
	privA, keyA, err := crypto.GenAccountKey(crypto.AsymAlgo_ECC_P256)
	if err != nil {
		t.Fatal(err)
	}
	privB, keyB, err := crypto.GenAccountKey(crypto.AsymAlgo_ECC_P256)
	if err != nil {
		t.Fatal(err)
	}
	const member, wallet, controlled, blocked = 11, 9, 12, 13
	l := newFakeLedger()
	for _, k := range []int64{member, wallet, controlled, blocked, 77} {
		l.balances[account(k)] = decimal.NewFromInt(10)
	}
	l.signers[account(member)] = signerRow{found: true, pub: keyA.Bytes()}
	l.signers[account(controlled)] = signerRow{found: true, controlled: true}
	l.signers[account(blocked)] = signerRow{found: true, pub: keyB.Bytes(), disabled: true}
	p := NewPool()

	// admitted: a granted signer calling a bound-wallet contract, the wallet pays
	admitSigned(t, p, l, signerTx(t, "granted", member, wallet, privA, nil), nil)
	// admitted: the member signs, the account of contracts it acts on through CallContractAs is not
	// the signer
	admitSigned(t, p, l, signerTx(t, "callas", member, 0, privA, nil), nil)
	// admitted: the registered key in the header, and the registered key signing under another key
	// in the header, as the execution verifies it with the registered key
	admitSigned(t, p, l, signerTx(t, "header", member, 0, privA, keyA.Bytes()), nil)
	admitSigned(t, p, l, signerTx(t, "other header", member, 0, privA, keyB.Bytes()), nil)
	// admitted: an account the ecosystem does not know, with the key of KeyID (Verify)
	admitSigned(t, p, l, signerTx(t, "new", 77, 0, privB, keyB.Bytes()), nil)

	// refused: the account of contracts signing for itself, a disabled account, and a key in the
	// header other than the registered key making the signature
	admitSigned(t, p, l, signerTx(t, "self", controlled, 0, privB, keyB.Bytes()), ErrPoolSignerControlled)
	admitSigned(t, p, l, signerTx(t, "blocked", blocked, 0, privB, nil), ErrPoolSignerDisabled)
	admitSigned(t, p, l, signerTx(t, "not registered", member, 0, privB, keyB.Bytes()), ErrPoolSignerKey)
	for _, k := range []int64{controlled, blocked} {
		if p.perKey[k] != 0 || !p.held[account(k)].IsZero() {
			t.Fatalf("a refused signer %d holds %d places, %v", k, p.perKey[k], p.held[account(k)])
		}
	}
	if p.perKey[member] != 4 {
		t.Fatalf("the member has %d places", p.perKey[member])
	}

	// a transaction a node signs for a delayed contract is the execution's to check
	node := signerTx(t, "node", controlled, 0, privB, keyB.Bytes())
	node.SmartContract().TxSmart.SignedBy = 5
	if err := checkSigner(node, l); err != nil {
		t.Fatalf("node-signed: %v", err)
	}
}

// The batch reads the row of each signer once
func TestPoolSignerBatchRead(t *testing.T) {
	l := newFakeLedger()
	b := &batchLedger{ledger: l, signers: map[fundsBucket]signerRow{}}
	for range 3 {
		if _, err := b.signer(1, 4); err != nil {
			t.Fatal(err)
		}
	}
	if l.reads != 1 {
		t.Fatalf("%d reads", l.reads)
	}
	l.err = errors.New("down")
	if _, err := b.signer(1, 5); !errors.Is(err, errPoolLedger) {
		t.Fatalf("an error of the ledger: %v", err)
	}
}

// The pool reads the signer from 1_keys: its key, its conditions, blocked or deleted
func TestReadSignerRow(t *testing.T) {
	db := windowDB(t)
	for _, r := range []struct {
		id               int64
		pub              []byte
		conditions       string
		blocked, deleted int64
	}{{-901, []byte{1}, "", 0, 0}, {-902, []byte{}, "@1Withdraw", 0, 0}, {-903, []byte{2}, "", 1, 0}, {-904, []byte{3}, "", 0, 1}} {
		if err := db.Exec(`INSERT INTO "1_keys" (id, account, pub, conditions, blocked, deleted) VALUES (?, ?, ?, ?, ?, ?)`,
			r.id, converter.AddressToString(r.id), r.pub, r.conditions, r.blocked, r.deleted).Error; err != nil {
			t.Fatal(err)
		}
	}
	want := map[int64]signerRow{
		-901: {found: true, pub: []byte{1}},
		-902: {found: true, pub: []byte{}, controlled: true},
		-903: {found: true, pub: []byte{2}, disabled: true},
		-904: {found: true, pub: []byte{3}, disabled: true},
		-905: {},
	}
	for id, w := range want {
		got, err := readSignerRow(1, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.found != w.found || got.controlled != w.controlled || got.disabled != w.disabled || string(got.pub) != string(w.pub) {
			t.Errorf("%d: %+v, want %+v", id, got, w)
		}
	}
}
