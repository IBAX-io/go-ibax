/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package daemons

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/IBAX-io/go-ibax/packages/bft"
	"github.com/IBAX-io/go-ibax/packages/block"
	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/faults"
	"github.com/IBAX-io/go-ibax/packages/metrics"
	"github.com/IBAX-io/go-ibax/packages/service/bftmon"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"

	log "github.com/sirupsen/logrus"
)

// The executor of a chain of the BFT consensus (F18 direction A): the consensus orders the blocks
// and commits them, the executor executes the committed blocks after, in the order of the heights.
// It runs each block under DBLock (block.Run) and hands it to the persister, which writes it back
// and commits it (block.Run.Persist) while the executor runs the next block: one block at most
// persists while another runs. The executed height is that of the last block that committed. It
// starts from the block after it, so a node that stopped between the commit of a block and the
// commit of its execution executes it as it starts again. A committed block whose execution hash
// is not that of this node stops it: the execution of the node is not that of the chain
// (block.ErrExecHash).

const (
	// bftExecRetry is how long the executor waits before it executes again a block whose
	// execution failed for another reason than its execution hash, as the database did
	bftExecRetry = 5 * time.Second
	// bftRateMin is the fewest transactions of a block whose execution measures the rate of the
	// executor, and the fewest a proposer takes for its block once the rate is measured
	bftRateMin = 100
	// bftRateWindow is the last blocks of at least bftRateMin transactions whose execution the rate
	// of the executor is, their transactions over their time. The time of a block varies with its
	// transactions and the host, and a proposer sizes its block to the slowest rate of the
	// validators (bftPace.rate): the rate of the last block alone sized the blocks to the lowest
	// of the variations of the validators (4 validators, d4c: blocks 8–15% below the transactions
	// the slowest executor ran a second)
	bftRateWindow = 8
	// bftSyncWait is how long the synchronization waits for the executor before it verifies the
	// certificate of a height whose validators set the execution of a block before stores
	bftSyncWait = time.Minute
)

// errSetUnknown is a validators set of a height above what the executed blocks stored: the
// execution of block h stores the set of h+BftSetDelay
var errSetUnknown = errors.New("the node has not executed the block that stores the validators set")

// bftExecutor executes the committed blocks of the node
type bftExecutor struct {
	logger *log.Entry
	wake   chan struct{}

	mu sync.Mutex
	// executed is the height of the last block the node executed, and progress is closed as it
	// moves, for those that wait for it
	executed int64
	progress chan struct{}
	// stopped is the error that stopped the executor, ErrExecHash
	stopped error
	// rate is the transactions a second of the executor: the lower of those of the runs of the
	// blocks and of their persists, zero before a run
	rate     float64
	runs     rateWindow
	persists rateWindow
	runRate  float64
	// persistRate is the transactions a second of the persists, zero before one
	persistRate float64
	// job is the block that persists, nil for none; only the executor takes it
	job *persistJob
	// notify is called after each block the executor executes, with its height and the rate
	notify func(height int64, rate float64)
	// pace is the execution statuses of the validators
	pace bftPace
	// retryAt is when the executor tries again a block whose execution failed
	retryAt time.Time
	// committedAt is when the node committed the blocks it has not executed, and lastEnd when the
	// last execution ended: the idle time of the executor (metrics.BftExecIdle)
	committedAt map[int64]time.Time
	lastEnd     time.Time
}

var (
	bftExec      = &bftExecutor{wake: make(chan struct{}, 1), progress: make(chan struct{})}
	bftExecStart sync.Once
)

// startBftExecutor starts the executor once, from the executed height of the node
func startBftExecutor(ctx context.Context, logger *log.Entry) {
	bftExecStart.Do(func() {
		e := bftExec
		e.logger = logger.WithFields(log.Fields{"consensus": "bft", "executor": true})
		executed, err := sqldb.ExecutedHeight()
		if err != nil {
			e.logger.WithFields(log.Fields{"type": consts.DBError, "error": err}).Fatal("reading the executed height")
		}
		e.moved(executed)
		go e.run(ctx)
	})
}

// signal wakes the executor: the block of the height was committed
func (e *bftExecutor) signal(height int64) {
	e.mu.Lock()
	if e.committedAt == nil {
		e.committedAt = make(map[int64]time.Time)
	}
	e.committedAt[height] = time.Now()
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// setNotify sets what the executor calls after each block it executes
func (e *bftExecutor) setNotify(f func(height int64, rate float64)) {
	e.mu.Lock()
	e.notify = f
	e.mu.Unlock()
}

func (e *bftExecutor) run(ctx context.Context) {
	tick := time.NewTicker(bftTick)
	defer tick.Stop()
	for {
		for ctx.Err() == nil && e.step() {
		}
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-tick.C:
		}
	}
}

// persistJob is a block that ran and persists
type persistJob struct {
	run    *block.Run
	height int64
	txs    int
	// done is closed once the persist ended, err nil or its error
	done chan struct{}
	err  error
}

// step runs the block after the last one that ran if the node committed it, hands it to the
// persister once the block before persisted, and reports whether it did
func (e *bftExecutor) step() bool {
	e.mu.Lock()
	idle := e.stopped != nil || time.Now().Before(e.retryAt)
	e.mu.Unlock()
	if idle {
		return false
	}
	if j := e.job; j != nil && j.ended() {
		e.job = nil
		if !e.persisted(j) {
			return false
		}
	}
	DBLock()
	executed, committed, err := heights()
	if err != nil {
		DBUnlock()
		e.failed(executed+1, err)
		return false
	}
	// the commit of block 1 executes it, and a node that joins imports the executed state
	e.moved(executed)
	metrics.BftExecLag.Set(float64(committed - executed))
	height := executed + 1
	var parent *block.Run
	if j := e.job; j != nil {
		height, parent = j.height+1, j.run
	}
	if height > committed-faults.ExecHold() {
		DBUnlock()
		return false
	}
	start := time.Now()
	e.idle(height, start)
	var run *block.Run
	b, err := block.Committed(height)
	if err == nil {
		run, err = b.Run(parent)
	}
	DBUnlock()
	took := time.Since(start)
	if j := e.job; j != nil {
		e.job = nil
		wait := time.Now()
		<-j.done
		metrics.BftPersistWait.Observe(metrics.Since(wait))
		if j.err != nil && run != nil {
			run.Discard()
			run = nil
		}
		if !e.persisted(j) {
			return false
		}
	}
	if err != nil {
		e.failed(height, err)
		return false
	}
	e.mu.Lock()
	e.lastEnd = time.Now()
	if n := run.Txs(); n >= bftRateMin && took > 0 {
		metrics.BftExecRate.Observe(float64(n) / took.Seconds())
		e.runRate = e.runs.add(n, took)
		e.rate = lowerRate(e.runRate, e.persistRate)
	}
	e.mu.Unlock()
	j := &persistJob{run: run, height: height, txs: run.Txs(), done: make(chan struct{})}
	e.job = j
	go e.persist(j, committed)
	return true
}

// ended tells the persist of the job ended
func (j *persistJob) ended() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// persist persists the block of the job and wakes the executor: a block that committed is
// executed, its height and the rate notified
func (e *bftExecutor) persist(j *persistJob, committed int64) {
	defer func() {
		close(j.done)
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}()
	start := time.Now()
	if j.err = j.run.Persist(); j.err != nil {
		return
	}
	took := time.Since(start)
	e.mu.Lock()
	if j.txs >= bftRateMin && took > 0 {
		e.persistRate = e.persists.add(j.txs, took)
		e.rate = lowerRate(e.runRate, e.persistRate)
	}
	notify, rate := e.notify, e.rate
	e.mu.Unlock()
	metrics.BftExecLag.Set(float64(committed - j.height))
	e.moved(j.height)
	e.logger.WithFields(log.Fields{"height": j.height, "txs": j.txs, "persist": took, "lag": committed - j.height}).
		Debug("executed")
	if notify != nil {
		notify(j.height, rate)
	}
}

// persisted takes the end of the persist of a job, once no block runs, and reports whether it
// committed: a failed one puts back the state in memory before its block, and its block is
// executed again after bftExecRetry
func (e *bftExecutor) persisted(j *persistJob) bool {
	if j.err == nil {
		return true
	}
	err := j.err
	DBLock()
	if errMem := j.run.Restore(); errMem != nil {
		err = errors.Join(err, errMem)
	}
	DBUnlock()
	e.failed(j.height, err)
	return false
}

// lowerRate is the lower of the rates of the runs and of the persists, that of the runs before a
// persist measured its rate
func lowerRate(run, persist float64) float64 {
	if persist > 0 && persist < run {
		return persist
	}
	return run
}

// idle observes the time the executor was idle before it started the execution of the height at
// start: from the commit of the block, or the end of the execution before it if that came later.
// Nothing for the first execution of the node, or for a block it committed before it started.
func (e *bftExecutor) idle(height int64, start time.Time) {
	e.mu.Lock()
	at, ok := e.committedAt[height]
	for h := range e.committedAt {
		if h <= height {
			delete(e.committedAt, h)
		}
	}
	lastEnd := e.lastEnd
	e.mu.Unlock()
	if !ok || lastEnd.IsZero() {
		return
	}
	if lastEnd.After(at) {
		at = lastEnd
	}
	metrics.BftExecIdle.Observe(max(start.Sub(at), 0).Seconds())
}

// failed takes an execution of the height that failed: an execution hash not that of the node
// stops the executor, another error is tried again after bftExecRetry
func (e *bftExecutor) failed(height int64, err error) {
	fields := log.Fields{"type": consts.BlockError, "height": height, "error": err}
	e.mu.Lock()
	defer e.mu.Unlock()
	if errors.Is(err, block.ErrExecHash) {
		e.stopped = err
		var diverged *block.ExecHashError
		if errors.As(err, &diverged) {
			fields["exec_height"] = diverged.ExecHeight
			fields["chain_exec_hash"] = hex.EncodeToString(diverged.Chain)
			fields["node_exec_hash"] = hex.EncodeToString(diverged.Node)
		}
		logAlert(e.logger, bftmon.ExecDiverged, time.Now(), fields,
			"the execution of this node is not that of the chain: the executor stops and the node signs nothing")
		close(e.progress)
		e.progress = make(chan struct{})
		return
	}
	e.retryAt = time.Now().Add(bftExecRetry)
	e.logger.WithFields(fields).Error("executing a committed block")
}

// halted is the error that stopped the executor, ErrExecHash, or nil
func (e *bftExecutor) halted() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopped
}

// moved takes the executed height
func (e *bftExecutor) moved(height int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if height > e.executed {
		e.executed = height
	}
	close(e.progress)
	e.progress = make(chan struct{})
}

// wait waits until the node executed the block of the height, up to the deadline
func (e *bftExecutor) wait(ctx context.Context, height int64, deadline time.Time) error {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for {
		e.mu.Lock()
		executed, stopped, progress := e.executed, e.stopped, e.progress
		e.mu.Unlock()
		switch {
		case executed >= height:
			return nil
		case stopped != nil:
			return stopped
		}
		select {
		case <-progress:
		case <-timer.C:
			return fmt.Errorf("%w %d: the node executed up to %d", block.ErrNotExecuted, height, executed)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// rateWindow is the transactions and the time of the execution of the last bftRateWindow blocks
type rateWindow struct {
	txs  [bftRateWindow]int
	took [bftRateWindow]time.Duration
	next int
}

// add takes the execution of a block of txs transactions that took the time, and is the rate of
// the blocks of the window: their transactions a second
func (w *rateWindow) add(txs int, took time.Duration) float64 {
	w.txs[w.next], w.took[w.next] = txs, took
	w.next = (w.next + 1) % bftRateWindow
	var n int
	var t time.Duration
	for i := range bftRateWindow {
		n, t = n+w.txs[i], t+w.took[i]
	}
	return float64(n) / t.Seconds()
}

// capacity is the transactions the proposer of the key takes at most for its block after the
// committed height: capacityOf the rate of the slowest executor of the validators of the set
// (bftPace.rate), max_tx_block before the executor of the node measured its rate
func (e *bftExecutor) capacity(set bft.Validators, self []byte, committed int64) int {
	e.mu.Lock()
	own := e.rate
	e.mu.Unlock()
	if own == 0 {
		return syspar.GetMaxTxCount()
	}
	rate, behind := e.pace.rate(set, self, own, committed, time.Now())
	metrics.BftPaceRate.Observe(rate)
	if behind {
		metrics.BftPaceBehind.Inc()
	}
	return capacityOf(rate, syspar.GetMaxTxCount())
}

// capacityOf is the transactions an executor of the rate runs in syspar.BftExecTarget, at least
// bftRateMin, at most the limit
func capacityOf(rate float64, limit int) int {
	return min(max(int(rate*syspar.BftExecTarget.Seconds()), bftRateMin), limit)
}

// heights is the executed and the committed heights of the node
func heights() (executed, committed int64, err error) {
	if executed, err = sqldb.ExecutedHeight(); err != nil {
		return 0, 0, err
	}
	committed, err = sqldb.CommittedHeight()
	return executed, committed, err
}

// knownValidators is the validators set of the height, which the node knows once it executed the
// block BftSetDelay before it (errSetUnknown before)
func knownValidators(height uint64) (bft.Validators, error) {
	executed, err := sqldb.ExecutedHeight()
	if err != nil {
		return bft.Validators{}, err
	}
	if int64(height) > executed+consts.BftSetDelay {
		return bft.Validators{}, fmt.Errorf("%w: height %d, executed %d", errSetUnknown, height, executed)
	}
	return validatorsAt(height)
}

// commitMu orders the commits of the consensus and of the synchronization
var commitMu sync.Mutex

// commitCertified commits the block of a certificate unless the node committed its height, hands
// it to the executor, and reports whether it committed it
func commitCertified(bin []byte, cert *bft.Certificate) (bool, error) {
	commitMu.Lock()
	defer commitMu.Unlock()
	committed, err := sqldb.CommittedHeight()
	if err != nil {
		return false, err
	}
	if committed >= int64(cert.Height) {
		return false, nil
	}
	if _, err := block.Commit(bin, cert); err != nil {
		return false, err
	}
	bftExec.signal(int64(cert.Height))
	return true, nil
}
