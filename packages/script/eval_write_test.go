package script

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// evalGuard refuses the functions that write while armed
type evalGuard struct {
	armed bool
	calls []string
}

func (g *evalGuard) CheckWrite(fn string) error {
	g.calls = append(g.calls, fn)
	if g.armed {
		return errors.New("no write")
	}
	return nil
}

func evalWriteVM() *VM {
	vm := NewVM()
	vm.Extend(&ExtendData{
		Objects: map[string]any{
			"FakeWrite": func(s string) int64 { return int64(len(s)) },
			"FakeRead":  func(s string) int64 { return int64(len(s)) },
		},
		AutoPars:   map[string]string{},
		WriteFuncs: map[string]struct{}{"FakeWrite": {}},
	})
	return vm
}

// An expression calls no function that writes, nor a function or contract that calls one; the
// conditions of a contract keep their own rule
func TestCompileEvalWrite(t *testing.T) {
	vm := evalWriteVM()
	require.NoError(t, vm.Compile([]rune(`func writes() int { return FakeWrite("a") }
	func reads() int { return FakeRead("a") }`), &OwnerInfo{StateID: 1}))
	for src, want := range map[string]error{
		`FakeRead("ab") == 2`:                       nil,
		`reads() == 1`:                              nil,
		`FakeWrite("ab") == 2`:                      errEvalWrite,
		`writes() == 1`:                             errEvalWrite,
		`FakeRead("a") == 1 && FakeWrite("a") == 1`: errEvalWrite,
	} {
		err := vm.CompileEval(src, 1)
		require.Equal(t, want, err, src)
		if want != nil {
			require.Nil(t, compiledEval(src, 1), "%s is not kept compiled", src)
			_, err = vm.EvalIf(src, 1, map[string]any{})
			require.Equal(t, want, err, src)
		}
	}
	require.Equal(t, errCondWrite, func() error {
		_, err := vm.CompileBlock([]rune(`contract W { conditions { FakeWrite("a") } }`), &OwnerInfo{StateID: 1})
		return err
	}())
}

// A function that writes asks the guard of the run before it runs, whichever code calls it
func TestWriteGuard(t *testing.T) {
	vm := evalWriteVM()
	require.NoError(t, vm.Compile([]rune(`func both() int { return FakeRead("a") + FakeWrite("bc") }`), &OwnerInfo{StateID: 1}))
	fn := vm.Objects["both"].GetCodeBlock()
	for _, armed := range []bool{false, true} {
		g := &evalGuard{armed: armed}
		ret, err := VMRun(vm, fn, nil, map[string]any{Extend_sc: g}, nil)
		require.Equal(t, []string{"FakeWrite"}, g.calls, "the guard is asked for the function that writes only")
		if armed {
			require.ErrorContains(t, err, "no write")
			continue
		}
		require.NoError(t, err)
		require.Equal(t, []any{int64(3)}, ret)
	}
}
