package smart

import (
	"testing"

	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
	"github.com/stretchr/testify/require"
)

// An expression of a row writes nothing: the functions that write, and the contracts that call
// them, are refused when it compiles; a contract it calls that writes since is refused when it
// runs, before the write. The conditions of a contract keep their own rule.
func TestEvalIfNoWrite(t *testing.T) {
	InitVM()
	owner := &script.OwnerInfo{StateID: 1}
	for _, src := range []string{
		`DBInsert("keys", {"id": 1}) > 0`,
		`DBUpdate("keys", 1, {"amount": 1}) == 0`,
		`DBUpdateExt("keys", {"id": 1}, {"amount": 1}) == 0`,
		`DBDelete("keys", {"id": 1}) == 0`,
		`CallContract("@1EvalWriter", {}) == 0`,
		`CallContractAs("0000-0000-0000-0000-0001", "@1EvalWriter", "{}") == 0`,
	} {
		require.Error(t, script.GetVM().CompileEval(src, 1), src)
	}

	require.NoError(t, script.GetVM().Compile([]rune(`contract EvalWriter {
		action {
			DBInsert("keys", {"id": 1})
		}
	}`), owner))
	require.Error(t, script.GetVM().CompileEval(`EvalWriter() == 0`, 1))

	// a contract compiled with no write, that an expression calls, writes since
	require.NoError(t, script.GetVM().Compile([]rune(`contract EvalLater {
		action {
			$result = 1
		}
	}`), owner))
	const cond = `EvalLater() == 1`
	sc := &SmartContract{
		VM:         script.GetVM(),
		TxSmart:    &types.SmartTransaction{Header: &types.Header{EcosystemID: 1}, MaxSum: "100000"},
		TxContract: &Contract{Name: "@1Tx", Extend: map[string]any{}},
		Key:        &sqldb.Key{},
	}
	ok, err := sc.EvalIf(cond, 1)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, script.GetVM().Compile([]rune(`contract EvalLater {
		action {
			DBInsert("keys", {"id": 1})
			$result = 1
		}
	}`), owner))
	ok, err = sc.EvalIf(cond, 1)
	require.ErrorContains(t, err, "DBInsert: an expression of a permission, a condition or a parameter writes nothing")
	require.False(t, ok)
	require.Zero(t, sc.evalDepth, "the evaluation ends with its error")
	require.NoError(t, sc.CheckWrite("DBInsert"), "outside an evaluation a contract writes")
}
