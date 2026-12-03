/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/
package script

import (
	"sync"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	log "github.com/sirupsen/logrus"
)

type evalCode struct {
	State  uint32
	Source string
	Code   *CodeBlock
}

// The compiled conditions by the checksum of their ecosystem and source: a short name of a contract
// called in a condition is the contract of the ecosystem it is compiled for. Blocks play them, and
// so do API requests that read tables and render pages, each in a goroutine of its own
var (
	evalsMutex sync.RWMutex
	evals      = make(map[uint64]*evalCode)
)

// CompileEval compiles conditional expression
func (vm *VM) CompileEval(input string, state uint32) error {
	_, err := vm.compileCondition(input, state)
	return err
}

func (vm *VM) compileCondition(input string, state uint32) (*CodeBlock, error) {
	source := `func eval bool { return ` + input + `}`
	if input == `1` || input == `0` {
		source = `
		func eval bool { 
			if ` + input + ` == 1 {
				return true
			} else {
				return false
			}
		}`
	}

	block, err := vm.CompileBlock([]rune(source), &OwnerInfo{StateID: state})
	if err != nil {
		return nil, err
	}
	// an expression is a permission, a condition or a parameter: what it evaluates writes nothing
	if block.Children[0].GetFuncInfo().CanWrite {
		return nil, errEvalWrite
	}
	crc := evalChecksum(input, state)
	evalsMutex.Lock()
	evals[crc] = &evalCode{State: state, Source: input, Code: block}
	evalsMutex.Unlock()
	return block, nil
}

// evalChecksum is the key of a condition compiled for the ecosystem. Two conditions of one key
// are told apart by their ecosystem and source: the later compiled replaces the other.
func evalChecksum(input string, state uint32) uint64 {
	return crypto.CalcChecksum([]byte(input)) ^ uint64(state)*0x9e3779b97f4a7c15
}

// compiledEval is the condition compiled for the ecosystem, nil when there is none yet
func compiledEval(input string, state uint32) *CodeBlock {
	evalsMutex.RLock()
	defer evalsMutex.RUnlock()
	if eval, ok := evals[evalChecksum(input, state)]; ok && eval.State == state && eval.Source == input {
		return eval.Code
	}
	return nil
}

// EvalIf runs the conditional expression. It compiles the source code before that if that's necessary.
func (vm *VM) EvalIf(input string, state uint32, vars map[string]any) (bool, error) {
	if len(input) == 0 {
		return true, nil
	}
	code := compiledEval(input, state)
	if code == nil {
		var err error
		if code, err = vm.compileCondition(input, state); err != nil {
			log.WithFields(log.Fields{"type": consts.EvalError, "error": err}).Error("compiling eval")
			return false, err
		}
	}
	ret, err := NewRunTime(vm, syspar.GetMaxCost()).Run(code.Children[0], nil, vars)
	if err == nil {
		if len(ret) == 0 {
			return false, nil
		}
		return valueToBool(ret[0]), nil
	}
	return false, err
}
