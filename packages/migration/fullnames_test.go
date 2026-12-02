/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package migration

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

var (
	// a call in a condition, a permission or the code of a contract
	contractCallArgs = regexp.MustCompile(`Contract(?:Conditions|Access)\s*\(([^)]*)\)`)
	quotedName       = regexp.MustCompile(`\\?"([^"\\]*)\\?"`)
)

// Every contract name in the conditions, the permissions and the code of the contracts of the seed
// is a full name, of ecosystem 1 in the rows of ecosystem 1 and of ecosystem 1 or its own in the
// rows of a new one: a short name is taken in the ecosystem of the transaction, which the genesis
// manifest rule (gate 6) rules out
func TestTheSeedNamesContractsByFullNames(t *testing.T) {
	first, err := GetFirstEcosystemScript(SqlData{Ecosystem: 1})
	if err != nil {
		t.Fatal(err)
	}
	scripts := map[int]string{1: first}
	for _, eco := range []int{1, 2} {
		eco1, err := GetEcosystemScript(SqlData{Ecosystem: eco})
		if err != nil {
			t.Fatal(err)
		}
		tables, err := GetTableScript(SqlData{Ecosystem: eco})
		if err != nil {
			t.Fatal(err)
		}
		scripts[eco] += eco1 + tables
	}
	for eco, script := range scripts {
		calls := contractCallArgs.FindAllStringSubmatch(script, -1)
		if len(calls) == 0 {
			t.Fatalf("ecosystem %d: no ContractConditions or ContractAccess", eco)
		}
		for _, call := range calls {
			for _, name := range quotedName.FindAllStringSubmatch(call[1], -1) {
				if !fullName(name[1], 1) && (eco == 1 || !fullName(name[1], eco)) {
					t.Errorf("ecosystem %d: %s names %q", eco, call[0], name[1])
				}
			}
		}
	}
}

// fullName tells whether name is @, eco and a contract name
func fullName(name string, eco int) bool {
	rest, ok := strings.CutPrefix(name, fmt.Sprintf("@%d", eco))
	return ok && rest != "" && (rest[0] == '_' || rest[0] >= 'A' && rest[0] <= 'Z' || rest[0] >= 'a' && rest[0] <= 'z')
}
