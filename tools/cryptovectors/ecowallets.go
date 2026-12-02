/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package main

import (
	"encoding/hex"
	"fmt"
	"strconv"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
)

const ecosystemWalletsSource = "go-ibax crypto.EcosystemWalletID (packages/common/crypto/converter.go, B6 design 6.2) via tools/cryptovectors: txHash is the hasher's hash of message, as a transaction or the first block names the wallet it creates; id is the wallet id at the counter n"

type ecosystemWalletsFile struct {
	Source string                `json:"source"`
	Cases  []ecosystemWalletCase `json:"cases"`
}

type ecosystemWalletCase struct {
	Hasher    string `json:"hasher"`
	Message   string `json:"message"`
	Ecosystem string `json:"ecosystem"`
	N         int    `json:"n"`
	TxHash    string `json:"txHash"`
	ID        string `json:"id"`
}

func updateEcosystemWallets(raw []byte) (any, []string, error) {
	var f ecosystemWalletsFile
	if err := decode(raw, &f); err != nil {
		return nil, nil, err
	}
	f.Source = ecosystemWalletsSource
	for i := range f.Cases {
		c := &f.Cases[i]
		if _, ok := crypto.HashAlgo_value[c.Hasher]; !ok {
			return nil, nil, fmt.Errorf("case %d: unknown hasher %q", i, c.Hasher)
		}
		if c.N < 0 || c.N >= crypto.EcosystemWalletAttempts {
			return nil, nil, fmt.Errorf("case %d: n %d is not below %d", i, c.N, crypto.EcosystemWalletAttempts)
		}
		eco, err := strconv.ParseInt(c.Ecosystem, 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("case %d: %w", i, err)
		}
		crypto.InitHashAlgo(c.Hasher)
		h := crypto.Hash([]byte(c.Message))
		id := crypto.EcosystemWalletID(h, eco, byte(c.N))
		if n, ok := crypto.EcosystemWalletAttempt(h, eco, id); !ok || n != c.N {
			return nil, nil, fmt.Errorf("case %d: the recomputed counter is %d, %v", i, n, ok)
		}
		c.TxHash = hex.EncodeToString(h)
		c.ID = strconv.FormatInt(id, 10)
	}
	return f, nil, nil
}
