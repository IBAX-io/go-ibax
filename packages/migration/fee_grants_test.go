/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package migration

import (
	"encoding/json"
	"strings"
	"testing"
)

// The fee grants and the fee categories are written only by fee_grant_writers, except the usage
// columns of a grant, which only the engine writes; the ecosystem wallets only by the engine. No
// contract may change these permissions or add a column (B6 design 3, 4).
func TestFeeTablesPermissions(t *testing.T) {
	const writer = "FeeGrantWriter()"
	type table struct {
		perms   map[string]string
		columns map[string]string
	}
	tables := map[string]table{}
	for _, row := range tableRow.FindAllStringSubmatch(firstTablesDataSQL, -1) {
		var tb table
		if err := json.Unmarshal([]byte(row[2]), &tb.perms); err != nil {
			t.Fatalf("%s: %v", row[1], err)
		}
		tables[row[1]] = tb
	}
	columns := map[string]map[string]string{}
	for _, name := range []string{"fee_grants", "ecosystem_wallets", "fee_categories"} {
		i := strings.Index(firstTablesDataSQL, "'"+name+"',")
		if i < 0 {
			t.Fatalf("table %s is not declared", name)
		}
		rest := firstTablesDataSQL[i:]
		parts := strings.SplitN(rest, "}'", 3)
		cols := parts[1][strings.Index(parts[1], "{"):] + "}"
		var c map[string]string
		if err := json.Unmarshal([]byte(cols), &c); err != nil {
			t.Fatalf("%s columns: %v", name, err)
		}
		columns[name] = c
		if !strings.HasPrefix(strings.TrimSpace(parts[2]), ",\n        'false'") {
			t.Errorf("%s: its permissions may be changed: %.40q", name, parts[2])
		}
	}

	grants := tables["fee_grants"].perms
	for _, action := range []string{"insert", "update", "delete"} {
		if grants[action] != writer {
			t.Errorf("fee_grants %s: %q", action, grants[action])
		}
		if tables["fee_categories"].perms[action] != writer {
			t.Errorf("fee_categories %s: %q", action, tables["fee_categories"].perms[action])
		}
	}
	for _, name := range []string{"fee_grants", "ecosystem_wallets", "fee_categories"} {
		if tables[name].perms["new_column"] != "false" {
			t.Errorf("%s new_column: %q", name, tables[name].perms["new_column"])
		}
	}
	for _, action := range []string{"insert", "update"} {
		if tables["ecosystem_wallets"].perms[action] != "false" {
			t.Errorf("ecosystem_wallets %s: %q", action, tables["ecosystem_wallets"].perms[action])
		}
	}
	for col, rule := range columns["fee_grants"] {
		want := writer
		switch col {
		case "period", "used", "token_used":
			want = "false"
		}
		if rule != want {
			t.Errorf("fee_grants column %s: %q, want %q", col, rule, want)
		}
	}
	if len(columns["fee_grants"]) != 12 {
		t.Errorf("fee_grants declares %d columns, want 12", len(columns["fee_grants"]))
	}
	for col, rule := range columns["ecosystem_wallets"] {
		if rule != "false" {
			t.Errorf("ecosystem_wallets column %s: %q", col, rule)
		}
	}
	for _, s := range []string{`"1_fee_grants"`, `"1_ecosystem_wallets"`, `"1_fee_categories"`} {
		if !strings.Contains(sqlFirstEcosystemSchema, s) {
			t.Errorf("the schema of ecosystem 1 has no table %s", s)
		}
	}
	if !strings.Contains(platformParametersDataSQL, "'fee_grant_writers', ''") {
		t.Error("no platform parameter fee_grant_writers")
	}
}
