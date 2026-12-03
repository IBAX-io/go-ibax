/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/
package smart

import (
	"testing"

	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
	"github.com/stretchr/testify/require"
)

type TestSmart struct {
	Input  string
	Output string
}

func TestNewContract(t *testing.T) {
	test := []TestSmart{
		{`contract NewCitizen {
			data {
				Public bytes
				MyVal  string
			}
			 func conditions {
				Println( "Front")
				//$tmp = "Test string"
//				Println("NewCitizen Front", $tmp, $key_id, $ecosystem_id, $PublicKey )
			}
			settings {
				abc = 123
			}
			func action {
//				Println("NewCitizen Main", $tmp, $type, $key_id )
//				DBInsert(Sprintf( "%d_citizens", $ecosystem_id), "public_key,block_id", $PublicKey, $block)
			}
}			
		`, ``},
	}
	owner := script.OwnerInfo{
		StateID:  1,
		Active:   false,
		TableID:  1,
		WalletID: 0,
		TokenID:  0,
	}
	InitVM()
	for _, item := range test {
		if err := script.GetVM().Compile([]rune(item.Input), &owner); err != nil {
			t.Error(err)
		}
	}
	cnt := GetContract(`NewCitizen`, 1)
	cfunc := cnt.GetFunc(`conditions`)
	_, err := script.VMRun(script.GetVM(), cfunc, nil, map[string]any{}, nil)
	if err != nil {
		t.Error(err)
	}
}

func TestCheckAppend(t *testing.T) {
	appendTestContract := `contract AppendTest {
		action {
			var list array
			list = Append(list, "naw_value")
			Println(list)
		}
	}`

	owner := script.OwnerInfo{
		StateID:  1,
		Active:   false,
		TableID:  1,
		WalletID: 0,
		TokenID:  0,
	}

	require.NoError(t, script.GetVM().Compile([]rune(appendTestContract), &owner))

	cnt := GetContract("AppendTest", 1)
	cfunc := cnt.GetFunc("action")

	_, err := script.VMRun(script.GetVM(), cfunc, nil, map[string]any{}, nil)
	require.NoError(t, err)
}

// The conditions ContractConditions runs see the stack of the transaction, its contract first and
// theirs last, as the code of the transaction's contract does
func TestContractConditionsStack(t *testing.T) {
	InitVM()
	owner := script.OwnerInfo{StateID: 1, TableID: 1}
	require.NoError(t, script.GetVM().Compile([]rune(`contract StackTx {
		action {
		}
	}`), &owner))
	require.NoError(t, script.GetVM().Compile([]rune(`contract StackCondition {
		conditions {
			if Join($stack, ",") != "@1StackTx,@1StackCondition" {
				error "unexpected stack"
			}
		}
	}`), &owner))

	sc := &SmartContract{
		VM:         script.GetVM(),
		TxSmart:    &types.SmartTransaction{Header: &types.Header{EcosystemID: 1}, MaxSum: "100000"},
		TxContract: &Contract{Name: "@1StackTx", Extend: map[string]any{}},
		Key:        &sqldb.Key{},
	}
	require.NoError(t, sc.AppendStack("@1StackTx"))
	ok, err := ContractConditions(sc, "@1StackCondition")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []any{"@1StackTx"}, sc.TxContract.StackCont)
}

// The founder alone writes the parameters of an ecosystem out of DAO mode; in DAO mode the
// permissions of the tables do, the founder no more than any other key
func TestParamsFounderGate(t *testing.T) {
	for _, c := range []struct {
		mode, key, founder int64
		gated, allowed     bool
	}{
		{1, 7, 7, true, true},
		{1, 8, 7, true, false},
		{1, 0, 0, true, false},
		{0, 7, 7, true, true},
		{2, 7, 7, false, false},
		{2, 8, 7, false, false},
	} {
		gated, allowed := paramsFounderGate(c.mode, c.key, c.founder)
		require.Equal(t, c.gated, gated, "mode %d key %d", c.mode, c.key)
		require.Equal(t, c.allowed, allowed, "mode %d key %d", c.mode, c.key)
	}
}

// A condition that is ContractAccess of names is, for any stack, what the virtual machine makes
// of it; any other condition is left to the virtual machine
func TestContractAccessCondition(t *testing.T) {
	InitVM()
	for cond, names := range map[string][]any{
		`ContractAccess("@1TokensTransfer")`:               {"@1TokensTransfer"},
		` ContractAccess("@1A", "B" ,"@2C_d")  `:           {"@1A", "B", "@2C_d"},
		`ContractAccess("@1A") && ContractAccess("@1B")`:   nil,
		`ContractAccess("@1A") || true`:                    nil,
		`ContractAccess("@1A","@1B\")`:                     nil,
		`ContractAccess($name)`:                            nil,
		`ContractAccess()`:                                 nil,
		`ContractAccess("")`:                               nil,
		`ContractConditions("@1MainCondition")`:            nil,
		`ContractAccess("@1A"),ContractAccess("@1B")`:      nil,
		"ContractAccess(\"@1A\")\n":                        {"@1A"},
		`ContractAccess("a b")`:                            nil,
		`ContractAccess("@1A") ContractAccess("@1B")`:      nil,
		`ContractAccess("@1A", "@1B", "@1TokensTransfer")`: {"@1A", "@1B", "@1TokensTransfer"},
	} {
		require.Equal(t, names, parseContractAccess(cond), cond)
		if names == nil {
			continue
		}
		for _, stack := range [][]any{nil, {"@1TokensTransfer"}, {"@1B"}, {"@1Other", "@1A"},
			{"@1A", "@1Other"}, {"@2C_d"}, {"@1B", "NotAt"}, {"@3B"}} {
			sc := &SmartContract{
				VM:         script.GetVM(),
				TxSmart:    &types.SmartTransaction{Header: &types.Header{EcosystemID: 1}, MaxSum: "100000"},
				TxContract: &Contract{Name: "@1Tx", Extend: map[string]any{}, StackCont: stack},
				Key:        &sqldb.Key{},
			}
			want, err := sc.VM.EvalIf(cond, 1, sc.getExtend())
			require.NoError(t, err, cond)
			got, err := sc.EvalIf(cond, 1)
			require.NoError(t, err, cond)
			require.Equal(t, want, got, "%s %v", cond, stack)
		}
	}
}

// A short name in the expression of a row means the contract of the ecosystem of the row, not of
// the transaction: a row of ecosystem 1 evaluated in a transaction of ecosystem 7 names @1 (W3)
func TestEvalIfRowEcosystem(t *testing.T) {
	InitVM()
	for _, c := range []struct {
		cond  string
		stack []any
		eco   int64
		want  bool
	}{
		{`ContractAccess("B")`, []any{"@1B"}, 1, true},
		{`ContractAccess("B")`, []any{"@7B"}, 1, false},
		{`ContractAccess("B")`, []any{"@7B"}, 7, true},
		{`ContractAccess("B")`, []any{"@1B"}, 7, false},
		// the virtual machine runs these: not the form of a ContractAccess of names alone
		{`ContractAccess("B") || false`, []any{"@1B"}, 1, true},
		{`ContractAccess("B") || false`, []any{"@7B"}, 1, false},
		{`false || ContractAccess("B")`, []any{"@7B"}, 7, true},
	} {
		sc := &SmartContract{
			VM:         script.GetVM(),
			TxSmart:    &types.SmartTransaction{Header: &types.Header{EcosystemID: 7}, MaxSum: "100000"},
			TxContract: &Contract{Name: "@7Tx", Extend: map[string]any{}, StackCont: c.stack},
			Key:        &sqldb.Key{},
		}
		got, err := sc.EvalIf(c.cond, c.eco)
		require.NoError(t, err, c.cond)
		require.Equal(t, c.want, got, "%s %v in a row of ecosystem %d", c.cond, c.stack, c.eco)
		require.Zero(t, sc.nameEco, "the ecosystem of the row ends with the evaluation")
		// outside an evaluation a short name means the contract of the transaction
		require.Equal(t, c.stack[0] == "@7B", ContractAccess(sc, "B"), c.cond)
	}
}

// The expression of a row of ecosystem 1 evaluated in a transaction of ecosystem 7 runs as one of
// ecosystem 1: $ecosystem_id, and so the condition contracts it calls (their EcosysParam,
// RoleAccess, short table names), are of ecosystem 1. The transaction is of 7 again afterwards,
// after an error too.
func TestEvalIfRowContext(t *testing.T) {
	InitVM()
	sc := &SmartContract{
		VM:         script.GetVM(),
		TxSmart:    &types.SmartTransaction{Header: &types.Header{EcosystemID: 7}, MaxSum: "100000"},
		TxContract: &Contract{Name: "@7Tx", Extend: map[string]any{}},
		Key:        &sqldb.Key{},
	}
	for _, c := range []struct {
		cond string
		eco  int64
		want bool
	}{
		{`$ecosystem_id == 1`, 1, true},
		{`$ecosystem_id == 7`, 1, false},
		{`$ecosystem_id == 7`, 7, true},
		{`$ecosystem_id == 7`, 0, true},
	} {
		got, err := sc.EvalIf(c.cond, c.eco)
		require.NoError(t, err, c.cond)
		require.Equal(t, c.want, got, "%s in a row of ecosystem %d", c.cond, c.eco)
		require.EqualValues(t, 7, sc.TxSmart.EcosystemID, "the transaction is of its ecosystem again")
	}
	_, err := sc.EvalIf(`P0NoSuchFunction()`, 1)
	require.Error(t, err)
	require.EqualValues(t, 7, sc.TxSmart.EcosystemID, "the transaction is of its ecosystem after an error")
}
