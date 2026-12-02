/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package crypto

import (
	"crypto/sha512"
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEcosystemWalletID (B6 T14): the address reduction of Address applied to the preimage of
// design 6.2, of 63 bytes for a hash of 32, other than the id AddressSeed makes of the same bytes;
// the preimage is no public key of any algorithm, so no registered key has the id of Address of
// it; each of the hash, the ecosystem and n changes the id
func TestEcosystemWalletID(t *testing.T) {
	InitHashAlgo(HashAlgo_SHA256.String())
	h := Hash([]byte("a transaction"))
	pre := append([]byte("ibax/ecosystem-wallet/"), h...)
	pre = binary.BigEndian.AppendUint64(pre, 7)
	pre = append(pre, 0)
	require.Len(t, pre, 63)
	hash := Hash(pre)
	h512 := sha512.Sum512(hash)
	id := EcosystemWalletID(h, 7, 0)
	require.Equal(t, buildChecksumConvert(CalcChecksum(h512[:])), id)
	require.NotEqual(t, AddressSeed(string(pre)), id)
	_, err := ParseAccountKey(pre)
	require.Error(t, err)
	for v := range AsymAlgo_name {
		_, err = NewAccountKey(AsymAlgo(v), pre)
		require.Error(t, err, AsymAlgo(v).String())
	}

	seen := map[int64]bool{id: true}
	for _, other := range []int64{EcosystemWalletID(h, 7, 1), EcosystemWalletID(h, 8, 0),
		EcosystemWalletID(Hash([]byte("another")), 7, 0)} {
		require.False(t, seen[other])
		seen[other] = true
	}
}
