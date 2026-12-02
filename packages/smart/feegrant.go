/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"errors"
	"fmt"
	"strings"
)

const feeGrantsTable = "1_fee_grants"

// engineColumns are the columns of the fee tables that only the engine writes: the usage of a grant
// in its period (B6 design §3.1, §4). The engine writes them with its own statements; no contract,
// whatever the permissions of the table or full access, names them in an insert or an update.
var engineColumns = map[string]map[string]bool{
	feeGrantsTable: {"period": true, "used": true, "token_used": true},
}

var errEngineColumn = errors.New("the column is written by the engine only")

// checkEngineColumns refuses a write of a contract to the table that names a column of engineColumns
func checkEngineColumns(table string, columns []string) error {
	owned := engineColumns[table]
	if owned == nil {
		return nil
	}
	for _, col := range columns {
		name := strings.TrimSpace(strings.TrimPrefix(col, "timestamp "))
		name = strings.TrimLeft(name, "+-")
		if i := strings.Index(name, "->"); i >= 0 {
			name = name[:i]
		}
		if owned[strings.ToLower(strings.TrimSpace(name))] {
			return fmt.Errorf("%s.%s: %w", table, name, errEngineColumn)
		}
	}
	return nil
}

var errFeeGrantWriter = errors.New("fee_grant_writers names a contract that is not of ecosystem 1 or does not exist")

// checkFeeGrantWriters refuses a new value of fee_grant_writers unless it names, comma separated and
// each once, existing contracts of ecosystem 1 by their full names: a writer is matched by the name
// of the contract running (syspar.IsFeeGrantWriter), and a short name would not say whose contract
// it is. exists tells whether the contract of a full name is deployed.
func checkFeeGrantWriters(value string, exists func(name string) bool) error {
	seen := map[string]bool{}
	for name := range strings.SplitSeq(value, ",") {
		name = strings.TrimSpace(name)
		if !strings.HasPrefix(name, "@1") || len(name) == 2 || !exists(name) {
			return fmt.Errorf("%w: %q", errFeeGrantWriter, name)
		}
		if seen[name] {
			return fmt.Errorf("fee_grant_writers names %s twice", name)
		}
		seen[name] = true
	}
	return nil
}
