/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package sqldb

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/IBAX-io/go-ibax/packages/metrics"
)

// A block of an ordered chain may run while the block before it writes its state, its records
// and its end to PostgreSQL in its own transaction (the persist pipeline of the executor). The
// state of the running block then reads through the state of the block before, its parent, what
// PostgreSQL does not have yet:
//
//   - a row by its primary key or a unique key: the rows the parent changed, then PostgreSQL;
//   - rows by a condition: the rows the parent changed that hold it, and those of PostgreSQL it
//     did not change;
//   - the highest id of a table the parent changed: that of the parent;
//   - the outputs of an account: those of PostgreSQL the parent did not spend, and those it made.
//
// PostgreSQL has, of a row the parent did not change, the same row before and after the parent
// commits, so a read gives the same rows whenever the parent commits. What the parent wrote in
// PostgreSQL itself, and the tables the persist writes outside the state, are read once the
// parent committed: the read waits for it (a barrier). A statement the running block runs in
// PostgreSQL on a table the parent touched waits for it too, so the running block takes no lock
// the parent's transaction holds.

// persistTables are the tables the end of a block writes outside its state: a read of one waits
// for the parent
var persistTables = map[string]bool{
	"log_transactions":       true,
	"log_transaction_counts": true,
	"rollback_tx":            true,
	"spent_info":             true,
	"notification_counts":    true,
	"block_chain":            true,
	"info_block":             true,
	"bft_exec_hashes":        true,
	"bft_validator_sets":     true,
}

// ErrParentFailed is a read that waited for a parent whose end failed: the block that read it
// runs again after its parent
var ErrParentFailed = errors.New("the block before failed to write its state")

// Pending is the state of a block that ran and is not yet committed, which the state of the next
// block reads through
type Pending struct {
	st *BlockState
	// dirty are the tables the block wrote in PostgreSQL, dirtyAll any of them
	dirty    map[string]bool
	dirtyAll bool
	// done is closed once the block committed, err nil, or failed
	once sync.Once
	done chan struct{}
	err  error
}

// Pending ends the run of the block: what the next block reads through. The state changes no more.
func (st *BlockState) Pending() (*Pending, error) {
	p := &Pending{st: st, done: make(chan struct{})}
	err := st.onBlockConn(func(ctx context.Context, c *stateConn) error {
		st.mu.RLock()
		defer st.mu.RUnlock()
		p.dirtyAll = st.dirtyAll || c.dirtyAll || st.allPG.Load() || st.schemaChanged
		p.dirty = make(map[string]bool, len(st.dirty)+len(c.dirty))
		for t := range st.dirty {
			p.dirty[t] = true
		}
		for t := range c.dirty {
			p.dirty[t] = true
		}
		for name, ts := range st.tables {
			if ts.pg.Load() {
				p.dirty[name] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Exclusive tells the next block cannot read through the block: it may have changed the schema
// or written any table in PostgreSQL
func (p *Pending) Exclusive() bool { return p.dirtyAll }

// Done tells the block committed, err nil, or failed
func (p *Pending) Done(err error) {
	p.once.Do(func() {
		p.err = err
		close(p.done)
	})
}

// Wait waits until the block committed or failed: ErrParentFailed then
func (p *Pending) Wait() error {
	<-p.done
	if p.err != nil {
		return errors.Join(ErrParentFailed, p.err)
	}
	return nil
}

// Committed tells the block committed: PostgreSQL has what it wrote
func (p *Pending) Committed() bool {
	select {
	case <-p.done:
		return p.err == nil
	default:
		return false
	}
}

// Touches tells the block wrote the table in PostgreSQL, or changed rows of it in its state, or
// the end of the block writes it: what reads the table outside the state waits for the block
func (p *Pending) Touches(table string) bool {
	if p.dirtyAll || p.dirty[table] || persistTables[table] {
		return true
	}
	if x, ok := p.st.known.Load(table); ok {
		return x.(*tableState).changed()
	}
	return false
}

// WaitFor waits for the block if it touches one of the tables (Touches), counting the barrier of
// the reason
func (p *Pending) WaitFor(reason string, tables ...string) error {
	if p == nil || p.Committed() {
		return nil
	}
	for _, t := range tables {
		if p.Touches(t) {
			metrics.BftPersistBarriers.WithLabelValues(reason).Inc()
			return p.Wait()
		}
	}
	return nil
}

// Outputs are the unspent outputs of the accounts of keyIDs after the block, of read: the outputs
// of PostgreSQL, unspent before the block, or after it once it committed. The block made the
// outputs of its height and spent those of its state of its height; the outputs keep the order
// of GetTxOutputs.
func (p *Pending) Outputs(read []SpentInfo, keyIDs []int64) []SpentInfo {
	st := p.st
	want := make(map[int64]bool, len(keyIDs))
	for _, k := range keyIDs {
		want[k] = true
	}
	type outKey struct {
		hash  string
		index int32
		key   int64
		block int64
	}
	keyOf := func(o *SpentInfo) outKey {
		return outKey{string(o.OutputTxHash), o.OutputIndex, o.OutputKeyId, o.BlockId}
	}
	var height int64
	spent := make(map[outKey]bool)
	var made []SpentInfo
	st.utxoMu.RLock()
	height = st.height
	for key, list := range st.outputs {
		if !want[key.KeyId] {
			continue
		}
		for i := range list {
			o := &list[i]
			switch {
			case o.BlockId == height && len(o.InputTxHash) == 0:
				// the columns GetTxOutputs reads
				made = append(made, SpentInfo{OutputTxHash: o.OutputTxHash, OutputIndex: o.OutputIndex,
					OutputKeyId: o.OutputKeyId, OutputValue: o.OutputValue, Ecosystem: o.Ecosystem, BlockId: o.BlockId})
			case o.BlockId != height && len(o.InputTxHash) > 0:
				spent[keyOf(o)] = true
			}
		}
	}
	st.utxoMu.RUnlock()
	out := make([]SpentInfo, 0, len(read)+len(made))
	for _, o := range read {
		if o.BlockId == height || spent[keyOf(&o)] {
			continue
		}
		out = append(out, o)
	}
	out = append(out, made...)
	slices.SortStableFunc(out, func(a, b SpentInfo) int {
		if c := cmp.Compare(a.OutputKeyId, b.OutputKeyId); c != 0 {
			return c
		}
		if c := cmp.Compare(a.BlockId, b.BlockId); c != 0 {
			return c
		}
		if c := bytes.Compare(a.OutputTxHash, b.OutputTxHash); c != 0 {
			return c
		}
		return cmp.Compare(a.OutputIndex, b.OutputIndex)
	})
	return out
}

// SetParent makes the state read through the state of the block before, which is not committed.
// It is set before the state reads anything.
func (st *BlockState) SetParent(p *Pending) {
	st.parent = p
}

// SetHeight is the height of the block of the state, which the outputs it made carry
func (st *BlockState) SetHeight(height int64) {
	st.utxoMu.Lock()
	st.height = height
	st.utxoMu.Unlock()
}

// barrier waits for the parent before a statement in PostgreSQL, counting it by the reason
func (st *BlockState) barrier(reason string) error {
	p := st.parent
	if p == nil || p.Committed() {
		return nil
	}
	metrics.BftPersistBarriers.WithLabelValues(reason).Inc()
	return p.Wait()
}

// parentBarrier waits for the parent, counting the barrier by the reason, before a statement in
// PostgreSQL that reads or writes one of the tables, or any table for all, the parent touched: PostgreSQL has, of a table the parent did
// not touch, the same rows before and after the parent commits, and the transaction of the parent
// takes no lock of it
func (st *BlockState) parentBarrier(reason string, tables []string, all bool) error {
	p := st.parent
	if p == nil || p.Committed() {
		return nil
	}
	if !all && !slices.ContainsFunc(tables, p.Touches) {
		return nil
	}
	return st.barrier(reason)
}

// parentTable is the state of the table in the parent, nil when the state does not read through
// it: no parent, or the parent did not change the table. The table of the parent is of the same
// meta: a table the parent wrote in PostgreSQL, or of another meta, waits for the parent before
// (parentWait).
func (st *BlockState) parentTable(m *tableMeta) *tableState {
	p := st.parent
	if p == nil {
		return nil
	}
	x, ok := p.st.known.Load(m.name)
	if !ok {
		return nil
	}
	pt := x.(*tableState)
	if pt.meta != m || pt.pg.Load() || !pt.changed() {
		return nil
	}
	return pt
}

// parentWait tells a table is read once the parent committed: the parent wrote it in
// PostgreSQL, the end of the parent writes it, or the parent changed it with another meta
func (st *BlockState) parentWait(m *tableMeta) bool {
	p := st.parent
	if p == nil || p.Committed() {
		return false
	}
	if p.dirtyAll || p.dirty[m.name] || persistTables[m.name] {
		return true
	}
	x, ok := p.st.known.Load(m.name)
	if !ok {
		return false
	}
	pt := x.(*tableState)
	return pt.pg.Load() || pt.meta != m && pt.changed()
}

// parentTouches tells the parent touched one of the tables of states, or any table for all: a
// select of them in PostgreSQL is no clean read while it has not committed
func (st *BlockState) parentTouches(states []*tableState, all bool) bool {
	p := st.parent
	if p == nil || p.Committed() {
		return false
	}
	if all {
		return true
	}
	for _, ts := range states {
		if ts.parent != nil || p.Touches(ts.meta.name) {
			return true
		}
	}
	return false
}

// parentRow is the row of the primary key pk in the parent, and whether the parent changed it: a
// nil row is one the parent deleted
func (pt *tableState) parentRow(pk string) (stateRow, bool) {
	rc, ok := pt.rows.load(pk)
	if !ok {
		return nil, false
	}
	return rc.row, true
}

// parentUnique is the row of the key of the unique index j in the parent, if a row the parent
// changed has it
func (pt *tableState) parentUnique(j int, key string) (stateRow, bool) {
	pk, ok := pt.uniq[j].load(key)
	if !ok {
		return nil, false
	}
	rc, ok := pt.rows.load(pk)
	if !ok || rc.row == nil {
		return nil, false
	}
	return rc.row, true
}

// parentKey is the row of a key of the primary key (j -1) or of the unique index j in the parent,
// and whether the parent decides it: it changed the row of the primary key, or a row it changed
// has the unique key
func (ts *tableState) parentKey(j int, key string) (stateRow, bool) {
	pt := ts.parent
	if pt == nil {
		return nil, false
	}
	if j < 0 {
		return pt.parentRow(key)
	}
	return pt.parentUnique(j, key)
}

// baseKey is the row of PostgreSQL of a key of the primary key (j -1) or of the unique index j,
// which query with params reads, nil for none. A row the parent changed is not the row of the key
// after the parent: the parent has the key on no row (parentKey).
func (ts *tableState) baseKey(ctx context.Context, c *stateConn, j int, key, query string, params []any) (stateRow, error) {
	r, ok := ts.base.get(j, key)
	if !ok {
		base, err := fetchRows(ctx, c, query, params)
		if err != nil {
			return nil, err
		}
		if len(base) > 0 {
			r = base[0]
		}
		ts.base.put(j, key, r)
	}
	if r != nil && ts.parent != nil {
		if _, changed := ts.parent.rows.load(ts.meta.pkOf(r)); changed {
			return nil, nil
		}
	}
	return r, nil
}
