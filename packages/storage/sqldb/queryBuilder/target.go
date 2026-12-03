/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/
package queryBuilder

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// ErrCrossEcosystem refuses a write whose target ecosystem is not the ecosystem whose permission
// row was evaluated, or whose target ecosystem is not given in the one accepted form
var ErrCrossEcosystem = errors.New(`cross-ecosystem write`)

// Target is the target of a write: the table written and, for a table of the first ecosystem
// (a shared table, whose rows are told apart by the column ecosystem), the ecosystem of the rows
type Target struct {
	// Table is the physical table, 1_<name> for a shared table
	Table string
	// Name is the name of a shared table without its prefix
	Name string
	// Shared tells that Table is a shared table
	Shared bool
	// Ecosystem is the ecosystem of the rows of a shared table the write reaches
	Ecosystem int64
	// Explicit tells that the inserted fields give Ecosystem
	Explicit bool
}

// String is the ecosystem of a shared table as the statements bind it
func (t Target) String() string {
	return strconv.FormatInt(t.Ecosystem, 10)
}

// PermTable is the table whose permission row the write is checked against: <ecosystem>_<name>
// for a shared table, the table itself otherwise
func (t Target) PermTable() string {
	if t.Shared {
		return t.String() + `_` + t.Name
	}
	return t.Table
}

// WriteTarget is the only code that decides the target ecosystem of a write: an insert when the
// where map is empty, an update or a delete otherwise. The table is named as a statement names
// it, <prefix>_<name>. A table that is not shared is its own target. For a shared table:
//
//   - the default is the prefix for 1_keys or when the transaction is of ecosystem 1 or none, the
//     ecosystem of the transaction otherwise;
//   - an insert may give the ecosystem by the field ecosystem, a canonical positive integer;
//   - an update or a delete may give it by the key ecosystem of the where map, a canonical
//     positive integer; an operator, a list or another form of the key is refused;
//   - an update never sets the column ecosystem.
func WriteTarget(chk KeyTableChecker, table string, fields []string, values []any, where *types.Map,
	txEcoID int64) (Target, error) {
	t := Target{Table: table}
	i := strings.IndexByte(table, '_')
	if i < 0 || !chk.IsKeyTable(table[i+1:]) {
		return t, nil
	}
	prefix, err := canonicalEcosystem(table[:i])
	if err != nil {
		return t, fmt.Errorf("%w: table %s", ErrCrossEcosystem, table)
	}
	t.Name, t.Shared = table[i+1:], true
	t.Table = `1_` + t.Name
	if txEcoID <= 1 || table == `1_keys` {
		t.Ecosystem = prefix
	} else {
		t.Ecosystem = txEcoID
	}
	update := !where.IsEmpty()
	for j, field := range fields {
		if fieldColumn(field) != `ecosystem` {
			continue
		}
		if update {
			return t, fmt.Errorf("%w: the column ecosystem is not updated", ErrCrossEcosystem)
		}
		if strings.ToLower(field) != `ecosystem` || j >= len(values) || t.Explicit {
			return t, fmt.Errorf("%w: field %q", ErrCrossEcosystem, field)
		}
		eco, err := canonicalEcosystem(values[j])
		if err != nil {
			return t, err
		}
		t.Ecosystem, t.Explicit = eco, true
	}
	if !update {
		return t, nil
	}
	for _, key := range where.Keys() {
		if whereColumn(key) != `ecosystem` {
			continue
		}
		if key != `ecosystem` {
			return t, fmt.Errorf("%w: where key %q", ErrCrossEcosystem, key)
		}
		v, _ := where.Get(key)
		eco, err := canonicalEcosystem(v)
		if err != nil {
			return t, err
		}
		t.Ecosystem = eco
	}
	return t, nil
}

// canonicalEcosystem is an ecosystem given as a positive integer or as its decimal digits without
// a sign, leading zeros or spaces
func canonicalEcosystem(v any) (int64, error) {
	var s string
	switch value := v.(type) {
	case int64:
		if value > 0 {
			return value, nil
		}
	case int:
		if value > 0 {
			return int64(value), nil
		}
	case string:
		s = value
	}
	if len(s) > 0 && s[0] >= '1' && s[0] <= '9' {
		if eco, err := strconv.ParseInt(s, 10, 64); err == nil && strconv.FormatInt(eco, 10) == s {
			return eco, nil
		}
	}
	return 0, fmt.Errorf("%w: ecosystem %s is not a canonical positive integer", ErrCrossEcosystem, ecosystemText(v))
}

// ecosystemText is a value given as an ecosystem as an error tells it: the same on every node, a
// string quoted, an integer as a number, any other value by its type alone (the text of a map or
// a pointer would differ from node to node)
func ecosystemText(v any) string {
	switch value := v.(type) {
	case string:
		return strconv.Quote(value)
	case int64:
		return strconv.FormatInt(value, 10)
	case int:
		return strconv.Itoa(value)
	}
	return fmt.Sprintf("of type %T", v)
}

// fieldColumn is the column a field of a statement writes: without the sign of an increment, the
// prefix of a timestamp, the key of a jsonb column and spaces, in lower case
func fieldColumn(field string) string {
	name := strings.TrimSpace(field)
	name = strings.TrimPrefix(strings.ToLower(name), prefTimestampSpace)
	name = strings.TrimLeft(strings.TrimSpace(name), `+-`)
	if i := strings.Index(name, `->`); i >= 0 {
		name = name[:i]
	}
	return strings.TrimSpace(name)
}

// whereColumn is the column a key of a where map names, as GetWhere reads it
func whereColumn(key string) string {
	name := converter.Sanitize(strings.ToLower(key), `->$`)
	if i := strings.Index(name, `->`); i >= 0 {
		name = name[:i]
	}
	return name
}
