/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package login

import "testing"

// TestMember checks the decision of a login by the row of the key: ecosystem 1 registers a new key
// with @1NewUser, another ecosystem admits its members only, and a member signs in with or without
// a registered public key
func TestMember(t *testing.T) {
	for _, c := range []struct {
		name                       string
		ecosystem                  int64
		found, registered, deleted bool
		want                       string
	}{
		{"ecosystem 1, registered", 1, true, true, false, ""},
		{"ecosystem 1, a row of no key", 1, true, false, false, "E_NEWUSER"},
		{"ecosystem 1, no row", 1, false, false, false, "E_NEWUSER"},
		{"ecosystem 1, deleted", 1, true, true, true, "E_DELETEDKEY"},
		{"ecosystem 1, deleted, a row of no key", 1, true, false, true, "E_DELETEDKEY"},
		{"ecosystem 5, registered", 5, true, true, false, ""},
		{"ecosystem 5, a row of no key", 5, true, false, false, ""},
		{"ecosystem 5, no row", 5, false, false, false, "E_NOTMEMBER"},
		{"ecosystem 5, deleted", 5, true, true, true, "E_DELETEDKEY"},
	} {
		got := ""
		if err := member(c.ecosystem, c.found, c.registered, c.deleted); err != nil {
			e, ok := err.(*Error)
			if !ok {
				t.Fatalf("%s: %v is not a refusal of the login", c.name, err)
			}
			got = e.Code
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
