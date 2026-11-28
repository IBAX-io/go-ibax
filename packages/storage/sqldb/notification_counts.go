/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package sqldb

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The counts of notification_counts are kept by the node, once a block: a block writes the rows
// of 1_notifications, and at its end the node reads the rows it wrote, rebuilds them as they were
// before the block from its rollback records, and adds to every count the change of the number of
// open notifications of its key. A rollback of the block reads the rows before and after it puts
// them back. 1_notifications has no trigger, so the state of a block holds its rows as those of
// any table.
//
// A key is a kind, the recipient and the account:
//
//	kind 1, the notifications of an account:          role "0", the account of the recipient
//	kind 2, of a role, which no account processes:   the role of the recipient, account ""
//	kind 2, of a role, which an account processes:   the role of the recipient, the account
//
// The table is of the state hash, so it holds exactly the counts the open notifications give: a
// key whose count comes to 0 is deleted. No contract reads it.

// RowRecord is a rollback record of a block as rollback_tx keeps it: the name of the table, the
// id of the row and the data
type RowRecord struct {
	Table, TableID, Data string
}

// sysRecordName is the table name of the rollback records of the system (smart.SysName)
const sysRecordName = "@system"

// noteColumns are the columns of 1_notifications the key of a row is of
var noteColumns = []string{"closed", "notification", "recipient", "date_start_processing", "processing_info"}

type noteID struct {
	eco, id int64
}

type noteKey struct {
	eco     int64
	kind    int16
	role    string
	account string
}

// noteRow is the text of the columns of a row of noteColumns, nil for NULL; a nil noteRow is no row
type noteRow map[string]*string

// noteChange is what a rollback record tells of a row: the columns an update set, with their
// values before it; that an insert added it; or the row a delete removed
type noteChange struct {
	id     noteID
	insert bool
	update noteRow
	delete noteRow
}

// isNotificationsTable tells whether the table of a rollback record is 1_notifications, as the
// rollback of a record reads it: the name after the prefix of the ecosystem
func isNotificationsTable(table string) bool {
	under := strings.IndexByte(table, '_')
	return under > 0 && table[under+1:] == "notifications"
}

// noteChanges reads the rollback records of the rows of 1_notifications, in their order
func noteChanges(records []RowRecord) ([]noteChange, error) {
	var changes []noteChange
	for _, r := range records {
		if r.Table == sysRecordName {
			c, ok, err := deletedNote(r.Data)
			if err != nil {
				return nil, err
			}
			if ok {
				changes = append(changes, c)
			}
			continue
		}
		if !isNotificationsTable(r.Table) {
			continue
		}
		if len(r.Data) == 0 {
			id, eco, ok := strings.Cut(r.TableID, ",")
			if !ok {
				return nil, fmt.Errorf("rollback of an insert into %s: id %q has no ecosystem", r.Table, r.TableID)
			}
			nid, err := parseNoteID(eco, id)
			if err != nil {
				return nil, err
			}
			changes = append(changes, noteChange{id: nid, insert: true})
			continue
		}
		var data map[string]string
		if err := json.Unmarshal([]byte(r.Data), &data); err != nil {
			return nil, fmt.Errorf("rollback of an update of %s: %w", r.Table, err)
		}
		row := make(noteRow, len(data))
		eco := ""
		for k, v := range data {
			k = strings.Trim(k, `"`)
			if k == "ecosystem" {
				eco = v
				continue
			}
			if !slices.Contains(noteColumns, k) {
				continue
			}
			if v == "NULL" {
				row[k] = nil
			} else {
				row[k] = &v
			}
		}
		nid, err := parseNoteID(eco, r.TableID)
		if err != nil {
			return nil, err
		}
		changes = append(changes, noteChange{id: nid, update: row})
	}
	return changes, nil
}

// deletedNote reads the rollback of the system of a deleted row, if it is of 1_notifications:
// the row, all its columns, as to_jsonb gives it
func deletedNote(data string) (noteChange, bool, error) {
	var sys struct {
		Type  string `json:"type"`
		Table string `json:"table"`
		Data  string `json:"data"`
	}
	if err := json.Unmarshal([]byte(data), &sys); err != nil {
		return noteChange{}, false, fmt.Errorf("rollback of the system: %w", err)
	}
	if sys.Type != "DeleteRow" || !isNotificationsTable(sys.Table) {
		return noteChange{}, false, nil
	}
	var cols map[string]json.RawMessage
	if err := json.Unmarshal([]byte(sys.Data), &cols); err != nil {
		return noteChange{}, false, fmt.Errorf("rollback of a deleted row of %s: %w", sys.Table, err)
	}
	row := make(noteRow, len(noteColumns))
	for _, k := range noteColumns {
		row[k] = jsonValueText(cols[k])
	}
	eco, id := jsonValueText(cols["ecosystem"]), jsonValueText(cols["id"])
	if eco == nil || id == nil {
		return noteChange{}, false, fmt.Errorf("rollback of a deleted row of %s: no id or ecosystem", sys.Table)
	}
	nid, err := parseNoteID(*eco, *id)
	if err != nil {
		return noteChange{}, false, err
	}
	return noteChange{id: nid, delete: row}, true, nil
}

func parseNoteID(eco, id string) (noteID, error) {
	e, err := strconv.ParseInt(eco, 10, 64)
	if err != nil {
		return noteID{}, fmt.Errorf("notification ecosystem %q: %w", eco, err)
	}
	i, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return noteID{}, fmt.Errorf("notification id %q: %w", id, err)
	}
	return noteID{eco: e, id: i}, nil
}

// jsonValueText is the text PostgreSQL gives of a json value as ->> does: nil for none and for
// null, a string unquoted, any other value its text
func jsonValueText(v json.RawMessage) *string {
	v = bytes.TrimSpace(v)
	if len(v) == 0 || string(v) == "null" {
		return nil
	}
	var s string
	if v[0] == '"' {
		if err := json.Unmarshal(v, &s); err != nil {
			return nil
		}
	} else {
		s = string(v)
	}
	return &s
}

// jsonField is col->>'field' of the text of a jsonb column
func jsonField(col *string, field string) *string {
	if col == nil {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*col), &obj); err != nil {
		// an array or a scalar: ->> of a key of it is NULL
		return nil
	}
	return jsonValueText(obj[field])
}

// key is the key of the count the row is of, if it is open
func (r noteRow) key(eco int64) (noteKey, bool) {
	if r == nil {
		return noteKey{}, false
	}
	if c := r["closed"]; c != nil && *c != "0" {
		return noteKey{}, false
	}
	k := noteKey{eco: eco}
	var role, account *string
	typ := jsonField(r["notification"], "type")
	switch {
	case typ != nil && *typ == "1":
		zero := "0"
		k.kind, role, account = 1, &zero, jsonField(r["recipient"], "account")
	case typ != nil && *typ == "2":
		k.kind, role = 2, jsonField(r["recipient"], "role_id")
		if d := r["date_start_processing"]; d != nil && *d == "0" {
			none := ""
			account = &none
		} else {
			account = jsonField(r["processing_info"], "account")
		}
	default:
		return noteKey{}, false
	}
	if role == nil || account == nil {
		return noteKey{}, false
	}
	k.role, k.account = *role, *account
	return k, true
}

// readNotes reads the rows of the ids that are in 1_notifications
func readNotes(dbTx *DbTransaction, ids []noteID) (map[noteID]noteRow, error) {
	rows := make(map[noteID]noteRow, len(ids))
	if len(ids) == 0 {
		return rows, nil
	}
	var ecos, nums strings.Builder
	ecos.WriteByte('{')
	nums.WriteByte('{')
	for i, id := range ids {
		if i > 0 {
			ecos.WriteByte(',')
			nums.WriteByte(',')
		}
		ecos.WriteString(strconv.FormatInt(id.eco, 10))
		nums.WriteString(strconv.FormatInt(id.id, 10))
	}
	ecos.WriteByte('}')
	nums.WriteByte('}')
	list, err := dbTx.GetAllTransaction(`SELECT n.ecosystem, n.id, n.closed, n.notification, n.recipient,
		n.date_start_processing, n.processing_info FROM "1_notifications" n
		JOIN unnest(?::bigint[], ?::bigint[]) AS u(ecosystem, id) ON n.ecosystem = u.ecosystem AND n.id = u.id`,
		-1, ecos.String(), nums.String())
	if err != nil {
		return nil, err
	}
	for _, r := range list {
		nid, err := parseNoteID(r["ecosystem"], r["id"])
		if err != nil {
			return nil, err
		}
		row := make(noteRow, len(noteColumns))
		for _, k := range noteColumns {
			if v := r[k]; v != "NULL" {
				row[k] = &v
			} else {
				row[k] = nil
			}
		}
		rows[nid] = row
	}
	return rows, nil
}

func changedIDs(changes []noteChange) []noteID {
	ids := make([]noteID, 0, len(changes))
	for _, c := range changes {
		ids = append(ids, c.id)
	}
	slices.SortFunc(ids, func(a, b noteID) int {
		if a.eco != b.eco {
			return compareInt64(a.eco, b.eco)
		}
		return compareInt64(a.id, b.id)
	})
	return slices.Compact(ids)
}

func compareInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// CountBlockNotifications adds to notification_counts what the rows of 1_notifications the block
// wrote change, at the end of the block when its rows are in the tables: records are the rollback
// records of the block in the order it wrote them.
func CountBlockNotifications(dbTx *DbTransaction, records []RowRecord) error {
	changes, err := noteChanges(records)
	if err != nil || len(changes) == 0 {
		return err
	}
	ids := changedIDs(changes)
	after, err := readNotes(dbTx, ids)
	if err != nil {
		return err
	}
	before := make(map[noteID]noteRow, len(after))
	for id, row := range after {
		before[id] = row
	}
	// the records undone from the last give the rows before the block
	for i := len(changes) - 1; i >= 0; i-- {
		c := changes[i]
		switch {
		case c.insert:
			delete(before, c.id)
		case c.delete != nil:
			before[c.id] = c.delete
		default:
			row, ok := before[c.id]
			if !ok {
				return fmt.Errorf("notification %d of ecosystem %d: an update of a row that is not there", c.id.id, c.id.eco)
			}
			prev := make(noteRow, len(row))
			for k, v := range row {
				prev[k] = v
			}
			for k, v := range c.update {
				prev[k] = v
			}
			before[c.id] = prev
		}
	}
	return addNoteCounts(dbTx, ids, before, after)
}

// NotificationRows are the rows of 1_notifications a block wrote, as they are before its
// rollback
type NotificationRows struct {
	ids  []noteID
	rows map[noteID]noteRow
}

// ReadBlockNotifications reads the rows of 1_notifications the rollback records of a block are of,
// before the block is rolled back
func ReadBlockNotifications(dbTx *DbTransaction, records []RowRecord) (*NotificationRows, error) {
	changes, err := noteChanges(records)
	if err != nil {
		return nil, err
	}
	n := &NotificationRows{ids: changedIDs(changes)}
	if n.rows, err = readNotes(dbTx, n.ids); err != nil {
		return nil, err
	}
	return n, nil
}

// CountRollback adds to notification_counts what the rollback of the block changed of the rows,
// once the block is rolled back
func (n *NotificationRows) CountRollback(dbTx *DbTransaction) error {
	if len(n.ids) == 0 {
		return nil
	}
	after, err := readNotes(dbTx, n.ids)
	if err != nil {
		return err
	}
	return addNoteCounts(dbTx, n.ids, n.rows, after)
}

type noteDelta struct {
	Ecosystem int64  `json:"ecosystem"`
	Kind      int16  `json:"kind"`
	RoleID    string `json:"role_id"`
	Account   string `json:"account"`
	Delta     int64  `json:"delta"`
}

// addNoteCounts adds to the counts the change of the open rows of the ids from before to after,
// in one statement, and deletes the keys whose count comes to 0
func addNoteCounts(dbTx *DbTransaction, ids []noteID, before, after map[noteID]noteRow) error {
	deltas := make(map[noteKey]int64)
	for _, id := range ids {
		if k, ok := before[id].key(id.eco); ok {
			deltas[k]--
		}
		if k, ok := after[id].key(id.eco); ok {
			deltas[k]++
		}
	}
	list := make([]noteDelta, 0, len(deltas))
	for k, d := range deltas {
		if d != 0 {
			list = append(list, noteDelta{Ecosystem: k.eco, Kind: k.kind, RoleID: k.role, Account: k.account, Delta: d})
		}
	}
	if len(list) == 0 {
		return nil
	}
	slices.SortFunc(list, func(a, b noteDelta) int {
		if c := compareInt64(a.Ecosystem, b.Ecosystem); c != 0 {
			return c
		}
		if c := compareInt64(int64(a.Kind), int64(b.Kind)); c != 0 {
			return c
		}
		if c := strings.Compare(a.RoleID, b.RoleID); c != 0 {
			return c
		}
		return strings.Compare(a.Account, b.Account)
	})
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	counts, err := dbTx.GetAllTransaction(`INSERT INTO "notification_counts" AS c ("ecosystem", "kind", "role_id", "account", "count")
		SELECT d.ecosystem, d.kind, d.role_id, d.account, d.delta
		FROM jsonb_to_recordset(?::jsonb) AS d(ecosystem bigint, kind smallint, role_id text, account text, delta bigint)
		ON CONFLICT ("ecosystem", "kind", "role_id", "account") DO UPDATE SET "count" = c."count" + EXCLUDED."count"
		RETURNING c."count"`, -1, string(data))
	if err != nil {
		return fmt.Errorf("notification_counts: %w", err)
	}
	zero := false
	for _, c := range counts {
		n, err := strconv.ParseInt(c["count"], 10, 64)
		if err != nil {
			return fmt.Errorf("notification_counts: count %q: %w", c["count"], err)
		}
		if n < 0 {
			return fmt.Errorf("notification_counts: a count below 0, the counts are not those of the notifications")
		}
		zero = zero || n == 0
	}
	if !zero {
		return nil
	}
	err = dbTx.ExecSql(`DELETE FROM "notification_counts" c
		USING jsonb_to_recordset(?::jsonb) AS d(ecosystem bigint, kind smallint, role_id text, account text)
		WHERE c."ecosystem" = d.ecosystem AND c."kind" = d.kind AND c."role_id" = d.role_id AND c."account" = d.account
			AND c."count" = 0`, string(data))
	if err != nil {
		return fmt.Errorf("notification_counts: %w", err)
	}
	return nil
}
