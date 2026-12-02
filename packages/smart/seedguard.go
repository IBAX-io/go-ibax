/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"errors"
	"fmt"
	"strings"

	"github.com/IBAX-io/go-ibax/packages/converter"
)

var (
	errExecutorSet  = errors.New("platform_param_executor is set once")
	errExecutorName = errors.New("platform_param_executor names a contract that is not of ecosystem 1 or does not exist")
	errBadBlockNode = errors.New("a bad block is reported by an honor node about itself as the reporter, signed with the key of its node")
)

// checkPlatformParamExecutor refuses a new value of platform_param_executor unless the parameter
// is empty and the value is the full name of a deployed contract of ecosystem 1: the seed
// @1UpdatePlatformParam compares its direct caller with the value literally, so the value is the
// name the stack holds, and once set no caller may move it (seed hardening design, section 2.1).
// exists tells whether the contract of a full name is deployed.
func checkPlatformParamExecutor(current, value string, exists func(name string) bool) error {
	if current != "" {
		return fmt.Errorf("%w: it is %q", errExecutorSet, current)
	}
	if !strings.HasPrefix(value, "@1") || len(value) == 2 || strings.TrimSpace(value) != value || !exists(value) {
		return fmt.Errorf("%w: %q", errExecutorName, value)
	}
	return nil
}

// checkBadBlockReport refuses a row of 1_bad_blocks unless the transaction is signed with the key
// of an honor node (GetSignedBy has checked a SignedBy that is not 0) and the row names that node
// as its reporter, as an evidence of the BFT consensus is (seed hardening design, section 3).
// The table takes inserts only from @1NewBadBlock, whose source this leaves as it is.
func (sc *SmartContract) checkBadBlockReport(table string, columns []string, values []any) error {
	if table != "1_bad_blocks" {
		return nil
	}
	signer := sc.TxSmart.SignedBy
	if signer == 0 {
		return errBadBlockNode
	}
	for i, col := range columns {
		if strings.TrimSpace(col) == "consumer_node_id" && i < len(values) {
			if converter.StrToInt64(fmt.Sprint(values[i])) == signer {
				return nil
			}
			break
		}
	}
	return errBadBlockNode
}
