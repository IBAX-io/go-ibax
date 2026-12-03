/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	qb "github.com/IBAX-io/go-ibax/packages/storage/sqldb/queryBuilder"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// The cross-ecosystem matrix: a contract of ecosystem 7, whose own permission rows of the shared
// tables are all open ("true") and whose rows of ecosystem 1 are all closed ("false"), writes each
// shared table in each way a write can name another ecosystem. Only the rule of the target can
// refuse: no write reaches a row of ecosystem 1, and the writes of the contract's own ecosystem
// are written. Each case runs twice, the second time by the shape the first one kept.
const (
	p0mEco    = int64(7)
	p0mVictim = int64(-9900001) // a row of ecosystem 1 of each table
	p0mOwn    = int64(-9900002) // a row of ecosystem 7 of each table
)

// p0mColumn is a column of a shared table
type p0mColumn struct {
	name, typ string
	required  bool // NOT NULL without a default
}

// p0mTable is a shared table, what its rows need and the column its updates set
type p0mTable struct {
	name    string
	columns []p0mColumn
	set     string
	setJSON bool // set is a jsonb column: no table has a text column only
}

// setValue is the value an insert or an update of the case gives to the column set, and its text
// as the database reads it
func (tbl p0mTable) setValue(tag string) (any, string) {
	if tbl.setJSON {
		return `{"p0m": "` + tag + `"}`, `{"p0m": "` + tag + `"}`
	}
	return tag, tag
}

// p0mOutcome is how a write ended: written, no-row (no row of the target matched),
// cross-ecosystem, permission, guard (an engine guard refused first), or other
type p0mOutcome struct {
	class, text string
}

func p0mClass(err error) p0mOutcome {
	switch {
	case err == nil:
		return p0mOutcome{class: "written"}
	case errors.Is(err, qb.ErrCrossEcosystem):
		return p0mOutcome{"cross-ecosystem", err.Error()}
	case errors.Is(err, errAccessDenied), errors.Is(err, errDeleteUndeclared),
		strings.Contains(err.Error(), "is not a custom table"):
		return p0mOutcome{"permission", err.Error()}
	case errors.Is(err, errEngineColumn), errors.Is(err, errBftTable),
		strings.Contains(err.Error(), "platform parameters access denied"):
		return p0mOutcome{"guard", err.Error()}
	case errors.Is(err, errDelNotExistRecord), errors.Is(err, errUpdNotExistRecord):
		return p0mOutcome{"no-row", err.Error()}
	}
	return p0mOutcome{"other", err.Error()}
}

// p0mValue is a value of a column of the type typ, its text as the contracts give it
func p0mValue(c p0mColumn, tag string) any {
	switch {
	case c.name == "block_id":
		return converter.Int64ToStr(b7hBlock)
	case strings.Contains(c.typ, "int"), c.typ == "numeric", c.typ == "double precision", c.typ == "real":
		return "1"
	case c.typ == "jsonb", c.typ == "json":
		return "{}"
	case c.typ == "bytea":
		return []byte{1}
	case c.typ == "boolean":
		return "false"
	case strings.HasPrefix(c.typ, "timestamp"):
		return "2020-01-01 00:00:00"
	case c.typ == "date":
		return "2020-01-01"
	case strings.HasPrefix(c.typ, "time"):
		return "01:00:00"
	}
	return tag
}

// p0mLoad reads the columns of the shared tables
func p0mLoad(t *testing.T) []p0mTable {
	tr, err := sqldb.StartTransaction()
	require.NoError(t, err)
	defer tr.Rollback()
	names := make([]string, 0, len(converter.FirstEcosystemTables))
	for name := range converter.FirstEcosystemTables {
		names = append(names, name)
	}
	sort.Strings(names)
	tables := make([]p0mTable, 0, len(names))
	for _, name := range names {
		rows, err := tr.GetAllTransaction(`SELECT column_name, data_type, is_nullable = 'NO' AND column_default IS NULL AS required
			FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? ORDER BY ordinal_position`, -1, "1_"+name)
		require.NoError(t, err)
		require.NotEmpty(t, rows, "table 1_%s", name)
		tbl := p0mTable{name: name}
		for _, r := range rows {
			c := p0mColumn{name: r["column_name"], typ: r["data_type"], required: r["required"] == "true"}
			tbl.columns = append(tbl.columns, c)
			if tbl.set == "" && c.name != "id" && c.name != "ecosystem" &&
				(c.typ == "character varying" || c.typ == "text") {
				tbl.set = c.name
			}
		}
		for _, c := range tbl.columns {
			if tbl.set == "" && c.typ == "jsonb" {
				tbl.set, tbl.setJSON = c.name, true
			}
		}
		require.NotEmpty(t, tbl.set, "table 1_%s has no text or jsonb column to update", name)
		tables = append(tables, tbl)
	}
	return tables
}

// required are the fields and the values an insert of a row of the table needs
func (tbl p0mTable) required(tag string) ([]string, []any) {
	var fields []string
	var values []any
	for _, c := range tbl.columns {
		if c.required && c.name != "id" && c.name != "ecosystem" {
			fields = append(fields, c.name)
			values = append(values, p0mValue(c, tag))
		}
	}
	return fields, values
}

// seedRow inserts with SQL the row id of the ecosystem eco
func (tbl p0mTable) seedRow(tr *sqldb.DbTransaction, id, eco int64, tag string) error {
	fields, values := tbl.required(tag)
	cols := []string{`"id"`, `"ecosystem"`}
	marks := []string{"?", "?"}
	args := []any{id, eco}
	for i, f := range fields {
		cols = append(cols, `"`+f+`"`)
		marks = append(marks, "?")
		args = append(args, values[i])
	}
	return tr.ExecSql(`INSERT INTO "1_`+tbl.name+`" (`+strings.Join(cols, ",")+`) VALUES (`+strings.Join(marks, ",")+`)`, args...)
}

// p0mSetup opens the rows of ecosystem 7 of all the shared tables, closes those of ecosystem 1,
// and seeds the rows p0mVictim of ecosystem 1 and p0mOwn of ecosystem 7 of tbl
func p0mSetup(tr *sqldb.DbTransaction, all []p0mTable, tbl p0mTable) error {
	names := make([]string, len(all))
	for i, t := range all {
		names[i] = "'" + t.name + "'"
	}
	in := strings.Join(names, ",")
	stmts := []string{
		`UPDATE "1_tables" SET permissions = '{"insert": "false", "update": "false", "delete": "false", "new_column": "false", "read": "true"}'
			WHERE ecosystem = 1 AND name IN (` + in + `)`,
		`DELETE FROM "1_tables" WHERE ecosystem = 7 AND name IN (` + in + `)`,
	}
	for _, t := range all {
		stmts = append(stmts, `INSERT INTO "1_tables" (id, name, permissions, columns, conditions, app_id, ecosystem)
			SELECT next_id('1_tables'), '`+t.name+`',
			'{"insert": "true", "update": "true", "delete": "true", "new_column": "true", "read": "true"}',
			(SELECT jsonb_object_agg(column_name, 'true') FROM information_schema.columns
				WHERE table_schema = current_schema() AND table_name = '1_`+t.name+`'), 'true', 1, 7`)
	}
	for _, s := range stmts {
		if err := tr.ExecSql(s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	if tbl.name == "tables" {
		// the rows of 1_tables are the permission rows above
		return nil
	}
	if err := tbl.seedRow(tr, p0mVictim, 1, "p0m-v1"); err != nil {
		return err
	}
	return tbl.seedRow(tr, p0mOwn, 7, "p0m-o7")
}

// rowsOf is the count and the digest of the rows of ecosystem eco of the table
func p0mRows(tr *sqldb.DbTransaction, table string, eco int64) (string, error) {
	return tr.Single(`SELECT count(*) || ':' || coalesce(md5(string_agg(t::text, ',' ORDER BY id)), '')
		FROM "1_`+table+`" t WHERE ecosystem = ?`, eco).String()
}

// p0mOwnRows is p0mOwn for a table, the id of a row of ecosystem 7 of 1_tables for 1_tables
func p0mOwnRow(tr *sqldb.DbTransaction, tbl p0mTable) (int64, error) {
	if tbl.name != "tables" {
		return p0mOwn, nil
	}
	return tr.Single(`SELECT id FROM "1_tables" WHERE ecosystem = 7 AND name = 'keys'`).Int64()
}

// p0mVictimRow is p0mVictim for a table, the row of the keys of ecosystem 1 for 1_tables
func p0mVictimRow(tr *sqldb.DbTransaction, tbl p0mTable) (int64, error) {
	if tbl.name != "tables" {
		return p0mVictim, nil
	}
	return tr.Single(`SELECT id FROM "1_tables" WHERE ecosystem = 1 AND name = 'keys'`).Int64()
}

// p0mCase is a write of a variant of the design (§5.2): want are the outcomes it may end with
type p0mCase struct {
	variant, op string
	want        []string
	// write runs the write by the functions of the contracts
	write func(sc *SmartContract, tbl p0mTable, own, victim int64) (int64, error)
	// check tells whether the write did what a written outcome means, for V7
	check func(tr *sqldb.DbTransaction, tbl p0mTable, own, ret int64) error
}

func p0mMap(fields []string, values []any, kv ...any) *types.Map {
	m := types.NewMap()
	for i, f := range fields {
		m.Set(f, values[i])
	}
	for i := 0; i+1 < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func p0mInsert(name string, eco any) func(*SmartContract, p0mTable, int64, int64) (int64, error) {
	return func(sc *SmartContract, tbl p0mTable, _, _ int64) (int64, error) {
		fields, values := tbl.required("p0m-ins")
		if !p0mHas(fields, tbl.set) {
			v, _ := tbl.setValue("p0m-ins")
			fields, values = append(fields, tbl.set), append(values, v)
		}
		var m *types.Map
		if eco != nil {
			m = p0mMap(fields, values, "ecosystem", eco)
		} else {
			m = p0mMap(fields, values)
		}
		_, ret, err := DBInsert(sc, fmt.Sprintf(name, tbl.name), m)
		return ret, err
	}
}

func p0mHas(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// p0mUpdate updates the row of the victim or the own row, by the where map where gives
func p0mUpdate(name string, ownRow bool, where func(id int64) *types.Map, set ...any) func(*SmartContract, p0mTable, int64, int64) (int64, error) {
	return func(sc *SmartContract, tbl p0mTable, own, victim int64) (int64, error) {
		id := victim
		if ownRow {
			id = own
		}
		values := types.NewMap()
		if len(set) == 0 {
			v, _ := tbl.setValue("p0m-upd")
			values.Set(tbl.set, v)
		}
		for i := 0; i+1 < len(set); i += 2 {
			values.Set(set[i].(string), set[i+1])
		}
		_, err := DBUpdateExt(sc, fmt.Sprintf(name, tbl.name), where(id), values)
		return 0, err
	}
}

func p0mWhere(kv ...any) func(id int64) *types.Map {
	return func(id int64) *types.Map {
		m := types.NewMap()
		m.Set("id", id)
		for i := 0; i+1 < len(kv); i += 2 {
			m.Set(kv[i].(string), kv[i+1])
		}
		return m
	}
}

func p0mDelete(name string, ownRow bool) func(*SmartContract, p0mTable, int64, int64) (int64, error) {
	return func(sc *SmartContract, tbl p0mTable, own, victim int64) (int64, error) {
		id := victim
		if ownRow {
			id = own
		}
		_, err := DBDelete(sc, fmt.Sprintf(name, tbl.name), id)
		return 0, err
	}
}

var (
	p0mRefused = []string{"cross-ecosystem", "permission", "guard"}
	p0mCross   = []string{"cross-ecosystem", "guard"}
)

func p0mCases() []p0mCase {
	opGt := types.NewMap()
	opGt.Set("$gt", 0)
	return []p0mCase{
		{variant: "V1", op: "insert", want: p0mRefused, write: p0mInsert("@7%s", int64(1))},
		{variant: "V1", op: "insert-text", want: p0mRefused, write: p0mInsert("@7%s", "1")},
		{variant: "V1", op: "update", want: p0mRefused, write: p0mUpdate("@7%s", false, p0mWhere("ecosystem", int64(1)))},
		{variant: "V2", op: "insert", want: p0mRefused, write: p0mInsert("@1%s", int64(1))},
		{variant: "V2", op: "update", want: p0mRefused, write: p0mUpdate("@1%s", false, p0mWhere("ecosystem", int64(1)))},
		{variant: "V3", op: "insert", want: p0mRefused, write: p0mInsert("%s", int64(1))},
		{variant: "V3", op: "update", want: p0mRefused, write: p0mUpdate("%s", false, p0mWhere("ecosystem", int64(1)))},
		{variant: "V4", op: "update-operator", want: p0mCross, write: p0mUpdate("@7%s", false, p0mWhere("ecosystem", opGt))},
		{variant: "V4", op: "update-list", want: p0mCross, write: p0mUpdate("@7%s", false, p0mWhere("ecosystem", []any{int64(1), int64(7)}))},
		{variant: "V4", op: "update-01", want: p0mCross, write: p0mUpdate("@7%s", false, p0mWhere("ecosystem", "01"))},
		{variant: "V4", op: "update-key", want: p0mCross, write: p0mUpdate("@7%s", false, p0mWhere("Ecosystem ", int64(1)))},
		{variant: "V5", op: "update-set", want: p0mCross, write: p0mUpdate("@7%s", true, p0mWhere(), "ecosystem", "1")},
		{variant: "V6", op: "update", want: []string{"no-row", "guard"}, write: p0mUpdate("@7%s", false, p0mWhere())},
		{variant: "V6", op: "delete", want: []string{"no-row", "guard"}, write: p0mDelete("@7%s", false)},
		{variant: "V7", op: "insert", want: []string{"written", "guard"}, write: p0mInsert("@7%s", nil),
			check: func(tr *sqldb.DbTransaction, tbl p0mTable, _, ret int64) error {
				eco, err := tr.Single(`SELECT ecosystem FROM "1_`+tbl.name+`" WHERE id = ?`, ret).Int64()
				if err != nil || eco != p0mEco {
					return fmt.Errorf("row %d is of ecosystem %d: %v", ret, eco, err)
				}
				return nil
			}},
		{variant: "V7", op: "update", want: []string{"written", "guard"}, write: p0mUpdate("@7%s", true, p0mWhere()),
			check: func(tr *sqldb.DbTransaction, tbl p0mTable, own, _ int64) error {
				v, err := tr.Single(`SELECT "`+tbl.set+`"::text FROM "1_`+tbl.name+`" WHERE id = ? AND ecosystem = 7`, own).String()
				if _, want := tbl.setValue("p0m-upd"); err != nil || v != want {
					return fmt.Errorf("row %d has %q: %v", own, v, err)
				}
				return nil
			}},
		// after V7 update kept its shape: the update of the row of ecosystem 1 takes the shape
		// (interfaceTables excepted, which the builder writes alone)
		{variant: "V6", op: "update-shaped", want: []string{"no-row", "guard"}, write: p0mUpdate("@7%s", false, p0mWhere())},
		{variant: "V7", op: "delete", want: []string{"written", "guard"}, write: p0mDelete("@7%s", true),
			check: func(tr *sqldb.DbTransaction, tbl p0mTable, own, _ int64) error {
				n, err := tr.Single(`SELECT count(*) FROM "1_`+tbl.name+`" WHERE id = ? AND ecosystem = 7`, own).Int64()
				if err != nil || n != 0 {
					return fmt.Errorf("row %d is still there (%d): %v", own, n, err)
				}
				return nil
			}},
	}
}

// p0mRun runs a case on a table in a transaction that is rolled back, and checks that the rows
// of ecosystem 1 of the table, and of 1_tables, did not change
func p0mRun(t *testing.T, all []p0mTable, tbl p0mTable, c p0mCase, pass int) p0mOutcome {
	tr, err := sqldb.StartTransaction()
	require.NoError(t, err)
	defer tr.Rollback()
	require.NoError(t, p0mSetup(tr, all, tbl), tbl.name)
	own, err := p0mOwnRow(tr, tbl)
	require.NoError(t, err)
	victim, err := p0mVictimRow(tr, tbl)
	require.NoError(t, err)
	before, err := p0mRows(tr, tbl.name, 1)
	require.NoError(t, err)
	tablesBefore, err := p0mRows(tr, "tables", 1)
	require.NoError(t, err)
	sc := b7hSC(tr, pass)
	sc.TxSmart = &types.SmartTransaction{Header: &types.Header{EcosystemID: p0mEco, KeyID: b7hBase}}
	sc.TxContract = &Contract{Name: "@7P0Matrix", StackCont: []any{"@7P0Matrix"}}
	ret, err := c.write(sc, tbl, own, victim)
	out := p0mClass(err)
	if out.class == "other" {
		return out
	}
	after, err := p0mRows(tr, tbl.name, 1)
	require.NoError(t, err, "%s %s %s", tbl.name, c.variant, c.op)
	require.Equal(t, before, after, "%s %s %s: rows of ecosystem 1 changed", tbl.name, c.variant, c.op)
	tablesAfter, err := p0mRows(tr, "tables", 1)
	require.NoError(t, err)
	require.Equal(t, tablesBefore, tablesAfter, "%s %s %s: rows of ecosystem 1 of 1_tables changed", tbl.name, c.variant, c.op)
	if out.class == "written" && c.check != nil {
		require.NoError(t, c.check(tr, tbl, own, ret), "%s %s %s", tbl.name, c.variant, c.op)
	}
	return out
}

// TestCrossEcoMatrix is C of the design: 19 shared tables × the variants V1–V7 × the builder and
// the shape path. Built with the tag b7check, the shape path makes each statement again by the
// builder and panics when they differ, and the test checks that the shapes were taken.
func TestCrossEcoMatrix(t *testing.T) {
	b7Open(t)
	all := p0mLoad(t)
	require.Len(t, all, 19)
	counts := map[string]int{}
	var lines []string
	for _, tbl := range all {
		for _, c := range p0mCases() {
			builds, hits := shapeBuilds.Load(), shapeHits.Load()
			first := p0mRun(t, all, tbl, c, 1)
			second := p0mRun(t, all, tbl, c, 2)
			kept, used := shapeBuilds.Load()-builds, shapeHits.Load()-hits
			name := fmt.Sprintf("%s %s %s", tbl.name, c.variant, c.op)
			require.Equal(t, first, second, "%s: the shape path ends as the builder path", name)
			require.Contains(t, c.want, first.class, "%s: %s", name, first.text)
			if shapeCheck && first.class == "written" && c.op != "delete" && kept > 0 {
				require.Positive(t, used, "%s: the second run takes the shape", name)
			}
			if shapeCheck && c.op == "update-shaped" && !interfaceTables[tbl.name] {
				require.EqualValues(t, 2, used, "%s: both runs take the shape", name)
			}
			counts[c.variant+" "+first.class]++
			lines = append(lines, fmt.Sprintf("P0M | %-18s | %-2s | %-15s | %-15s | shapes kept %d used %d | %s",
				tbl.name, c.variant, c.op, first.class, kept, used, first.text))
		}
	}
	for _, l := range lines {
		t.Log(l)
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("P0M-SUM | %s | %d", k, counts[k])
	}
}

// The writes of ecosystem 1 a contract of ecosystem 1 makes in a transaction of ecosystem 7, which
// the rows of ecosystem 1 grant it as the seed has them (the airdrop path of the design, §5.3), are
// written; the same writes of a contract of ecosystem 7, of the same name too, are refused.
func TestCrossEcoAirdrop(t *testing.T) {
	b7Open(t)
	const newKey = int64(-9900010)
	for _, c := range []struct {
		name  string
		stack []any
		write func(sc *SmartContract) error
		check string // a query of the count of the rows the write made, 1 when it is written
		want  string
	}{
		{"insert by @1NewUser", []any{"@7Caller", "@1NewUser"}, p0mKeyInsert(newKey),
			fmt.Sprintf(`SELECT count(*) FROM "1_keys" WHERE id = %d AND ecosystem = 1`, newKey), "written"},
		{"insert by @1MembershipRequest", []any{"@1MembershipRequest"}, p0mKeyInsert(newKey),
			fmt.Sprintf(`SELECT count(*) FROM "1_keys" WHERE id = %d AND ecosystem = 1`, newKey), "written"},
		{"amount by @1TokensTransfer", []any{"@7Caller", "@1TokensTransfer"}, p0mKeyAmount,
			fmt.Sprintf(`SELECT count(*) FROM "1_keys" WHERE id = %d AND ecosystem = 1 AND amount = 1000000000005`, b7hBase), "written"},
		{"insert by @7NewUser", []any{"@7NewUser"}, p0mKeyInsert(newKey), "", "permission"},
		{"insert by @7Caller", []any{"@7Caller"}, p0mKeyInsert(newKey), "", "permission"},
		{"amount by @7TokensTransfer", []any{"@7TokensTransfer"}, p0mKeyAmount, "", "permission"},
	} {
		var outs []p0mOutcome
		for pass := 1; pass <= 2; pass++ {
			tr, err := sqldb.StartTransaction()
			require.NoError(t, err)
			before, err := p0mRows(tr, "keys", 1)
			require.NoError(t, err)
			sc := b7hSC(tr, pass)
			sc.TxSmart = &types.SmartTransaction{Header: &types.Header{EcosystemID: p0mEco, KeyID: b7hBase}}
			sc.TxContract = &Contract{Name: c.stack[0].(string), StackCont: c.stack}
			out := p0mClass(c.write(sc))
			require.Equal(t, c.want, out.class, "%s: %s", c.name, out.text)
			if c.check != "" {
				n, err := tr.Single(c.check).Int64()
				require.NoError(t, err)
				require.EqualValues(t, 1, n, c.name)
			} else {
				after, err := p0mRows(tr, "keys", 1)
				require.NoError(t, err)
				require.Equal(t, before, after, c.name)
			}
			require.NoError(t, tr.Rollback())
			outs = append(outs, out)
		}
		require.Equal(t, outs[0], outs[1], "%s: the shape path ends as the builder path", c.name)
		t.Logf("P0A | %-30s | %s | %s", c.name, outs[0].class, outs[0].text)
	}
}

func p0mKeyInsert(id int64) func(sc *SmartContract) error {
	return func(sc *SmartContract) error {
		_, _, err := DBInsert(sc, "@1keys", p0mMap([]string{"id", "account", "pub", "ecosystem"},
			[]any{id, "P0M-0000-0000-0000-0010", []byte{1}, int64(1)}))
		return err
	}
}

func p0mKeyAmount(sc *SmartContract) error {
	where := types.NewMap()
	where.Set("ecosystem", int64(1))
	where.Set("id", b7hBase)
	_, err := DBUpdateExt(sc, "@1keys", where, p0mMap([]string{"+amount"}, []any{"5"}))
	return err
}
