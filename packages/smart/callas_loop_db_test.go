/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// TestCallContractAsControlLoop: an account of ecosystem 2 of no key whose conditions name a
// contract of ecosystem 3 is not controlled by it. That contract calls CallContractAs for a
// contract of ecosystem 2, which the entry admits (callAsInScope of the target); the loop over the
// controlling contracts of the account refuses the caller, since it is of a third ecosystem,
// though the conditions name it.
func TestCallContractAsControlLoop(t *testing.T) {
	tx, dbTx := feeTestTx(t)
	// an id that is an address: its last digit checks the others
	account := int64(7600)
	for converter.IDToAddress(account) == `invalid` {
		account++
	}
	require.NoError(t, tx.Exec(`INSERT INTO "1_keys" (id, account, pub, amount, ecosystem, conditions)
		VALUES (?, ?, '', 0, 2, '@3LoopCaller')`, account, converter.AddressToString(account)).Error)
	require.NoError(t, script.GetVM().Compile([]rune(`contract LoopTarget {
		action {
			$result = 1
		}
	}`), &script.OwnerInfo{StateID: 2}))
	sc := &SmartContract{
		DbTransaction: dbTx,
		VM:            script.GetVM(),
		TxSmart:       &types.SmartTransaction{Header: &types.Header{EcosystemID: 2}, MaxSum: "100000"},
		TxContract:    &Contract{Name: "@2Tx", Extend: map[string]any{}, StackCont: []any{"@3LoopCaller"}},
	}
	_, err := CallContractAs(sc, nil, converter.AddressToString(account), "@2LoopTarget", "{}")
	require.EqualError(t, err, fmt.Sprintf(eCallAsCaller, converter.AddressToString(account)))
}
