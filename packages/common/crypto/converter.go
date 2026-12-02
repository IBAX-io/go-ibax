/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/
package crypto

import (
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/converter"
)

// CutPub removes the first 04 byte
func CutPub(pubKey []byte) []byte {
	if len(pubKey) == 65 && pubKey[0] == 4 {
		pubKey = pubKey[1:]
	}
	return pubKey
}

// Address gets int64 address from the public key
func Address(pubKey []byte) int64 {
	pubKey = CutPub(pubKey)
	h := Hash(pubKey)
	h512 := sha512.Sum512(h[:])
	crc := CalcChecksum(h512[:])
	return buildChecksumConvert(crc)
}

// AddressSeed gets int64 address from the seed.
// format: `IBAX Address By Seed:` + seed
func AddressSeed(seed string) int64 {
	h := Hash([]byte("IBAX Address By Seed:" + seed))
	h512 := sha512.Sum512(h[:])
	crc := CalcChecksum(h512[:])
	return buildChecksumConvert(crc)
}

// ecosystemWalletDomain begins the preimage of the id of an ecosystem wallet. No contract hashes
// it: AddressSeed prefixes its own string to the seed, and Address hashes a public key, which no
// 63-byte preimage of this domain is (B6 design 6.2).
const ecosystemWalletDomain = "ibax/ecosystem-wallet/"

// EcosystemWalletAttempts is how many ids the engine tries for the wallet of an ecosystem: it
// skips at most EcosystemWalletAttempts-1 occupied ones (B6 design 6.2, D3-2)
const EcosystemWalletAttempts = 9

// EcosystemWalletID is the id of the wallet of the ecosystem eco that the transaction or the first
// block of the hash h creates, at the n-th attempt: the address reduction of Address applied to
// the preimage ecosystemWalletDomain || h || eco (8 bytes, big-endian) || n
func EcosystemWalletID(h []byte, eco int64, n byte) int64 {
	pre := make([]byte, 0, len(ecosystemWalletDomain)+len(h)+9)
	pre = append(pre, ecosystemWalletDomain...)
	pre = append(pre, h...)
	pre = binary.BigEndian.AppendUint64(pre, uint64(eco))
	pre = append(pre, n)
	hash := Hash(pre)
	h512 := sha512.Sum512(hash[:])
	return buildChecksumConvert(CalcChecksum(h512[:]))
}

// EcosystemWalletAttempt recomputes how many ids the engine skipped before it created the wallet
// id of the ecosystem eco in the transaction or the first block of the hash h: the least n with
// EcosystemWalletID(h, eco, n) == id. It is false when no n below EcosystemWalletAttempts gives id,
// that is, when id is not a wallet the engine could have created there (B6 design 6.2, D3-2).
func EcosystemWalletAttempt(h []byte, eco, id int64) (int, bool) {
	for n := range EcosystemWalletAttempts {
		if EcosystemWalletID(h, eco, byte(n)) == id {
			return n, true
		}
	}
	return 0, false
}

func buildChecksumConvert(crc uint64) int64 {
	num := strconv.FormatUint(crc, 10)
	val := RepeatPrefixed(num)
	v := val[:len(val)-1]
	sum := converter.CheckSum(v)
	uSum := uint64(sum)
	return int64(crc - (crc % 10) + uSum)
}

func RepeatPrefixed(input string) []byte {
	const size = consts.AddressLength
	if len(input) > size {
		input = input[:size]
	}
	return []byte(strings.Repeat("0", size-len(input)) + input)
}

// KeyToAddress converts a public key to chain address XXXX-...-XXXX.
func KeyToAddress(pubKey []byte) string {
	return converter.AddressToString(Address(pubKey))
}

// GetWalletIDByPublicKey converts public key to wallet id
func GetWalletIDByPublicKey(publicKey []byte) (int64, error) {
	key, _ := HexToPub(string(publicKey))
	return int64(Address(key)), nil
}

// HexToPub encodes hex string to []byte of pub key
func HexToPub(pub string) ([]byte, error) {
	key, err := hex.DecodeString(pub)
	if err != nil {
		return nil, err
	}
	return CutPub(key), nil
}

// PubToHex decodes []byte of pub key to hex string
func PubToHex(pub []byte) string {
	if len(pub) == 64 {
		pub = append([]byte{4}, pub...)
	}
	return hex.EncodeToString(pub)
}
