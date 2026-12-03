/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package sqldb

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestParseCheck: the check constraints the state evaluates, as pg_get_constraintdef outputs them,
// and those it leaves to PostgreSQL
func TestParseCheck(t *testing.T) {
	m := &tableMeta{byName: map[string]*colMeta{
		"amount":    {name: "amount", typ: colType{kind: kNumeric}},
		"suspended": {name: "suspended", typ: colType{kind: kInt}},
		"category":  {name: "category", typ: colType{kind: kInt}},
		"name":      {name: "name", typ: colType{kind: kText}},
	}}
	for _, c := range []struct {
		def  string
		ok   bool
		pass []string
		fail []string
		col  string
	}{
		{`CHECK ((amount >= (0)::numeric))`, true, []string{"0", "1.5", "100"}, []string{"-1", "-0.01", "x"}, "amount"},
		{`CHECK ((amount > (0)::numeric))`, true, []string{"0.01", "7"}, []string{"0", "-3"}, "amount"},
		{`CHECK ((suspended = ANY (ARRAY[(0)::bigint, (1)::bigint])))`, true, []string{"0", "1"}, []string{"2", "-1", "01", "1.0", ""}, "suspended"},
		{`CHECK ((suspended = ANY (ARRAY[0, 1])))`, true, []string{"0", "1"}, []string{"2"}, "suspended"},
		{`CHECK (((category >= 0) AND (category <= 62)))`, true, []string{"0", "31", "62"}, []string{"-1", "63", "100"}, "category"},
		{`CHECK (((category > 0) AND (category < 62)))`, true, []string{"1", "61"}, []string{"0", "62"}, "category"},
		{`CHECK (((category >= 0) OR (category <= 62)))`, false, nil, nil, ""},
		{`CHECK (((category >= 0) AND (name <> ''::text)))`, false, nil, nil, ""},
		{`CHECK ((name = ANY (ARRAY['a'::text, 'b'::text])))`, false, nil, nil, ""},
		{`CHECK ((amount = ANY (ARRAY[(0)::numeric])))`, false, nil, nil, ""},
		{`CHECK (((input_tx_hash IS NULL) = (spent_block = 0)))`, false, nil, nil, ""},
		{`CHECK ((amount >= (0)::numeric)) NOT VALID`, false, nil, nil, ""},
	} {
		ks, ok := m.parseCheck(c.def)
		require.Equal(t, c.ok, ok, c.def)
		if !ok {
			continue
		}
		hold := func(v string) bool {
			for i := range ks {
				require.Equal(t, c.col, ks[i].col, c.def)
				if !ks[i].holds(v) {
					return false
				}
			}
			return true
		}
		for _, v := range c.pass {
			require.True(t, hold(v), "%s holds %s", c.def, v)
		}
		for _, v := range c.fail {
			require.False(t, hold(v), "%s does not hold %s", c.def, v)
		}
	}
}
