/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package daemons

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/IBAX-io/go-ibax/packages/bft"
	"github.com/IBAX-io/go-ibax/packages/block"
	"github.com/IBAX-io/go-ibax/packages/common/crypto"

	log "github.com/sirupsen/logrus"
)

// signApp proposes one block and takes every block
type signApp struct{}

func (signApp) Value(height uint64, round uint32) ([]byte, bft.Hash, error) {
	b := []byte("a block")
	return b, sha256.Sum256(b), nil
}
func (signApp) Valid(uint64, bft.Hash, []byte) bool { return true }
func (signApp) Timely(*bft.Proposal) bool           { return true }

// signDriver is the driver of validator self of a set of 4 at height 1, with no database and no
// network: its store and transmit log what the driver stores and sends
type signDriver struct {
	*bftDriver
	failStore bool
	log       []string
	stored    *bft.SignState
	sent      []bft.Output
	// restart is a new machine of the keys of the validator, as after a restart of the node, of
	// the app, signApp unless the test sets another
	restart func() *bft.Machine
	app     bft.App
	// at is a new machine of the keys of the validator at a height, and set the validators
	at  func(height uint64) *bft.Machine
	set bft.Validators
}

func newSignDriver(t *testing.T, ctx context.Context, proposer bool) *signDriver {
	t.Helper()
	crypto.InitAsymAlgo("ECC_P256")
	var set bft.Validators
	var keys [][2][]byte
	for range 4 {
		private, public, err := crypto.GenNodeKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, [2][]byte{private, public})
		set.Keys = append(set.Keys, public)
	}
	self := set.Proposer(1, 0)
	if !proposer {
		self = (self + 1) % 4
	}
	logger := log.WithFields(log.Fields{})
	logger.Logger.SetLevel(log.FatalLevel)
	d := &signDriver{bftDriver: &bftDriver{ctx: ctx, logger: logger, networkID: 7, events: make(chan any, bftEvents),
		bodies: newBftBodies()}, app: signApp{}}
	d.pool = bft.NewPool(7, 10, 1, set)
	d.at = func(height uint64) *bft.Machine {
		return bft.NewMachine(bft.DefaultConfig, d.app, keys[self][0], keys[self][1], 7, height, set)
	}
	d.restart = func() *bft.Machine { return d.at(1) }
	d.set = set
	d.m = d.restart()
	d.store = func(s *bft.SignState) error {
		if d.failStore {
			d.log = append(d.log, "store failed")
			return errors.New("the database is down")
		}
		d.log = append(d.log, "store")
		d.stored = s
		return nil
	}
	d.transmit = func(o bft.Output) {
		d.log = append(d.log, "send")
		d.sent = append(d.sent, o)
	}
	return d
}

// has reports whether the stored state has the message the driver sent
func (d *signDriver) has(o bft.Output) bool {
	for _, p := range d.stored.Proposals {
		if o.Proposal != nil && p.Round == o.Proposal.Round && p.Hash == o.Proposal.Hash {
			return true
		}
	}
	for _, v := range d.stored.Votes {
		if o.Vote != nil && v.Round == o.Vote.Round && v.Type == o.Vote.Type && v.Hash == o.Vote.Hash {
			return true
		}
	}
	return false
}

// The driver sends a message the machine signed only after it stored the sign state that has it
// (design 4.8): a state it cannot store holds the messages, they are neither sent nor in the pool
// the driver resends from, and they go once the state is stored; a restart from the stored state
// signs nothing of a round the node signed in
func TestBftDriverStoresBeforeSending(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newSignDriver(t, ctx, true)
	d.failStore = true
	d.apply(d.m.Start())
	if len(d.sent) != 0 || len(d.unsent) == 0 {
		t.Fatalf("with no stored state: %d messages sent, %d held", len(d.sent), len(d.unsent))
	}
	if msgs := d.pool.Messages(1); len(msgs) != 0 {
		t.Fatalf("%d messages to resend with no stored state", len(msgs))
	}
	d.failStore = false
	d.saveUnsaved()
	if len(d.sent) == 0 || d.sent[0].Proposal == nil {
		t.Fatalf("the proposal is not sent once its state is stored: %v", d.log)
	}
	if d.log[0] != "store failed" || d.log[1] != "store" {
		t.Fatalf("the order %v", d.log)
	}
	for i, o := range d.sent {
		if !d.has(o) {
			t.Fatalf("message %d sent is not in the stored state", i)
		}
	}
	if msgs := d.pool.Messages(1); len(msgs) != len(d.sent) {
		t.Fatalf("%d messages to resend, %d sent", len(msgs), len(d.sent))
	}

	// a validator that is not the proposer prevotes nil on the timeout of the proposal
	d = newSignDriver(t, ctx, false)
	d.apply(d.m.Start())
	if len(d.sent) != 0 || d.stored != nil {
		t.Fatal("a validator that is not the proposer signed on the start")
	}
	d.apply(d.m.OnTimeout(bft.Timeout{Height: 1, Round: 0, Step: bft.StepPropose}))
	if len(d.sent) != 1 || d.sent[0].Vote == nil || d.sent[0].Vote.Type != bft.TypePrevote {
		t.Fatalf("the prevote of the timeout: %d messages", len(d.sent))
	}
	if len(d.log) != 2 || d.log[0] != "store" || d.log[1] != "send" || !d.has(d.sent[0]) {
		t.Fatalf("the prevote is sent before its state is stored: %v", d.log)
	}

	// the node restarts with a new machine that restores what the node stored, and signs from
	// the round after it: nothing of round 0 again
	d.m = d.restart()
	s, err := bft.UnmarshalSignState(d.stored.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	signed := d.stored.Round
	d.sent, d.log = nil, nil
	d.apply(d.m.Restore(s))
	if d.m.Round() <= signed {
		t.Fatalf("the restart is at round %d, the node signed in round %d", d.m.Round(), signed)
	}
	d.apply(d.m.OnTimeout(bft.Timeout{Height: 1, Round: signed, Step: bft.StepPropose}))
	d.apply(d.m.OnTimeout(bft.Timeout{Height: 1, Round: d.m.Round(), Step: bft.StepPropose}))
	if len(d.sent) == 0 {
		t.Fatal("the restarted machine signs nothing in its round")
	}
	for _, o := range d.sent {
		if o.Vote != nil && o.Vote.Round <= signed || o.Proposal != nil && o.Proposal.Round <= signed {
			t.Fatalf("a message of a round the node signed in, after the restart from round %d", signed)
		}
		if !d.has(o) {
			t.Fatal("a message sent after the restart is not in the stored state")
		}
	}
}

// A node whose stored sign state is of a height above its chain, as after a restore of its database
// from an older snapshot, signs nothing below that height: no message, no sign state written over
// the stored one. At the height of the state it restores the state and signs from the round after.
func TestBftDriverHoldsSigningBelowTheStoredHeight(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newSignDriver(t, ctx, true)
	// the state the validator stored at height 3: a prevote of round 0
	m3 := d.at(3)
	m3.Start()
	m3.OnTimeout(bft.Timeout{Height: 3, Round: 0, Step: bft.StepPropose})
	ahead := m3.TakeSignState()
	if ahead == nil || len(ahead.Votes) == 0 {
		t.Fatal("no sign state at height 3")
	}
	ahead, err := bft.UnmarshalSignState(ahead.Marshal())
	if err != nil {
		t.Fatal(err)
	}

	d.signedAhead = ahead
	for h := uint64(1); h < 3; h++ {
		if h > 1 {
			d.m.NewHeight(h, d.set)
		}
		d.holdSigning()
		d.apply(d.m.Start())
		for r := uint32(0); r < 3; r++ {
			d.apply(d.m.OnTimeout(bft.Timeout{Height: h, Round: r, Step: bft.StepPropose}))
			d.apply(d.m.OnTimeout(bft.Timeout{Height: h, Round: r, Step: bft.StepPrevote}))
			d.apply(d.m.OnTimeout(bft.Timeout{Height: h, Round: r, Step: bft.StepPrecommit}))
		}
		if len(d.sent) != 0 || d.stored != nil || len(d.unsent) != 0 {
			t.Fatalf("height %d below the stored state: %d messages sent, %d held, state stored %v", h, len(d.sent), len(d.unsent), d.stored != nil)
		}
		if d.signedAhead == nil {
			t.Fatalf("height %d: the stored state is no longer held", h)
		}
	}

	d.pool = bft.NewPool(7, 10, 3, d.set)
	d.m.NewHeight(3, d.set)
	d.holdSigning()
	if d.signedAhead != nil {
		t.Fatal("the state is held at its height")
	}
	if d.m.Round() <= ahead.Round {
		t.Fatalf("the restore at height 3 is at round %d, the node signed in round %d", d.m.Round(), ahead.Round)
	}
	if msgs := d.pool.Messages(3); len(msgs) < len(ahead.Votes) {
		t.Fatalf("the pool resends %d messages, the state has %d votes", len(msgs), len(ahead.Votes))
	}
	d.apply(d.m.OnTimeout(bft.Timeout{Height: 3, Round: d.m.Round(), Step: bft.StepPropose}))
	if len(d.sent) == 0 {
		t.Fatal("the node signs nothing at the height of the stored state")
	}
	for _, o := range d.sent {
		if o.Vote != nil && (o.Vote.Height != 3 || o.Vote.Round <= ahead.Round) || o.Proposal != nil && o.Proposal.Round <= ahead.Round {
			t.Fatal("a message of a round the node signed in at height 3")
		}
	}

	// a stored state of a height below the machine's holds nothing
	d = newSignDriver(t, ctx, true)
	d.m.NewHeight(4, d.set)
	d.signedAhead = ahead
	d.holdSigning()
	if d.signedAhead != nil {
		t.Fatal("a state below the height is held")
	}
}

// A node whose executor stopped on an execution hash of the chain not that of its own signs
// nothing: no proposal, no vote, not even of nil, and stores no sign state
func TestBftDriverSignsNothingOnceTheExecutorStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	saved := bftExec
	bftExec = testExecutor(0)
	t.Cleanup(func() { bftExec = saved })

	// the proposer of height 1 signs a proposal and votes before the stop
	d := newSignDriver(t, ctx, true)
	d.holdSigning()
	d.apply(d.m.Start())
	if len(d.sent) == 0 {
		t.Fatal("the proposer signs nothing with its executor running")
	}

	bftExec.failed(1, &block.ExecHashError{Height: 1, ExecHeight: 0})
	d = newSignDriver(t, ctx, true)
	d.holdSigning()
	d.apply(d.m.Start())
	for r := uint32(0); r < 3; r++ {
		d.apply(d.m.OnTimeout(bft.Timeout{Height: 1, Round: r, Step: bft.StepPropose}))
		d.apply(d.m.OnTimeout(bft.Timeout{Height: 1, Round: r, Step: bft.StepPrevote}))
		d.apply(d.m.OnTimeout(bft.Timeout{Height: 1, Round: r, Step: bft.StepPrecommit}))
	}
	if len(d.sent) != 0 || d.stored != nil || len(d.unsent) != 0 {
		t.Fatalf("a node of a stopped executor: %d messages sent, %d held, state stored %v", len(d.sent), len(d.unsent), d.stored != nil)
	}
}
