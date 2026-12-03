/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package transaction

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// writesEcosystemWallets matches SQL that writes the table of the ecosystem wallets
var writesEcosystemWallets = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from)\s+"?1_ecosystem_wallets"?`)

// TestFirstBlockWalletPath (B6 D3-6): the first block writes the wallet of ecosystem 1 and its row
// of 1_ecosystem_wallets with plain SQL, outside the engine's write paths. That path is reachable
// from the first block alone: in the non-test sources of packages, SQL writing 1_ecosystem_wallets
// is only in createFirstEcosystemWallet, and createFirstEcosystemWallet is called only by
// FirstBlockParser.Action. Every other wallet is written by the engine (smart/ecowallet.go,
// engineInsertMap), which no contract reaches.
func TestFirstBlockWalletPath(t *testing.T) {
	fset := token.NewFileSet()
	var writers, callers []string
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			where := filepath.ToSlash(path) + ":" + name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind == token.STRING {
						if s, err := strconv.Unquote(x.Value); err == nil && writesEcosystemWallets.MatchString(s) {
							writers = append(writers, where)
						}
					}
				case *ast.CallExpr:
					if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "createFirstEcosystemWallet" {
						callers = append(callers, where)
					}
				}
				return true
			})
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"../transaction/first_block.go:createFirstEcosystemWallet"}, writers,
		"plain SQL writing 1_ecosystem_wallets")
	require.Equal(t, []string{"../transaction/first_block.go:FirstBlockParser.Action"}, callers,
		"callers of createFirstEcosystemWallet")
}
