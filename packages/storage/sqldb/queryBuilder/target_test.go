/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/
package queryBuilder

import (
	"errors"
	"testing"

	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/types"

	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

// sharedChecker tells the shared tables as the engine does
type sharedChecker struct{}

func (sharedChecker) IsKeyTable(name string) bool { return converter.FirstEcosystemTables[name] }

type targetCase struct {
	name   string
	table  string
	fields []string
	values []any
	where  map[string]any
	tx     int64
	want   int64 // the target ecosystem; 0 with refused
	table1 string
	refuse bool
}

var targetCases = []targetCase{
	// the default
	{name: "insert own", table: "7_contracts", fields: []string{"name"}, values: []any{"a"}, tx: 7, want: 7, table1: "1_contracts"},
	{name: "insert @1 from 7", table: "1_contracts", fields: []string{"name"}, values: []any{"a"}, tx: 7, want: 7, table1: "1_contracts"},
	{name: "insert @3 from 7", table: "3_pages", fields: []string{"name"}, values: []any{"a"}, tx: 7, want: 7, table1: "1_pages"},
	{name: "1_keys from 7", table: "1_keys", fields: []string{"amount"}, values: []any{"1"}, tx: 7, want: 1, table1: "1_keys"},
	{name: "7_keys from 7", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, tx: 7, want: 7, table1: "1_keys"},
	{name: "prefix from 1", table: "7_menu", fields: []string{"name"}, values: []any{"a"}, tx: 1, want: 7, table1: "1_menu"},
	{name: "prefix from 0", table: "5_menu", fields: []string{"name"}, values: []any{"a"}, tx: 0, want: 5, table1: "1_menu"},
	{name: "update default", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, where: map[string]any{"id": 5}, tx: 7, want: 7, table1: "1_keys"},
	{name: "delete default", table: "7_contracts", where: map[string]any{"id": 5}, tx: 7, want: 7, table1: "1_contracts"},
	// explicit and canonical
	{name: "insert ecosystem 1 (T-A)", table: "7_contracts", fields: []string{"name", "ecosystem"}, values: []any{"a", int64(1)}, tx: 7, want: 1, table1: "1_contracts"},
	{name: "insert ecosystem \"1\"", table: "7_contracts", fields: []string{"ecosystem", "name"}, values: []any{"1", "a"}, tx: 7, want: 1, table1: "1_contracts"},
	{name: "insert ECOSYSTEM 12", table: "7_contracts", fields: []string{"ECOSYSTEM"}, values: []any{"12"}, tx: 7, want: 12, table1: "1_contracts"},
	{name: "where ecosystem 1 (T-B)", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, where: map[string]any{"ecosystem": int64(1)}, tx: 7, want: 1, table1: "1_keys"},
	{name: "where ecosystem \"9\"", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, where: map[string]any{"id": 3, "ecosystem": "9"}, tx: 7, want: 9, table1: "1_keys"},
	// refused
	{name: "insert ecosystem 01", table: "7_contracts", fields: []string{"ecosystem"}, values: []any{"01"}, tx: 7, refuse: true},
	{name: "insert ecosystem space", table: "7_contracts", fields: []string{"ecosystem"}, values: []any{" 1"}, tx: 7, refuse: true},
	{name: "insert ecosystem 1.0", table: "7_contracts", fields: []string{"ecosystem"}, values: []any{"1.0"}, tx: 7, refuse: true},
	{name: "insert ecosystem float", table: "7_contracts", fields: []string{"ecosystem"}, values: []any{1.0}, tx: 7, refuse: true},
	{name: "insert ecosystem 0", table: "7_contracts", fields: []string{"ecosystem"}, values: []any{int64(0)}, tx: 7, refuse: true},
	{name: "insert ecosystem -1", table: "7_contracts", fields: []string{"ecosystem"}, values: []any{"-1"}, tx: 7, refuse: true},
	{name: "insert ecosystem twice", table: "7_contracts", fields: []string{"ecosystem", "ecosystem"}, values: []any{"7", "1"}, tx: 7, refuse: true},
	{name: "insert +ecosystem", table: "7_contracts", fields: []string{"+ecosystem"}, values: []any{"1"}, tx: 7, refuse: true},
	{name: "update SET ecosystem", table: "7_keys", fields: []string{"ecosystem"}, values: []any{"1"}, where: map[string]any{"id": 1}, tx: 7, refuse: true},
	{name: "update SET +ecosystem", table: "7_keys", fields: []string{"+ecosystem"}, values: []any{"1"}, where: map[string]any{"id": 1}, tx: 7, refuse: true},
	{name: "update SET timestamp ecosystem", table: "7_keys", fields: []string{"timestamp ecosystem"}, values: []any{"1"}, where: map[string]any{"id": 1}, tx: 7, refuse: true},
	{name: "update SET ecosystem->x", table: "7_keys", fields: []string{"ecosystem->x"}, values: []any{"1"}, where: map[string]any{"id": 1}, tx: 7, refuse: true},
	{name: "where operator", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, where: map[string]any{"ecosystem": types.LoadMap(map[string]any{"$gte": 1})}, tx: 7, refuse: true},
	{name: "where list", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, where: map[string]any{"ecosystem": []any{1, 7}}, tx: 7, refuse: true},
	{name: "where 01", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, where: map[string]any{"ecosystem": "01"}, tx: 7, refuse: true},
	{name: "where Ecosystem", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, where: map[string]any{"Ecosystem": 1}, tx: 7, refuse: true},
	{name: "where eco system", table: "7_keys", fields: []string{"amount"}, values: []any{"1"}, where: map[string]any{"eco system": 1}, tx: 7, refuse: true},
	{name: "prefix 07", table: "07_keys", fields: []string{"amount"}, values: []any{"1"}, tx: 7, refuse: true},
}

func (c targetCase) whereMap() *types.Map {
	if c.where == nil {
		return nil
	}
	return types.LoadMap(c.where)
}

func TestWriteTarget(t *testing.T) {
	for _, c := range targetCases {
		got, err := WriteTarget(sharedChecker{}, c.table, c.fields, c.values, c.whereMap(), c.tx)
		if c.refuse {
			require.ErrorIs(t, err, ErrCrossEcosystem, c.name)
			continue
		}
		require.NoError(t, err, c.name)
		require.True(t, got.Shared, c.name)
		require.Equal(t, c.want, got.Ecosystem, c.name)
		require.Equal(t, c.table1, got.Table, c.name)
	}
	// a table that is not shared is its own target, and ecosystem is an ordinary column there (W5)
	got, err := WriteTarget(sharedChecker{}, "7_mytable", []string{"ecosystem"}, []any{"01"},
		types.LoadMap(map[string]any{"ecosystem": types.LoadMap(map[string]any{"$gte": 1})}), 7)
	require.NoError(t, err)
	require.Equal(t, Target{Table: "7_mytable"}, got)
	require.Equal(t, "7_mytable", got.PermTable())
	got, err = WriteTarget(sharedChecker{}, "1_contracts", []string{"ecosystem"}, []any{"3"}, nil, 7)
	require.NoError(t, err)
	require.Equal(t, "3_contracts", got.PermTable())
}

// The builder and the shape walk decide the same target, refuse the same writes, and refuse a
// target that is not the ecosystem of the permission row evaluated
func TestWriteTargetBuilderShape(t *testing.T) {
	for _, c := range targetCases {
		if c.fields == nil {
			continue
		}
		for _, perm := range []int64{0, c.want, c.want + 1} {
			b := &SQLQueryBuilder{Entry: log.WithFields(log.Fields{}), Table: c.table,
				Fields: append([]string(nil), c.fields...), FieldValues: append([]any(nil), c.values...),
				Where: c.whereMap(), TxEcoID: c.tx, KeyTableChkr: sharedChecker{}, Target: perm}
			errB := b.Prepare()
			var w WriteWalk
			walked := w.Walk(sharedChecker{}, c.table, c.fields, c.values, c.whereMap(), c.tx, perm, c.where != nil)
			refused := c.refuse || perm != 0 && perm != c.want
			if refused {
				require.True(t, errors.Is(errB, ErrCrossEcosystem), "%s permission %d: %v", c.name, perm, errB)
				require.False(t, walked, "%s permission %d", c.name, perm)
				continue
			}
			require.NoError(t, errB, c.name)
			require.True(t, walked, c.name)
			require.Equal(t, b.Table, w.Table, c.name)
			require.Equal(t, b.GetEcosystem(), w.KeyEcosystem, c.name)
			require.Equal(t, converter.Int64ToStr(c.want), w.KeyEcosystem, c.name)
		}
	}
}

// The error of a value that is not an ecosystem is the same on every node: a map, a list or a
// pointer is told by its type, not by its text
func TestEcosystemErrorText(t *testing.T) {
	op := types.NewMap()
	op.Set("$gt", 0)
	for v, want := range map[any]string{
		"01": `ecosystem "01" is`, int64(-1): `ecosystem -1 is`, 0: `ecosystem 0 is`,
		op: `ecosystem of type *types.Map is`, 1.5: `ecosystem of type float64 is`,
	} {
		_, err := canonicalEcosystem(v)
		require.ErrorIs(t, err, ErrCrossEcosystem)
		require.Contains(t, err.Error(), want)
	}
	_, err := canonicalEcosystem([]any{int64(1)})
	require.Contains(t, err.Error(), `ecosystem of type []interface {} is`)
}
