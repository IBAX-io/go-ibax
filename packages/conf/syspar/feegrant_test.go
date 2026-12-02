/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package syspar

import "testing"

func TestIsFeeGrantWriter(t *testing.T) {
	mutex.Lock()
	saved, had := cache[FeeGrantWriters]
	cache[FeeGrantWriters] = " @1RegistrarGrant ,@1ChangeStackFee"
	mutex.Unlock()
	t.Cleanup(func() {
		mutex.Lock()
		if had {
			cache[FeeGrantWriters] = saved
		} else {
			delete(cache, FeeGrantWriters)
		}
		mutex.Unlock()
	})
	for name, want := range map[string]bool{
		"@1RegistrarGrant": true, "@1ChangeStackFee": true,
		"@1Registrar": false, "": false, "@2RegistrarGrant": false,
	} {
		if got := IsFeeGrantWriter(name); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
	mutex.Lock()
	cache[FeeGrantWriters] = ""
	mutex.Unlock()
	if IsFeeGrantWriter("@1RegistrarGrant") {
		t.Error("an empty fee_grant_writers names a contract")
	}
}
