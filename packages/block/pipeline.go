/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package block

import (
	"errors"
	"fmt"
	"time"

	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/metrics"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/transaction"

	log "github.com/sirupsen/logrus"
)

// The execution of a committed block of an ordered chain is in two parts (the persist pipeline of
// the executor): Run executes its transactions, the fees, the parameters they changed and the
// validators set it leaves, which the next block reads; Persist writes its state, its records,
// its validators set, its execution hash and info_block in the transaction of the block, and
// commits it. The next block runs while the block before persists, reading its state through it
// (sqldb.Pending): the results are those of the blocks executed one after the other.

// errDiscarded is the end of a run that does not persist: the block before failed
var errDiscarded = errors.New("the run of the block was discarded")

// Run is a block that ran and has not persisted
type Run struct {
	b    *Block
	dbTx *sqldb.DbTransaction
	// mem is the state in memory before the block, which a failed persist puts back
	mem   memState
	state *stateExec
	// pending is what the next block reads through until the block committed
	pending *sqldb.Pending
	// body is the transactions of the block without the delayed contracts it ran first
	body []*transaction.Transaction
	// history is the history blocks of the parameters before the block
	history int64
}

// Txs is the count of the transactions of the block, without the delayed contracts it ran
func (run *Run) Txs() int { return len(run.body) }

// Run executes the transactions of a block of an ordered chain the chain committed, as every node
// does once, in the order of the heights, in a database transaction it keeps for Persist. The
// block before it has persisted, or is parent, which persists while the block runs. The contracts
// of the virtual machine, the language sources and the platform parameters are as they were before
// the block if it fails, once the block before persisted; if that failed, they are as the block
// before changed them, which the failure of its persist puts back (Restore).
func (b *Block) Run(parent *Run) (*Run, error) {
	if !b.ordered() || b.IsGenesis() {
		return nil, fmt.Errorf("block %d of version %d is not executed after its order", b.Header.BlockId, b.Header.Version)
	}
	var pp *sqldb.Pending
	if parent != nil {
		pp = parent.pending
		// the block reads what the block before wrote outside its state, or the state hash of a
		// snapshot it takes once it committed; partitions the end of the block before drops at a
		// retention boundary take the locks of what the block writes
		if why := waitBefore(parent, b); why != "" {
			if !pp.Committed() {
				metrics.BftPersistBarriers.WithLabelValues(why).Inc()
			}
			if err := pp.Wait(); err != nil {
				return nil, err
			}
			pp = nil
		}
	}
	logger := b.GetLogger()
	b.beginProfile()
	mem := takeMemState()
	dbTx, err := sqldb.StartTransaction()
	if err != nil {
		b.prof = nil
		logger.WithFields(log.Fields{"type": consts.DBError, "error": err}).Error("starting db transaction")
		return nil, err
	}
	run := &Run{b: b, dbTx: dbTx, mem: mem, body: b.Transactions}
	fail := func(err error) (*Run, error) {
		if run.state != nil {
			run.state.stopStream()
		}
		dbTx.Rollback()
		b.Notifications = nil
		b.prof = nil
		b.Transactions, b.systemTxs = run.body, 0
		// the platform parameters and the column types read again are those of PostgreSQL once
		// the block before committed; if it failed, its Restore puts back the state before it
		if pp != nil {
			if errP := pp.Wait(); errP != nil {
				return nil, errors.Join(err, errP)
			}
		}
		if errMem := mem.restore(); errMem != nil {
			return nil, errors.Join(err, errMem)
		}
		return nil, err
	}
	// the chain agreed on the execution hash the block carries, of the block BftExecDepth before
	// it, and on its state hash: a node whose execution differs executes no further
	if err := b.checkExecHash(); err != nil {
		return fail(err)
	}
	if err := b.checkStateHash(); err != nil {
		return fail(err)
	}
	b.verifySignatures()
	if err := pp.WaitFor("delayed_contracts", "1_delayed_contracts"); err != nil {
		return fail(err)
	}
	system, err := b.delayedTxs(dbTx)
	if err != nil {
		return fail(err)
	}
	// the delayed contracts due at the height run first, as transactions of the block that it
	// does not store
	b.Transactions, b.systemTxs = append(system, run.body...), len(system)
	r := b.beginRun(dbTx)
	r.parent = pp
	err = r.close(r.execute())
	run.state = r.state
	if err != nil {
		return fail(err)
	}
	if run.state == nil {
		return fail(fmt.Errorf("block %d ran without a state", b.Header.BlockId))
	}
	run.history = syspar.GetHistoryBlocks()
	// the parameters the transactions changed, and the validators set the block leaves, as the
	// state has them after the transactions and the fees
	if b.SysUpdate {
		if err := run.state.read(syspar.SysUpdate); err != nil {
			return fail(fmt.Errorf("updating syspar: %w", err))
		}
		b.SysUpdate = false
	}
	if err := run.state.read(b.leaveValidators); err != nil {
		return fail(err)
	}
	if run.pending, err = run.state.st.Pending(); err != nil {
		return fail(err)
	}
	return run, nil
}

// waitBefore is why a block runs once the block before it persisted, "" for none
func waitBefore(parent *Run, b *Block) string {
	switch {
	case parent.pending.Exclusive():
		return "exclusive"
	case sqldb.IsRetentionBoundary(parent.b.Header.BlockId):
		return "retention"
	case stateHeight(b.Header.BlockId) != 0:
		return "state_hash"
	}
	return ""
}

// Persist writes the run of the block in its transaction and commits it: its state, the records
// of its transactions, its validators set, its execution hash and info_block. A failed persist
// rolls the transaction back; the state in memory is as the block left it until Restore.
func (run *Run) Persist() error {
	b, dbTx, e := run.b, run.dbTx, run.state
	defer func() { b.Transactions, b.systemTxs = run.body, 0 }()
	fail := func(err error) error {
		dbTx.Rollback()
		b.Notifications = nil
		b.prof = nil
		run.pending.Done(err)
		return err
	}
	e.stopStream()
	written := e.written
	b.stage(metrics.StageStream, time.Now().Add(-written.spent))
	if e.streamErr != nil {
		return fail(e.streamErr)
	}
	if err := e.flush(); err != nil {
		return fail(err)
	}
	start := time.Now()
	err := b.afterPlay(dbTx, written, run.history)
	b.stage(metrics.StageAfter, start)
	if err != nil {
		return fail(err)
	}
	start = time.Now()
	if err := b.storeValidators(dbTx); err != nil {
		return fail(err)
	}
	if err := b.storeExecHash(dbTx); err != nil {
		return fail(err)
	}
	if err := b.writeExecuted(dbTx); err != nil {
		return fail(err)
	}
	b.stage(metrics.StageInsert, start)
	start = time.Now()
	if err := dbTx.Commit(); err != nil {
		return fail(err)
	}
	states.afterCommit(b.Header.BlockId)
	run.pending.Done(nil)
	sqldb.AnalyzeRange(b.Header.BlockId)
	for _, reason := range b.discards {
		metrics.BftDiscardedTxs.WithLabelValues(discardNames[reason]).Inc()
	}
	b.stage(metrics.StageCommit, start)
	start = time.Now()
	for _, q := range b.Notifications {
		q.Send()
	}
	b.stage(metrics.StageNotify, start)
	b.endProfile(dbTx)
	return nil
}

// Discard ends a run that does not persist, as the block before failed: its transaction rolled
// back. The state in memory is put back by the Restore of the block before.
func (run *Run) Discard() {
	run.state.stopStream()
	run.dbTx.Rollback()
	run.b.Notifications = nil
	run.b.prof = nil
	run.b.Transactions, run.b.systemTxs = run.body, 0
	run.pending.Done(errDiscarded)
}

// Restore puts back the state in memory before the block, after its persist failed, once no
// block runs
func (run *Run) Restore() error {
	return run.mem.restore()
}
