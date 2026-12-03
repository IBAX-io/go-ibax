/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package transaction

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/utils"
)

var (
	// ErrPoolSignerControlled refuses a transaction an account controlled by contracts signs, as
	// CheckTxSign refuses it when it runs
	ErrPoolSignerControlled = errors.New("the account is controlled by contracts and signs no transaction")
	// ErrPoolSignerDisabled refuses a transaction a blocked or deleted account signs, as
	// CheckTxSign refuses it when it runs
	ErrPoolSignerDisabled = errors.New("the account is disabled in the ecosystem")
	// ErrPoolSignerKey refuses a transaction whose signature does not hold with the key the account
	// registered, the only key it signs with when it runs
	ErrPoolSignerKey = errors.New("the signature does not verify with the key the account registered")
)

// signerRow is what the pool reads of the row of 1_keys of the account that signs a transaction
type signerRow struct {
	found      bool
	pub        []byte
	controlled bool
	disabled   bool
}

// keyRead is what the pool reads of a row of 1_keys: the signer of a transaction and the balance
// of a payer, which are of one row when the signer pays in the ecosystem of the transaction
type keyRead struct {
	signer         signerRow
	balance, limit decimal.Decimal
}

// readKeyRow reads the row of the account in the ecosystem once for its signer and its balance;
// an account without a row has none of either
func readKeyRow(eco, key int64) (keyRead, error) {
	k := &sqldb.Key{}
	found, err := k.SetTablePrefix(eco).Get(nil, key)
	if err != nil || !found {
		return keyRead{}, err
	}
	balance, _ := decimal.NewFromString(k.Amount)
	return keyRead{signer: signerRow{found: true, pub: k.PublicKey, controlled: len(k.Conditions) > 0, disabled: k.Disable()},
		balance: balance, limit: k.CapableAmount()}, nil
}

// checkSigner refuses at admission what the signer rule refuses when the transaction runs
// (CheckTxSign, AccountAlgorithmSet.Signer; B6 design 6.5, D4): an account controlled by
// contracts, a disabled one, and a key in the header other than the key the account registered
// that does not make its signature. The key in the header of an account without a registered key
// is the key of KeyID (Verify). A transaction a node signs for a delayed contract is the
// execution's to check, as is the signer the ecosystem does not know.
func checkSigner(t *Transaction, l ledger) error {
	if !t.IsSmartContract() {
		return nil
	}
	sc := t.SmartContract()
	ts := sc.TxSmart
	if ts.SignedBy != 0 {
		return nil
	}
	r, err := l.row(ts.EcosystemID, ts.KeyID)
	row := r.signer
	if err != nil || !row.found {
		return err
	}
	account := converter.AddressToString(ts.KeyID)
	switch {
	case row.controlled:
		return fmt.Errorf("%w: %s", ErrPoolSignerControlled, account)
	case row.disabled:
		return fmt.Errorf("%w: %s in ecosystem %d", ErrPoolSignerDisabled, account, ts.EcosystemID)
	case len(row.pub) == 0 || len(ts.PublicKey) == 0 || bytes.Equal(row.pub, ts.PublicKey):
		// Validate verified the signature with the registered key or with this one
		return nil
	}
	key, err := crypto.ParseAccountKey(row.pub)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPoolSignerKey, err)
	}
	signature, err := utils.TxSignature(sc.TxSignature)
	if err != nil {
		return err
	}
	if ok, _ := key.Verify(sc.Hash, signature); !ok {
		return fmt.Errorf("%w: %s", ErrPoolSignerKey, account)
	}
	return nil
}
