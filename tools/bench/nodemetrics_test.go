/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package main

import (
	"strconv"
	"testing"
)

// TestProfileOfTheMetricsDelta checks that the profile of a step is the change of the metrics of a
// node over the step
func TestProfileOfTheMetricsDelta(t *testing.T) {
	scrape := func(blocks, seconds, txs, statements, verifies, cpu int) samples {
		text := `# TYPE ibax_block_stage_seconds histogram
ibax_block_stage_seconds_bucket{kind="generate",stage="total",le="+Inf"} ` + itoa(blocks) + `
ibax_block_stage_seconds_sum{kind="generate",stage="total"} ` + itoa(seconds) + `
ibax_block_stage_seconds_count{kind="generate",stage="total"} ` + itoa(blocks) + `
# TYPE ibax_block_txs histogram
ibax_block_txs_bucket{kind="generate",le="+Inf"} ` + itoa(blocks) + `
ibax_block_txs_sum{kind="generate"} ` + itoa(txs) + `
ibax_block_txs_count{kind="generate"} ` + itoa(blocks) + `
# TYPE ibax_block_db_statements histogram
ibax_block_db_statements_bucket{kind="generate",le="+Inf"} ` + itoa(blocks) + `
ibax_block_db_statements_sum{kind="generate"} ` + itoa(statements) + `
ibax_block_db_statements_count{kind="generate"} ` + itoa(blocks) + `
# TYPE ibax_sign_verify_seconds histogram
ibax_sign_verify_seconds_bucket{algo="ECC_Secp256k1",le="+Inf"} ` + itoa(verifies) + `
ibax_sign_verify_seconds_sum{algo="ECC_Secp256k1"} 1
ibax_sign_verify_seconds_count{algo="ECC_Secp256k1"} ` + itoa(verifies) + `
# TYPE ibax_tx_runs_total counter
ibax_tx_runs_total{run="parallel"} ` + itoa(txs-statements/100) + `
ibax_tx_runs_total{run="again"} ` + itoa(statements/100) + `
# TYPE ibax_bft_pace_rate_txs histogram
ibax_bft_pace_rate_txs_bucket{le="+Inf"} ` + itoa(blocks) + `
ibax_bft_pace_rate_txs_sum ` + itoa(txs*10) + `
ibax_bft_pace_rate_txs_count ` + itoa(blocks) + `
# TYPE ibax_bft_pace_behind_total counter
ibax_bft_pace_behind_total ` + itoa(blocks/2) + `
# TYPE ibax_bft_exec_rate_txs histogram
ibax_bft_exec_rate_txs_bucket{le="+Inf"} ` + itoa(blocks) + `
ibax_bft_exec_rate_txs_sum ` + itoa(txs*12) + `
ibax_bft_exec_rate_txs_count ` + itoa(blocks) + `
# TYPE ibax_bft_exec_idle_seconds histogram
ibax_bft_exec_idle_seconds_bucket{le="+Inf"} ` + itoa(blocks) + `
ibax_bft_exec_idle_seconds_sum ` + itoa(seconds) + `
ibax_bft_exec_idle_seconds_count ` + itoa(blocks) + `
# TYPE ibax_bft_driver_event_seconds histogram
ibax_bft_driver_event_seconds_bucket{event="proposal",le="+Inf"} ` + itoa(blocks) + `
ibax_bft_driver_event_seconds_sum{event="proposal"} ` + itoa(seconds) + `
ibax_bft_driver_event_seconds_count{event="proposal"} ` + itoa(blocks) + `
# TYPE process_cpu_seconds_total counter
process_cpu_seconds_total ` + itoa(cpu) + `
`
		s, err := parseMetrics(text)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	p := profileOf("n", delta(scrape(2, 1, 100, 400, 300, 10), scrape(6, 9, 900, 4400, 2700, 30)), 10)
	for name, got := range map[string]float64{
		"generate blocks": p.Blocks["generate"], "total ms": p.StageMs["generate/total"], "txs a block": p.TxsPerBlock["generate"],
		"statements a tx": p.StatementsPerTx["generate"], "signature checks": p.SignVerifies, "cores": p.CPUCores,
		"parallel runs": p.TxRuns["parallel"], "early runs": p.TxRuns["early"], "again runs": p.TxRuns["again"],
		"paced proposals": p.PaceSized, "pace rate": p.PaceRate, "paced behind": p.PaceBehind, "exec rate": p.ExecRate, "exec idle s": p.ExecIdleS,
		"driver proposal s": p.DriverEventS["proposal"],
	} {
		want := map[string]float64{"generate blocks": 4, "total ms": 2000, "txs a block": 200, "statements a tx": 5, "signature checks": 2400, "cores": 2,
			"parallel runs": 760, "early runs": 0, "again runs": 40,
			"paced proposals": 4, "pace rate": 2000, "paced behind": 2, "exec rate": 2400, "exec idle s": 8,
			"driver proposal s": 8}[name]
		if got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	if got := txRuns(p); got != "760 / 0 / 40 / 0" {
		t.Errorf("tx runs %q, want 760 / 0 / 40 / 0", got)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
