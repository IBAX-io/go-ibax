/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/IBAX-io/go-ibax/packages/converter"
	qb "github.com/IBAX-io/go-ibax/packages/storage/sqldb/queryBuilder"
	"github.com/IBAX-io/go-ibax/packages/types"

	"github.com/stretchr/testify/require"
)

// TestEnginePurposes is the list a review checks: a purpose added, or a table added to one, fails
// here until the list is changed with it
func TestEnginePurposes(t *testing.T) {
	want := map[enginePurpose][]string{
		purposeNewEcosystem:    {`1_applications`, `1_keys`, `1_menu`, `1_pages`},
		purposeEcosystemWallet: {`1_ecosystem_wallets`, `1_keys`},
		purposeFeeKey:          {`1_keys`},
		purposeFeeCharge:       {`1_history`, `1_keys`},
		purposeFeeSettlement:   {`1_history`, `1_keys`},
		purposeFeeGrantUsage:   {`1_fee_grants`},
		purposeTransferSelf:    {`1_history`, `1_keys`},
		purposePlatformParam:   {`1_platform_parameters`},
		purposeContractWallet:  {`1_contracts`},
		purposeSchema:          {`1_tables`, `1_views`},
		purposeBft:             {`1_bft_evidence`, `1_bft_reviews`},
	}
	require.Equal(t, want, engineTables)
	for p, tables := range engineTables {
		require.True(t, slices.IsSorted(tables), p)
		for _, table := range tables {
			require.True(t, strings.HasPrefix(table, `1_`), "%s: %s", p, table)
		}
	}
	// the tables that are not shared, which a purpose writes with noTarget
	var own []string
	for _, tables := range engineTables {
		for _, table := range tables {
			if !converter.FirstEcosystemTables[table[2:]] && !slices.Contains(own, table) {
				own = append(own, table)
			}
		}
	}
	slices.Sort(own)
	require.Equal(t, []string{`1_bft_evidence`, `1_bft_reviews`, `1_ecosystem_wallets`, `1_fee_grants`,
		`1_platform_parameters`}, own)
}

func TestEngineTarget(t *testing.T) {
	sc := &SmartContract{TxSmart: &types.SmartTransaction{Header: &types.Header{EcosystemID: 7}}}
	where := func(kv ...any) *types.Map {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return types.LoadMap(m)
	}
	cases := []struct {
		name   string
		p      enginePurpose
		table  string
		fields []string
		values []any
		where  *types.Map
		target int64
		ok     bool
	}{
		{"fee key of 7", purposeFeeKey, `1_keys`, []string{"account", "ecosystem", "id"}, []any{"a", int64(7), int64(5)}, nil, 7, true},
		{"fee key of 1 for 7", purposeFeeKey, `1_keys`, []string{"account", "ecosystem", "id"}, []any{"a", int64(1), int64(5)}, nil, 7, false},
		{"fee key, no ecosystem", purposeFeeKey, `1_keys`, []string{"account", "id"}, []any{"a", int64(5)}, nil, 1, true},
		{"fee key, no ecosystem, for 7", purposeFeeKey, `1_keys`, []string{"account", "id"}, []any{"a", int64(5)}, nil, 7, false},
		{"fee key, other table", purposeFeeKey, `1_history`, []string{"ecosystem"}, []any{int64(7)}, nil, 7, false},
		{"amount by where", purposeFeeCharge, `1_keys`, []string{"+amount"}, []any{"1"}, where("id", int64(5), "ecosystem", int64(9)), 9, true},
		{"amount by where of another", purposeFeeCharge, `1_keys`, []string{"+amount"}, []any{"1"}, where("id", int64(5), "ecosystem", int64(9)), 7, false},
		{"amount sets the ecosystem", purposeTransferSelf, `1_keys`, []string{"ecosystem"}, []any{"7"}, where("id", int64(5), "ecosystem", int64(7)), 7, false},
		{"history of 7", purposeTransferSelf, `1_history`, []string{"amount", "ecosystem"}, []any{"1", int64(7)}, nil, 7, true},
		{"schema of 7", purposeSchema, `1_tables`, []string{"name", "ecosystem"}, []any{"t", "7"}, nil, 7, true},
		{"schema of 1 from 7", purposeSchema, `1_tables`, []string{"name", "ecosystem"}, []any{"t", "1"}, nil, 7, false},
		{"schema update of 7", purposeSchema, `1_tables`, []string{"columns"}, []any{"{}"}, idWhere(int64(3)), 7, true},
		{"contract wallet of 7", purposeContractWallet, `1_contracts`, []string{"wallet_id"}, []any{int64(0)}, idWhere(int64(3)), 7, true},
		{"contract wallet of 1 from 7", purposeContractWallet, `1_contracts`, []string{"wallet_id"}, []any{int64(0)}, where("id", "3", "ecosystem", "1"), 7, false},
		{"new ecosystem", purposeNewEcosystem, `1_menu`, []string{"ecosystem", "name"}, []any{"12", "m"}, nil, 12, true},
		{"new ecosystem, another", purposeNewEcosystem, `1_menu`, []string{"ecosystem", "name"}, []any{"1", "m"}, nil, 12, false},
		{"new ecosystem, contracts", purposeNewEcosystem, `1_contracts`, []string{"ecosystem"}, []any{"12"}, nil, 12, false},
		{"grant usage", purposeFeeGrantUsage, `1_fee_grants`, []string{"used"}, []any{"1"}, idWhere(int64(3)), noTarget, true},
		{"grant usage with a target", purposeFeeGrantUsage, `1_fee_grants`, []string{"used"}, []any{"1"}, idWhere(int64(3)), 7, false},
		{"bft of 7", purposeBft, `7_bft_reviews`, []string{"status"}, []any{int64(1)}, idWhere(int64(3)), noTarget, false},
		{"wallet row", purposeEcosystemWallet, `1_ecosystem_wallets`, []string{"ecosystem", "id"}, []any{int64(12), int64(5)}, nil, noTarget, true},
		{"unknown purpose", enginePurpose(`other`), `1_keys`, []string{"ecosystem"}, []any{int64(1)}, nil, 1, false},
	}
	for _, c := range cases {
		err := sc.engineTarget(c.p, c.table, c.fields, c.values, c.where, c.target)
		if c.ok {
			require.NoError(t, err, c.name)
		} else {
			require.ErrorIs(t, err, qb.ErrCrossEcosystem, c.name)
		}
	}
}

// writers are the functions that write rows past every check, and the functions that may call
// them: the contract functions after the permission row of the target, and the engine purposes
var writers = map[string][]string{
	`insert`:                 {`DBInsert`, `engineInsert`},
	`updateWhere`:            {`DBUpdateExt`, `engineUpdate`},
	`writeRows`:              {`engineWriteRows`, `selectiveLoggingAndUpd`},
	`selectiveLoggingAndUpd`: {`insert`, `updateWhere`},
	`deleteRow`:              {`DBDelete`},
}

// TestEngineWriterSites scans the package: a writer is called by the functions of writers only
func TestEngineWriterSites(t *testing.T) {
	files, err := filepath.Glob(`*.go`)
	require.NoError(t, err)
	found := map[string][]string{}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, `_test.go`) {
			continue
		}
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		f, err := parser.ParseFile(fset, name, src, 0)
		require.NoError(t, err)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.SelectorExpr:
					if callers, ok := writers[v.Sel.Name]; ok {
						found[v.Sel.Name] = append(found[v.Sel.Name], fn.Name.Name)
						require.Contains(t, callers, fn.Name.Name, "%s calls %s at %s",
							fn.Name.Name, v.Sel.Name, fset.Position(v.Pos()))
					}
				}
				return true
			})
		}
	}
	// every writer is reached, by its callers only
	require.ElementsMatch(t, slices.Collect(maps.Keys(writers)), slices.Collect(maps.Keys(found)))
}
