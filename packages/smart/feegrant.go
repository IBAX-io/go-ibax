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
