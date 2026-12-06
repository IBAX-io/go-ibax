/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

// Package bftmon is the state the consensus driver of a chain of the BFT consensus shows to the
// monitoring of its node (F18 design 4.9): the driver sets it, the API reads it
package bftmon

import (
	"maps"
	"slices"
	"sync"
	"time"
)

// The alerts of design 4.9, the value of the field alert of their log entries
const (
	Stall            = "bft_stall"
	ValidatorOffline = "bft_validator_offline"
	QuorumRisk       = "bft_quorum_risk"
	SetBelow4        = "bft_set_below_4"
	ValidatorStopped = "bft_validator_stopped"
	ReviewOverdue    = "bft_review_overdue"
	ClockSkew        = "bft_clock_skew"
	// ExecDiverged is the execution of the node that is not that of the chain: its executor
	// stopped and the node signs nothing till its operator restores it
	ExecDiverged = "bft_exec_diverged"
)

// The severities of the alerts
const (
	SeverityMajor   = "major"
	SeverityWarning = "warning"
)

// The steps of the timeouts
const (
	TimeoutPropose   = "propose"
	TimeoutPrevote   = "prevote"
	TimeoutPrecommit = "precommit"
)

// The counts of the consensus messages the node received, by what became of them
const (
	// MessagesAdmitted is the proposals and the votes the pool admitted
	MessagesAdmitted = "admitted"
	// MessagesDropped is the proposals and the votes the pool refused: of no validator of the set
	// or not of the proposer, out of the windows of the height and the round, of a signature that
	// does not verify, or past the two the pool keeps of a validator, height, round and type; and the
	// execution statuses of a signature that does not verify
	MessagesDropped = "dropped"
	// MessagesDuplicate is the proposals and the votes of the validator, height, round, type and
	// hash of one the pool has: the resends and the relays of the validators, which grow with the
	// rounds of a height as the others do not
	MessagesDuplicate = "duplicate"
	// MessagesUndecoded is the frames whose payload does not decode
	MessagesUndecoded = "undecoded"
	// FramesThrottled is the frames of the other nodes the node read past the rate of their stream,
	// after which it waited to read the next
	FramesThrottled = "throttled_frames"
	// TxFramesDropped is the frames of transactions of the node a full queue of a peer dropped
	TxFramesDropped = "dropped_tx_frames"
	// PoolFullTxs is the transactions of other nodes the pool left out for it or the account was
	// full: the transactions the pool of this node does not have when another proposes them
	PoolFullTxs = "pool_full_txs"
	// PendingPulled is the transactions the node took from a validator that said it had some
	// while its own pool had none
	PendingPulled = "pulled_txs"
	// RefusedTxRequests is the requests of the bodies of transactions closed unanswered past
	// those served at once
	RefusedTxRequests = "refused_tx_requests"
	// RefusedPendingRequests is the requests of the first transactions of the pool answered with
	// none: past those served at once, or of an address served in the interval
	RefusedPendingRequests = "refused_pending_requests"
)

// EscalationHeights is the last heights the escalation rate is of: the share of them committed
// after round 0
const EscalationHeights = 1000

// Severity is the severity of an alert, the value of the field severity of its log entries
func Severity(alert string) string {
	switch alert {
	case Stall, QuorumRisk, SetBelow4, ExecDiverged:
		return SeverityMajor
	}
	return SeverityWarning
}

// Alert is how an alert stands: Active while its condition holds, Count the log entries it made
// since the node started, Last the time of the last one
type Alert struct {
	Active bool      `json:"active"`
	Count  int64     `json:"count"`
	Last   time.Time `json:"last"`
}

// State is the state of the consensus of the node. Online is the validators of the set the node
// does not count as offline (package daemons, bft_alerts.go), Margin is Online − Quorum, Offline
// the public keys of the others, all as of the last busy height the node assessed (Assessed is
// false before the first). ClockDrift is how far the clock of the node is ahead of its time
// source. Timeouts is the timeouts that took effect at the height and round of the machine, by
// step, since the node started. Messages is the counts of the consensus messages since the node
// started, by what became of them.
type State struct {
	Height     uint64           `json:"height"`
	Validators int              `json:"validators"`
	Quorum     int              `json:"quorum"`
	Assessed   bool             `json:"assessed"`
	Online     int              `json:"online"`
	Margin     int              `json:"margin"`
	Offline    []string         `json:"offline"`
	ClockDrift int64            `json:"clock_drift_ms"`
	Alerts     map[string]Alert `json:"alerts"`
	Timeouts   map[string]int64 `json:"timeouts"`
	Messages   map[string]int64 `json:"messages"`
}

var (
	mu    sync.Mutex
	state = State{Alerts: map[string]Alert{}, Timeouts: map[string]int64{}, Messages: map[string]int64{}}
)

// Update changes the state under its lock
func Update(f func(s *State)) {
	mu.Lock()
	defer mu.Unlock()
	f(&state)
}

// Raise records a log entry of an alert at now and makes it active
func Raise(alert string, now time.Time) {
	Update(func(s *State) {
		a := s.Alerts[alert]
		a.Active, a.Count, a.Last = true, a.Count+1, now
		s.Alerts[alert] = a
	})
}

// Clear makes an alert inactive
func Clear(alert string) {
	Update(func(s *State) {
		if a, ok := s.Alerts[alert]; ok && a.Active {
			a.Active = false
			s.Alerts[alert] = a
		}
	})
}

// Count adds one to a count of the consensus messages
func Count(name string) { Add(name, 1) }

// Add adds n to a count of the consensus messages
func Add(name string, n int) {
	if n > 0 {
		Update(func(s *State) { s.Messages[name] += int64(n) })
	}
}

// Get is a copy of the state
func Get() State {
	mu.Lock()
	defer mu.Unlock()
	s := state
	s.Offline = slices.Clone(state.Offline)
	s.Alerts = maps.Clone(state.Alerts)
	s.Timeouts = maps.Clone(state.Timeouts)
	s.Messages = maps.Clone(state.Messages)
	return s
}
