/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
	log "github.com/sirupsen/logrus"
)

// EcosystemWalletAttempts is how many ids the engine tries for the wallet of an ecosystem
const EcosystemWalletAttempts = crypto.EcosystemWalletAttempts

var (
	errControllerName     = errors.New("ecosystem_wallet_controller names a contract that is not of ecosystem 1 or does not exist")
	errControllerUnset    = errors.New("ecosystem_wallet_controller is not set")
	errControllerMissing  = errors.New("ecosystem_wallet_controller names no deployed contract of ecosystem 1")
	errEcosystemWalletIDs = fmt.Errorf("the %d ids of the ecosystem wallet are all occupied", EcosystemWalletAttempts)
	errEcosystemWalletRow = errors.New("the row of the ecosystem wallet is not of an account without a key under the controller")

	// fullContractName is a full name of a contract of ecosystem 1 and of no other: the digits
	// after @ are exactly "1", as script.StateName reads every run of digits after @ as the
	// ecosystem, so that a check of the prefix "@1" would take @10Foo, a contract of ecosystem 10
	fullContractName = regexp.MustCompile(`^@1[A-Za-z_][A-Za-z0-9_]*$`)
)

// CheckControllerName refuses a value of ecosystem_wallet_controller that is not one full name of
// a contract of ecosystem 1: CallContractAs reads a short name as a contract of the ecosystem of
// the account (callas.go), so a short name would hand each wallet to a contract of its own
// ecosystem
func CheckControllerName(name string) error {
	if !fullContractName.MatchString(name) {
		return fmt.Errorf("%w: %q", errControllerName, name)
	}
	return nil
}

// checkEcosystemWalletController refuses a new value of ecosystem_wallet_controller unless it is
// the full name of a deployed contract of ecosystem 1; exists tells whether it is deployed
func checkEcosystemWalletController(value string, exists func(name string) bool) error {
	if err := CheckControllerName(value); err != nil {
		return err
	}
	if !exists(value) {
		return fmt.Errorf("%w: %q", errControllerName, value)
	}
	return nil
}

// PickEcosystemWallet is the id of the wallet of the ecosystem eco that the transaction or the
// first block of the hash h creates, and its counter n: EcosystemWalletID(h, eco, n) for the least
// n whose id has no row of 1_keys, in ecosystem 1 or eco, as occupied reads them. Each occupied id
// is logged as one warning of type EcosystemWalletSkip with the fixed fields tx_hash, ecosystem,
// counter (n) and occupied_id, and the conditions and pub of the row; when all EcosystemWalletAttempts ids
// are occupied, it fails. The log is a side record: crypto.EcosystemWalletAttempt recomputes n
// from the row of 1_ecosystem_wallets (B6 design 6.2, D3-2).
func PickEcosystemWallet(h []byte, eco int64, occupied func(id int64) (*sqldb.Key, error), logger *log.Entry) (int64, int, error) {
	for n := range EcosystemWalletAttempts {
		id := crypto.EcosystemWalletID(h, eco, byte(n))
		row, err := occupied(id)
		if err != nil {
			return 0, 0, err
		}
		if row == nil {
			return id, n, nil
		}
		logger.WithFields(log.Fields{"type": consts.EcosystemWalletSkip, "tx_hash": hex.EncodeToString(h),
			"ecosystem": eco, "counter": n, "occupied_id": id, "conditions": row.Conditions,
			"pub": hex.EncodeToString(row.PublicKey)}).Warn("the id of the ecosystem wallet is occupied, the next is taken")
	}
	return 0, 0, fmt.Errorf("%w: ecosystem %d", errEcosystemWalletIDs, eco)
}

// ecosystemWalletController is the controller of the wallets the engine creates; exists tells
// whether a contract of ecosystem 1 is deployed. No ecosystem is created while it names no
// deployed contract (B6 D3-5): the first block sets the parameter before the contracts of the
// genesis are imported, so the genesis deploys the controller before it creates any ecosystem, and
// no wallet is ever created under conditions that name nothing.
func ecosystemWalletController(exists func(name string) bool) (string, error) {
	controller := syspar.SysString(syspar.EcosystemWalletController)
	if err := CheckControllerName(controller); err != nil {
		return "", fmt.Errorf("%w: %w", errControllerUnset, err)
	}
	if !exists(controller) {
		return "", fmt.Errorf("%w: %q", errControllerMissing, controller)
	}
	return controller, nil
}

// createEcosystemWallet creates the wallet of the new ecosystem eco in the transaction that creates
// it (B6 design 6.2): an account without a key, in ecosystem 1 and eco, whose conditions are the
// controller, and its row of 1_ecosystem_wallets with the hash of the transaction, from which the
// id is recomputed. No contract writes either.
func (sc *SmartContract) createEcosystemWallet(eco int64, controller string) error {
	ecos := []int64{consts.DefaultTokenEcosystem, eco}
	id, _, err := PickEcosystemWallet(sc.Hash, eco, func(id int64) (*sqldb.Key, error) {
		for _, e := range ecos {
			key := &sqldb.Key{}
			found, err := sc.keys.GetState(sc.DbTransaction, key.SetTablePrefix(e), id)
			if err != nil {
				return nil, err
			}
			if found {
				if _, err = sc.keys.Get(sc.DbTransaction, key, id); err != nil {
					return nil, err
				}
				return key, nil
			}
		}
		return nil, nil
	}, sc.GetLogger())
	if err != nil {
		return err
	}
	for _, e := range ecos {
		if err = sc.engineInsertMap(purposeEcosystemWallet, `1_keys`, e, types.LoadMap(map[string]any{
			"id": id, "account": converter.AddressToString(id), "pub": "", "conditions": controller, "ecosystem": e,
		})); err != nil {
			return logErrorDB(err, "inserting the ecosystem wallet")
		}
	}
	for _, e := range ecos {
		if err = sc.checkEcosystemWalletRow(e, id, controller); err != nil {
			return err
		}
	}
	if err = sc.engineInsertMap(purposeEcosystemWallet, `1_ecosystem_wallets`, noTarget, types.LoadMap(map[string]any{
		"ecosystem": eco, "id": id, "tx_hash": sc.Hash,
	})); err != nil {
		return logErrorDB(err, "inserting the row of the ecosystem wallet")
	}
	return nil
}

// checkEcosystemWalletRow asserts the row of the wallet id in the ecosystem eco is an account
// without a key whose conditions are the controller (B6 design 6.2, D3-1)
func (sc *SmartContract) checkEcosystemWalletRow(eco, id int64, controller string) error {
	key := &sqldb.Key{}
	found, err := sc.keys.Get(sc.DbTransaction, key.SetTablePrefix(eco), id)
	if err != nil {
		return err
	}
	if !found || len(key.PublicKey) != 0 || key.Conditions != controller {
		return fmt.Errorf("%w: account %d of ecosystem %d", errEcosystemWalletRow, id, eco)
	}
	return nil
}
