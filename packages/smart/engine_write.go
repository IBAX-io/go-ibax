/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"fmt"
	"slices"

	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	qb "github.com/IBAX-io/go-ibax/packages/storage/sqldb/queryBuilder"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// enginePurpose is a write the engine makes itself (W4): no permission row is evaluated for it, so
// each purpose has a fixed set of tables, and its caller computes the target ecosystem in a fixed
// way. A purpose is a Go constant; the virtual machine has no function that names one.
type enginePurpose string

const (
	// purposeNewEcosystem: the rows of a new ecosystem; the target is the id the transaction
	// allocated to it
	purposeNewEcosystem enginePurpose = `newEcosystem`
	// purposeEcosystemWallet: the wallet of a new ecosystem, in ecosystem 1 and in the new one
	purposeEcosystemWallet enginePurpose = `ecosystemWallet`
	// purposeFeeKey: the account of a fee payer or a fee recipient in the ecosystem of the fee
	purposeFeeKey enginePurpose = `feeKey`
	// purposeFeeCharge: a fee charged in the ecosystem of its token, and its history row
	purposeFeeCharge enginePurpose = `feeCharge`
	// purposeFeeSettlement: the fees of a block credited to each recipient in its ecosystem
	purposeFeeSettlement enginePurpose = `feeSettlement`
	// purposeFeeGrantUsage: the usage of a fee grant (1_fee_grants is not a shared table)
	purposeFeeGrantUsage enginePurpose = `feeGrantUsage`
	// purposeTransferSelf: a transfer between the account and the UTXO of the signer, in the
	// ecosystem of the transaction
	purposeTransferSelf enginePurpose = `transferSelf`
	// purposePlatformParam: a platform parameter (1_platform_parameters is not a shared table)
	purposePlatformParam enginePurpose = `platformParam`
	// purposeContractWallet: the wallet of a contract of the ecosystem of the transaction
	purposeContractWallet enginePurpose = `contractWallet`
	// purposeSchema: the rows that describe a table or a view of the ecosystem of the transaction
	purposeSchema enginePurpose = `schema`
	// purposeBft: the evidence and the reviews of the BFT consensus (not shared tables)
	purposeBft enginePurpose = `bft`
)

// engineTables are the tables each purpose writes, as the statements name them
var engineTables = map[enginePurpose][]string{
	purposeNewEcosystem:    {`1_applications`, `1_keys`, `1_menu`, `1_pages`},
	purposeEcosystemWallet: {`1_ecosystem_wallets`, `1_keys`},
	purposeFeeKey:          {`1_keys`},
	purposeFeeCharge:       {`1_history`, `1_keys`},
	purposeFeeSettlement:   {`1_history`, `1_keys`},
	purposeFeeGrantUsage:   {`1_fee_grants`},
	purposeTransferSelf:    {`1_history`, `1_keys`},
	purposePlatformParam:   {`1_platform_parameters`},
	purposeContractWallet:  {`1_contracts`},
	purposeSchema:          {`1_tables`, `1_views`},
	purposeBft:             {`1_bft_evidence`, `1_bft_reviews`},
}

// engineTarget checks an engine write: the table is one of the purpose, and the target ecosystem
// the write resolves to (W1) is the one its caller computed, noTarget for a table that is not
// shared
func (sc *SmartContract) engineTarget(p enginePurpose, table string, fields []string, values []any,
	where *types.Map, target int64) error {
	if !slices.Contains(engineTables[p], table) {
		return fmt.Errorf("%w: the engine write %s does not write the table %s", qb.ErrCrossEcosystem, p, table)
	}
	t, err := sc.writeTarget(table, fields, values, where)
	if err != nil {
		return err
	}
	if t.Ecosystem != target {
		return fmt.Errorf("%w: the engine write %s to the table %s reaches ecosystem %d, not %d",
			qb.ErrCrossEcosystem, p, table, t.Ecosystem, target)
	}
	return nil
}

// engineInsert inserts a row for the purpose into the ecosystem target
func (sc *SmartContract) engineInsert(p enginePurpose, table string, target int64, fields []string,
	values []any) (int64, string, error) {
	if err := sc.engineTarget(p, table, fields, values, nil, target); err != nil {
		return 0, ``, err
	}
	return sc.insert(fields, values, table, target)
}

// engineInsertMap inserts the row of the values map for the purpose into the ecosystem target, its
// fields in the order of the map as DBInsert takes them
func (sc *SmartContract) engineInsertMap(p enginePurpose, table string, target int64, values *types.Map) error {
	fields, vals, err := mapToParams(values)
	if err != nil {
		return err
	}
	_, _, err = sc.engineInsert(p, table, target, fields, vals)
	return err
}

// engineUpdate updates the rows of the where map for the purpose in the ecosystem target
func (sc *SmartContract) engineUpdate(p enginePurpose, table string, target int64, fields []string,
	values []any, where *types.Map) (int64, string, error) {
	if err := sc.engineTarget(p, table, fields, values, where, target); err != nil {
		return 0, ``, err
	}
	return sc.updateWhere(fields, values, table, where, target)
}

// engineWriteRows writes the rows of the where map for the purpose in the ecosystem target, as
// writeRows does
func (sc *SmartContract) engineWriteRows(p enginePurpose, table string, target int64, fields []string,
	values []any, where *types.Map, generalRollback, exists bool) (int64, string, *sqldb.OneRow, error) {
	if err := sc.engineTarget(p, table, fields, values, where, target); err != nil {
		return 0, ``, nil, err
	}
	return sc.writeRows(fields, values, table, where, generalRollback, exists, target)
}

// idWhere is the where map of the row with the id, its value in decimal as the statements bind it
func idWhere(id any) *types.Map {
	return types.LoadMap(map[string]any{`id`: fmt.Sprint(id)})
}
