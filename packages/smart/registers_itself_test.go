/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import "testing"

// TestRegistersItself checks what a key its ecosystem does not know may sign: @1NewUser in
// ecosystem 1, sent by itself with its public key, and nothing in another ecosystem
func TestRegistersItself(t *testing.T) {
	newUser := &Contract{Name: NewUserContract}
	public := []byte{0xac, 1, 2, 3}
	for _, c := range []struct {
		name      string
		contract  *Contract
		ecosystem int64
		signedBy  int64
		public    []byte
		want      bool
	}{
		{"@1NewUser in ecosystem 1", newUser, 1, 0, public, true},
		{"@1NewUser in ecosystem 2", newUser, 2, 0, public, false},
		{"@1NewUser in ecosystem 7", newUser, 7, 0, public, false},
		{"@1NewUser sent for another key", newUser, 1, 42, public, false},
		{"@1NewUser without the public key", newUser, 1, 0, nil, false},
		{"another contract in ecosystem 1", &Contract{Name: "@1TokensTransfer"}, 1, 0, public, false},
		{"@2NewUser in ecosystem 2", &Contract{Name: "@2NewUser"}, 2, 0, public, false},
		{"no contract", nil, 1, 0, public, false},
	} {
		if got := registersItself(c.contract, c.ecosystem, c.signedBy, c.public); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
