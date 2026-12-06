/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package cmd

import (
	"testing"

	"github.com/IBAX-io/go-ibax/packages/types"
)

// TestRollbackAllowed: the rollback command refuses a chain of the BFT consensus and a chain whose
// first block it cannot read, and takes any other chain
func TestRollbackAllowed(t *testing.T) {
	for _, c := range []struct {
		name string
		data *types.FirstBlock
		ok   bool
		want bool
	}{
		{"a chain of the BFT consensus", &types.FirstBlock{BftConsensus: 1}, true, false},
		{"a chain of honor nodes", &types.FirstBlock{}, true, true},
		{"no first block", nil, false, false},
		{"a first block not read", &types.FirstBlock{}, false, false},
	} {
		if err := rollbackAllowed(c.data, c.ok); (err == nil) != c.want {
			t.Errorf("%s: allowed %v, want %v (%v)", c.name, err == nil, c.want, err)
		}
	}
}
