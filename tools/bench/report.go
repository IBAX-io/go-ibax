/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// report is the result of a run: the network, its accounts and the steps of each workload
type report struct {
	Time      time.Time `json:"time"`
	Label     string    `json:"label,omitempty"`
	Nodes     []string  `json:"nodes"`
	NetworkID int64     `json:"network_id"`
	Cryptoer  string    `json:"cryptoer"`
	Hasher    string    `json:"hasher"`
	Algo      string    `json:"algo"`
	Accounts  int       `json:"accounts"`
	P99Ms     int64     `json:"p99_target_ms"`
	Steps     []step    `json:"steps"`
	// Max is the highest rate of each workload at which a step passed, and Peak the highest TPS of
	// a step of each
	Max  map[string]int     `json:"max_rate"`
	Peak map[string]float64 `json:"peak_tps"`
}

func (r *report) finish() {
	r.Max, r.Peak = map[string]int{}, map[string]float64{}
	for _, s := range r.Steps {
		r.Peak[s.Workload] = max(r.Peak[s.Workload], s.TPS)
		if s.Pass && s.Rate > r.Max[s.Workload] {
			r.Max[s.Workload] = s.Rate
		}
	}
}

// write writes the report as bench-TIME.json and bench-TIME.md in the directory, each through a
// file renamed over it, so that a reader never sees half of one
func (r *report) write(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	base := filepath.Join(dir, "bench-"+r.Time.Format("20060102-150405"))
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	if err := writeFile(base+".json", b); err != nil {
		return "", err
	}
	return base, writeFile(base+".md", []byte(r.markdown()))
}

func writeFile(name string, b []byte) error {
	if err := os.WriteFile(name+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

func (r *report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Bench %s\n\n", r.Time.Format(time.RFC3339))
	if r.Label != "" {
		fmt.Fprintf(&b, "%s\n\n", r.Label)
	}
	fmt.Fprintf(&b, "| Item | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| Nodes | %d: %s |\n", len(r.Nodes), strings.Join(r.Nodes, ", "))
	fmt.Fprintf(&b, "| Network | %d, node keys %s, hash %s |\n", r.NetworkID, r.Cryptoer, r.Hasher)
	fmt.Fprintf(&b, "| Accounts | %d of %s |\n", r.Accounts, r.Algo)
	fmt.Fprintf(&b, "| P99 target | %d ms, to a block of every node |\n\n", r.P99Ms)

	b.WriteString("## Highest passing rate and peak TPS\n\n| Workload | Highest passing rate (tx/s) | Peak TPS |\n|---|---|---|\n")
	names := []string{}
	for _, s := range r.Steps {
		if !slices.Contains(names, s.Workload) {
			names = append(names, s.Workload)
		}
	}
	for _, n := range names {
		fmt.Fprintf(&b, "| %s | %d | %.0f |\n", n, r.Max[n], r.Peak[n])
	}

	b.WriteString("\n## Steps\n\n")
	b.WriteString("| Workload | Rate | Sent | In blocks (all nodes) | Failed | Refused | Lost | TPS | P50 / P95 / P99 / max ms, first node | P50 / P95 / P99 / max ms, all nodes | Blocks | Txs/block | Block interval ms | Pass |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	q := func(v quantiles) string { return fmt.Sprintf("%.0f / %.0f / %.0f / %.0f", v.P50, v.P95, v.P99, v.Max) }
	for _, s := range r.Steps {
		fmt.Fprintf(&b, "| %s | %d | %d | %d (%d) | %d | %d | %d | %.0f | %s | %s | %d | %.0f | %.0f | %v |\n",
			s.Workload, s.Rate, s.Sent, s.InBlock, s.InAll, s.FailedInBlock, s.Refused, s.Unsent+s.Lost, s.TPS,
			q(s.Latency), q(s.LatencyAll), s.Blocks, s.TxsPerBlock, s.BlockIntervalMs, s.Pass)
	}

	for _, s := range r.Steps {
		if len(s.Failures) == 0 && len(s.Nodes) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n### %s at %d/s\n\n", s.Workload, s.Rate)
		if len(s.Failures) > 0 {
			b.WriteString("| Failure | Count |\n|---|---|\n")
			for _, k := range sortedKeys(s.Failures) {
				fmt.Fprintf(&b, "| %s | %d |\n", strings.ReplaceAll(k, "|", "\\|"), s.Failures[k])
			}
			b.WriteString("\n")
		}
		if len(s.Nodes) > 0 {
			b.WriteString("| Node | Blocks by kind | Mean stage ms | Txs/block | Statements/tx | Tx stage µs | Tx runs parallel / early / again / ordered | Signature checks | Pace sized / behind, txs/s | Exec txs/s, idle s | DBLock wait / hold s | CPU cores | RSS MiB |\n")
			b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
			for _, p := range s.Nodes {
				fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s | %.0f | %.0f / %.0f, %.0f | %.0f, %.1f | %.1f / %.1f | %.2f | %.0f |\n",
					p.Node, kv(p.Blocks, "%.0f"), kv(p.StageMs, "%.1f"), kv(p.TxsPerBlock, "%.0f"), kv(p.StatementsPerTx, "%.1f"),
					kv(p.TxStageUs, "%.0f"), txRuns(p), p.SignVerifies, p.PaceSized, p.PaceBehind, p.PaceRate, p.ExecRate, p.ExecIdleS,
					p.LockWaitS, p.LockHoldS, p.CPUCores, p.RSSMiB)
			}
		}
	}
	return b.String()
}

// txRuns is the committed runs of transactions of a node by how they ran, in the order of
// txRunLabels, then the labels it does not know
func txRuns(p nodeProfile) string {
	parts := make([]string, 0, len(p.TxRuns))
	for _, run := range txRunLabels {
		parts = append(parts, fmt.Sprintf("%.0f", p.TxRuns[run]))
	}
	out := strings.Join(parts, " / ")
	for _, run := range sortedKeys(p.TxRuns) {
		if !slices.Contains(txRunLabels, run) {
			out += fmt.Sprintf(", %s %.0f", run, p.TxRuns[run])
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func kv(m map[string]float64, format string) string {
	parts := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		parts = append(parts, k+" "+fmt.Sprintf(format, m[k]))
	}
	return strings.Join(parts, "<br>")
}
