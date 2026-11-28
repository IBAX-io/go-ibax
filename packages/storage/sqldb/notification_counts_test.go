/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package sqldb

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/IBAX-io/go-ibax/packages/migration"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	countAccountA = "0000-0000-0000-0000-0001"
	countAccountB = "0000-0000-0000-0000-0002"
	countAccountC = "0000-0000-0000-0000-0003"
)

// recountNotifications counts the open notifications of the accounts row by row, as the counts
// of notification_counts must give them: for the account, and for every role it takes part in,
// in the ecosystem, those to the role that no account or the account processes
func recountNotifications(t *testing.T, tx *gorm.DB, ecosystem int64, accounts []string) []string {
	var rows []NotificationsCount
	require.NoError(t, tx.Raw(`SELECT k.id AS recipient_id, k.account, '0' AS role_id,
			(SELECT count(*) FROM "1_notifications" n WHERE n.ecosystem = k.ecosystem AND n.closed = 0
				AND n.notification->>'type' = '1' AND n.recipient->>'account' = k.account) AS count
		FROM "1_keys" k WHERE k.ecosystem = ? AND k.account IN (?)
		UNION ALL
		SELECT k.id, k.account, r.role_id,
			(SELECT count(*) FROM "1_notifications" n WHERE n.ecosystem = k.ecosystem AND n.closed = 0
				AND n.notification->>'type' = '2' AND n.recipient->>'role_id' = r.role_id
				AND (n.date_start_processing = 0 OR n.processing_info->>'account' = k.account))
		FROM "1_keys" k
		JOIN (SELECT DISTINCT member->>'account' AS account, role->>'id' AS role_id FROM "1_roles_participants"
			WHERE ecosystem = ? AND deleted = 0) r ON r.account = k.account
		WHERE k.ecosystem = ? AND k.account IN (?)`,
		ecosystem, accounts, ecosystem, ecosystem, accounts).Scan(&rows).Error)
	return countLines(rows)
}

func countLines(rows []NotificationsCount) []string {
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, fmt.Sprintf("%d %s role %d: %d", r.RecipientID, r.Account, r.RoleID, r.Count))
	}
	sort.Strings(lines)
	return lines
}

// rowKeysSQL are the keys of the open notifications and their counts as the rows give them, in
// SQL: a closed row has none, nor a row of another type or without a recipient or an account
const rowKeysSQL = `SELECT ecosystem, kind, role_id, account, count(*) AS count FROM (
	SELECT n.ecosystem,
		CASE n.notification->>'type' WHEN '1' THEN 1 WHEN '2' THEN 2 END AS kind,
		CASE n.notification->>'type' WHEN '1' THEN '0' WHEN '2' THEN n.recipient->>'role_id' END AS role_id,
		CASE n.notification->>'type' WHEN '1' THEN n.recipient->>'account'
			WHEN '2' THEN CASE WHEN n.date_start_processing = 0 THEN '' ELSE n.processing_info->>'account' END END AS account
	FROM "1_notifications" n WHERE NOT coalesce(n.closed <> 0, false)) k
WHERE kind IS NOT NULL AND role_id IS NOT NULL AND account IS NOT NULL GROUP BY 1, 2, 3, 4`

// noteBlock writes rows of 1_notifications as the contracts of a block do, and keeps the rollback
// records the contracts give: of an insert the id and the ecosystem, of an update the values of
// the columns it sets before it, with the ecosystem, and of a delete the whole row
type noteBlock struct {
	t       *testing.T
	tx      *gorm.DB
	records []RowRecord
}

func (b *noteBlock) exec(q string, args ...any) {
	require.NoError(b.t, b.tx.Exec(q, args...).Error, q)
}

func (b *noteBlock) insert(eco, id int64, recipient, notification, processing string, started, closed int64) {
	b.exec(`INSERT INTO "1_notifications" (id, ecosystem, recipient, notification, processing_info, date_start_processing, closed)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id, eco, recipient, notification, processing, started, closed)
	b.records = append(b.records, RowRecord{Table: "1_notifications", TableID: fmt.Sprintf("%d,%d", id, eco)})
}

// update sets the columns; a value of nil is NULL
func (b *noteBlock) update(eco, id int64, set map[string]any) {
	cols := make([]string, 0, len(set))
	for c := range set {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	sel := make([]string, 0, len(cols)+1)
	for _, c := range append([]string{"ecosystem"}, cols...) {
		sel = append(sel, fmt.Sprintf(`coalesce(%q::text, 'NULL') AS %q`, c, c))
	}
	old := map[string]any{}
	require.NoError(b.t, b.tx.Raw(`SELECT `+strings.Join(sel, ", ")+` FROM "1_notifications" WHERE ecosystem = ? AND id = ?`,
		eco, id).Scan(&old).Error)
	require.NotEmpty(b.t, old, "no row %d of ecosystem %d", id, eco)
	data := map[string]string{}
	for k, v := range old {
		data[k] = fmt.Sprint(v)
	}
	assign := make([]string, 0, len(cols))
	args := make([]any, 0, len(cols)+2)
	for _, c := range cols {
		assign = append(assign, fmt.Sprintf(`%q = ?`, c))
		args = append(args, set[c])
	}
	b.exec(`UPDATE "1_notifications" SET `+strings.Join(assign, ", ")+` WHERE ecosystem = ? AND id = ?`, append(args, eco, id)...)
	out, err := json.Marshal(data)
	require.NoError(b.t, err)
	b.records = append(b.records, RowRecord{Table: "1_notifications", TableID: strconv.FormatInt(id, 10), Data: string(out)})
}

func (b *noteBlock) delete(eco, id int64) {
	var row string
	require.NoError(b.t, b.tx.Raw(`SELECT to_jsonb(t)::text FROM "1_notifications" t WHERE ecosystem = ? AND id = ?`, eco, id).
		Scan(&row).Error)
	b.exec(`DELETE FROM "1_notifications" WHERE ecosystem = ? AND id = ?`, eco, id)
	out, err := json.Marshal(map[string]any{"type": "DeleteRow", "table": "1_notifications", "data": row})
	require.NoError(b.t, err)
	b.records = append(b.records, RowRecord{Table: sysRecordName, TableID: strconv.FormatInt(eco, 10), Data: string(out)})
}

// other writes a row of another table, whose record the counting passes over
func (b *noteBlock) other() {
	b.records = append(b.records, RowRecord{Table: "1_notifications_x", TableID: "1,1"},
		RowRecord{Table: "1_keys", TableID: "5", Data: `{"amount": "1", "ecosystem": "1"}`},
		RowRecord{Table: sysRecordName, TableID: "1", Data: `{"type": "NewColumn", "table": "1_x"}`})
}

// undo puts the rows back as the rollback of the block does, from the last record
func (b *noteBlock) undo() {
	for i := len(b.records) - 1; i >= 0; i-- {
		r := b.records[i]
		switch {
		case r.Table == sysRecordName:
			var sys map[string]string
			require.NoError(b.t, json.Unmarshal([]byte(r.Data), &sys))
			if sys["type"] == "DeleteRow" {
				b.exec(`INSERT INTO "1_notifications" SELECT * FROM jsonb_populate_record(NULL::"1_notifications", ?::jsonb)`, sys["data"])
			}
		case r.Table != "1_notifications":
		case r.Data == "":
			id, eco, _ := strings.Cut(r.TableID, ",")
			b.exec(`DELETE FROM "1_notifications" WHERE ecosystem = ? AND id = ?`, eco, id)
		default:
			var data map[string]string
			require.NoError(b.t, json.Unmarshal([]byte(r.Data), &data))
			eco := data["ecosystem"]
			delete(data, "ecosystem")
			assign := make([]string, 0, len(data))
			args := make([]any, 0, len(data)+2)
			for c, v := range data {
				if v == "NULL" {
					assign = append(assign, fmt.Sprintf(`%q = NULL`, c))
					continue
				}
				assign = append(assign, fmt.Sprintf(`%q = ?`, c))
				args = append(args, v)
			}
			b.exec(`UPDATE "1_notifications" SET `+strings.Join(assign, ", ")+` WHERE ecosystem = ? AND id = ?`,
				append(args, eco, r.TableID)...)
		}
	}
}

// TestNotificationCounts runs on the database of a node, named by IBAX_TEST_DSN, in the transaction
// testDB rolls back: it creates notification_counts as the migrations of a new chain do, writes
// blocks of changes of 1_notifications with the rollback records the contracts give, counts each
// block at its end and rolls back the last, and checks each time that GetNotificationsCount gives
// the counts of the rows themselves, and that notification_counts holds exactly the keys of the
// open notifications at their counts, as the state hash needs
func TestNotificationCounts(t *testing.T) {
	tx := testDB(t)
	dbTx := NewDbTransaction(tx)
	require.NoError(t, tx.Exec(migration.NotificationCountsSQL).Error)
	var triggers int64
	require.NoError(t, tx.Raw(`SELECT count(*) FROM pg_trigger WHERE tgrelid = '"1_notifications"'::regclass AND NOT tgisinternal`).
		Scan(&triggers).Error)
	require.Zero(t, triggers, "1_notifications has a trigger: the state of a block cannot hold its rows")
	for _, q := range []string{`DELETE FROM "1_notifications"`, `DELETE FROM "1_roles_participants"`} {
		require.NoError(t, tx.Exec(q).Error)
	}
	for i, account := range []string{countAccountA, countAccountB, countAccountC} {
		require.NoError(t, tx.Exec(`INSERT INTO "1_keys" (id, ecosystem, account) VALUES (?, 1, ?), (?, 2, ?)`,
			-1-i, account, -1-i, account).Error)
	}
	member := func(id int64, ecosystem int64, role int64, account string, deleted int64) {
		require.NoError(t, tx.Exec(`INSERT INTO "1_roles_participants" (id, ecosystem, role, member, deleted) VALUES (?, ?, ?, ?, ?)`,
			id, ecosystem, fmt.Sprintf(`{"id": "%d", "name": "r%d"}`, role, role), fmt.Sprintf(`{"account": "%s"}`, account), deleted).Error)
	}
	member(1, 1, 7, countAccountA, 0)
	member(2, 1, 7, countAccountB, 0)
	member(3, 1, 7, countAccountB, 0) // twice in the role: counted once
	member(4, 1, 8, countAccountA, 1) // left the role
	member(5, 2, 9, countAccountA, 0) // a role of another ecosystem
	member(6, 1, 9, countAccountC, 0)

	toAccount := func(a string) string { return fmt.Sprintf(`{"account": "%s"}`, a) }
	toRole := func(r int64) string { return fmt.Sprintf(`{"role_id": "%d"}`, r) }
	kind := func(k int) string { return fmt.Sprintf(`{"type": %d, "header": "h"}`, k) }
	accounts := []string{countAccountA, countAccountB, countAccountC}

	check := func(step string, want []string) {
		got, err := GetNotificationsCount(1, accounts)
		require.NoError(t, err, step)
		require.Equal(t, want, countLines(got), step)
		require.Equal(t, want, recountNotifications(t, tx, 1, accounts), step+": the rows themselves")
		var stale int64
		require.NoError(t, tx.Raw(`SELECT count(*) FROM (
				SELECT ecosystem, kind, role_id, account, count FROM notification_counts
				EXCEPT ALL `+rowKeysSQL+`) d`).Scan(&stale).Error, step)
		require.Zero(t, stale, step+": notification_counts has a count the rows do not give")
		require.NoError(t, tx.Raw(`SELECT count(*) FROM (`+rowKeysSQL+`
				EXCEPT ALL
				SELECT ecosystem, kind, role_id, account, count FROM notification_counts) d`).Scan(&stale).Error, step)
		require.Zero(t, stale, step+": the rows give a count notification_counts has not")
	}
	end := func(b *noteBlock) {
		require.NoError(t, CountBlockNotifications(dbTx, b.records))
	}
	rollback := func(b *noteBlock) {
		notes, err := ReadBlockNotifications(dbTx, b.records)
		require.NoError(t, err)
		b.undo()
		require.NoError(t, notes.CountRollback(dbTx))
	}

	b1 := &noteBlock{t: t, tx: tx}
	b1.insert(1, 1, toAccount(countAccountA), kind(1), "{}", 0, 0)
	b1.insert(1, 2, toAccount(countAccountA), kind(1), "{}", 0, 0)
	b1.insert(1, 3, toAccount(countAccountA), kind(1), "{}", 0, 1) // closed
	b1.insert(2, 4, toAccount(countAccountA), kind(1), "{}", 0, 0) // another ecosystem
	b1.insert(1, 5, toRole(7), kind(2), "{}", 0, 0)                // nobody processes it
	b1.insert(1, 6, toRole(7), kind(2), toAccount(countAccountA), 10, 0)
	b1.insert(1, 7, toRole(7), kind(2), toAccount(countAccountB), 10, 0)
	b1.insert(1, 8, toRole(7), kind(2), "{}", 0, 1)                 // closed
	b1.insert(1, 9, toRole(8), kind(2), "{}", 0, 0)                 // a role A left
	b1.insert(1, 10, toRole(9), kind(2), "{}", 0, 0)                // C's role
	b1.insert(1, 11, toAccount(countAccountA), kind(3), "{}", 0, 0) // no such type
	b1.insert(1, 12, `{"member_id": "1"}`, kind(1), "{}", 0, 0)     // no account
	b1.insert(1, 13, `{}`, kind(2), "{}", 0, 0)                     // no role
	b1.insert(1, 14, `{"role_id": 9}`, kind(2), "{}", 0, 0)         // a role of a number
	b1.insert(1, 15, toRole(7), kind(2), "null", 5, 0)              // started, by no account
	b1.insert(1, 16, toAccount(countAccountB), kind(1), "{}", 0, 0) // deleted in its block
	b1.insert(1, 17, toAccount(countAccountC), `"1"`, "{}", 0, 0)   // no object
	b1.update(1, 16, map[string]any{"closed": 0, "page_name": "p"}) // no key changes
	b1.delete(1, 16)
	b1.other()
	end(b1)
	block1 := []string{
		"-1 0000-0000-0000-0000-0001 role 0: 2",
		"-1 0000-0000-0000-0000-0001 role 7: 2",
		"-2 0000-0000-0000-0000-0002 role 0: 0",
		"-2 0000-0000-0000-0000-0002 role 7: 2",
		"-3 0000-0000-0000-0000-0003 role 0: 0",
		"-3 0000-0000-0000-0000-0003 role 9: 2",
	}
	check("inserted", block1)

	b2 := &noteBlock{t: t, tx: tx}
	b2.update(1, 5, map[string]any{"closed": 1, "date_closed": 20})
	b2.update(1, 7, map[string]any{"processing_info": toAccount(countAccountA)})
	b2.update(1, 7, map[string]any{"processing_info": toAccount(countAccountC)})
	b2.update(1, 7, map[string]any{"processing_info": toAccount(countAccountA)}) // handed to A at last
	b2.update(1, 2, map[string]any{"page_name": "q"})                            // no key changes
	b2.delete(1, 1)
	b2.update(1, 15, map[string]any{"processing_info": nil}) // NULL
	b2.other()
	end(b2)
	block2 := []string{
		"-1 0000-0000-0000-0000-0001 role 0: 1",
		"-1 0000-0000-0000-0000-0001 role 7: 2",
		"-2 0000-0000-0000-0000-0002 role 0: 0",
		"-2 0000-0000-0000-0000-0002 role 7: 0",
		"-3 0000-0000-0000-0000-0003 role 0: 0",
		"-3 0000-0000-0000-0000-0003 role 9: 2",
	}
	check("closed, handed to A, deleted", block2)

	// a closed notification opened again, one to the role started by nobody, a deleted one put
	// back with another id, and one of C's role closed and deleted
	b3 := &noteBlock{t: t, tx: tx}
	b3.update(1, 5, map[string]any{"closed": 0})
	b3.update(1, 7, map[string]any{"date_start_processing": 0})
	b3.insert(1, 18, toAccount(countAccountA), kind(1), "{}", 0, 0)
	b3.update(1, 10, map[string]any{"closed": 1})
	b3.delete(1, 10)
	b3.update(1, 14, map[string]any{"notification": kind(1), "recipient": toAccount(countAccountC)})
	end(b3)
	check("reopened, unstarted, inserted, moved to an account", []string{
		"-1 0000-0000-0000-0000-0001 role 0: 2",
		"-1 0000-0000-0000-0000-0001 role 7: 3",
		"-2 0000-0000-0000-0000-0002 role 0: 0",
		"-2 0000-0000-0000-0000-0002 role 7: 2",
		"-3 0000-0000-0000-0000-0003 role 0: 1",
		"-3 0000-0000-0000-0000-0003 role 9: 0",
	})

	rollback(b3)
	check("block 3 rolled back", block2)
	rollback(b2)
	check("block 2 rolled back", block1)
	end(b2.again(t, tx))
	check("block 2 again", block2)

	b4 := &noteBlock{t: t, tx: tx}
	var ids []int64
	require.NoError(t, tx.Raw(`SELECT id FROM "1_notifications" WHERE ecosystem = 1 ORDER BY id`).Scan(&ids).Error)
	for _, id := range ids {
		b4.delete(1, id)
	}
	b4.delete(2, 4)
	end(b4)
	var keys int64
	require.NoError(t, tx.Raw(`SELECT count(*) FROM notification_counts`).Scan(&keys).Error)
	require.Zero(t, keys, "a key of count 0 is deleted")
	got, err := GetNotificationsCount(1, nil)
	require.NoError(t, err)
	require.Empty(t, got)
	rollback(b4)
	check("deletion of all rolled back", block2)

	// counts that are not those of the rows are an error, not a count below 0
	b5 := &noteBlock{t: t, tx: tx}
	require.NoError(t, tx.Exec(`DELETE FROM notification_counts`).Error)
	b5.delete(1, 2)
	require.Error(t, CountBlockNotifications(dbTx, b5.records))
}

// again writes the changes of the block once more, as the block played again after its rollback
func (b *noteBlock) again(t *testing.T, tx *gorm.DB) *noteBlock {
	n := &noteBlock{t: t, tx: tx}
	n.update(1, 5, map[string]any{"closed": 1, "date_closed": 20})
	n.update(1, 7, map[string]any{"processing_info": `{"account": "` + countAccountA + `"}`})
	n.update(1, 2, map[string]any{"page_name": "q"})
	n.delete(1, 1)
	n.update(1, 15, map[string]any{"processing_info": nil})
	return n
}

// TestNotificationKey checks the key of a row as the SQL of rowKeysSQL gives it, without a
// database
func TestNotificationKey(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		name string
		row  noteRow
		key  noteKey
		ok   bool
	}{
		{"no row", nil, noteKey{}, false},
		{"account", noteRow{"closed": s("0"), "notification": s(`{"type": 1}`), "recipient": s(`{"account": "a"}`)},
			noteKey{eco: 3, kind: 1, role: "0", account: "a"}, true},
		{"type of a string", noteRow{"closed": s("0"), "notification": s(`{"type": "1"}`), "recipient": s(`{"account": "a"}`)},
			noteKey{eco: 3, kind: 1, role: "0", account: "a"}, true},
		{"closed NULL", noteRow{"notification": s(`{"type": 1}`), "recipient": s(`{"account": "a"}`)},
			noteKey{eco: 3, kind: 1, role: "0", account: "a"}, true},
		{"closed", noteRow{"closed": s("2"), "notification": s(`{"type": 1}`), "recipient": s(`{"account": "a"}`)},
			noteKey{}, false},
		{"role unstarted", noteRow{"closed": s("0"), "notification": s(`{"type": 2}`), "recipient": s(`{"role_id": 4}`),
			"date_start_processing": s("0"), "processing_info": s(`{"account": "b"}`)},
			noteKey{eco: 3, kind: 2, role: "4"}, true},
		{"role started", noteRow{"closed": s("0"), "notification": s(`{"type": 2}`), "recipient": s(`{"role_id": "4"}`),
			"date_start_processing": s("9"), "processing_info": s(`{"account": "b"}`)},
			noteKey{eco: 3, kind: 2, role: "4", account: "b"}, true},
		{"role started NULL", noteRow{"closed": s("0"), "notification": s(`{"type": 2}`), "recipient": s(`{"role_id": "4"}`),
			"processing_info": s(`{"account": "b"}`)},
			noteKey{eco: 3, kind: 2, role: "4", account: "b"}, true},
		{"role started by none", noteRow{"closed": s("0"), "notification": s(`{"type": 2}`), "recipient": s(`{"role_id": "4"}`),
			"date_start_processing": s("9"), "processing_info": s(`{"account": null}`)}, noteKey{}, false},
		{"role nested", noteRow{"closed": s("0"), "notification": s(`{"type": 2}`), "recipient": s(`{"role_id": [1, 2]}`),
			"date_start_processing": s("0")}, noteKey{eco: 3, kind: 2, role: "[1, 2]"}, true},
		{"array", noteRow{"closed": s("0"), "notification": s(`[1]`), "recipient": s(`{"account": "a"}`)}, noteKey{}, false},
		{"no notification", noteRow{"closed": s("0"), "recipient": s(`{"account": "a"}`)}, noteKey{}, false},
		{"escaped", noteRow{"closed": s("0"), "notification": s(`{"type": 1}`), "recipient": s(`{"account": "a\"é"}`)},
			noteKey{eco: 3, kind: 1, role: "0", account: "a\"é"}, true},
	}
	for _, c := range cases {
		key, ok := c.row.key(3)
		require.Equal(t, c.ok, ok, c.name)
		require.Equal(t, c.key, key, c.name)
	}
}

// TestNoteChanges checks what the rollback records of a block tell of the rows of 1_notifications
func TestNoteChanges(t *testing.T) {
	deleted, err := json.Marshal(map[string]string{"type": "DeleteRow", "table": "1_notifications",
		"data": `{"id": 4, "closed": 0, "ecosystem": 2, "recipient": {"account": "a"}, "notification": {"type": 1}, "processing_info": null, "date_start_processing": 0}`})
	require.NoError(t, err)
	changes, err := noteChanges([]RowRecord{
		{Table: "1_notifications", TableID: "3,2"},
		{Table: "1_notifications", TableID: "3", Data: `{"\"closed\"": "1", "ecosystem": "2", "page_name": "p", "processing_info": "NULL"}`},
		{Table: sysRecordName, TableID: "2", Data: string(deleted)},
		{Table: sysRecordName, TableID: "2", Data: `{"type": "DeleteRow", "table": "1_keys", "data": "{}"}`},
		{Table: "1_keys", TableID: "3,2"},
		{Table: "2_notifications", TableID: "5,2"},
	})
	require.NoError(t, err)
	s := func(v string) *string { return &v }
	require.Equal(t, []noteChange{
		{id: noteID{eco: 2, id: 3}, insert: true},
		{id: noteID{eco: 2, id: 3}, update: noteRow{"closed": s("1"), "processing_info": nil}},
		{id: noteID{eco: 2, id: 4}, delete: noteRow{"closed": s("0"), "recipient": s(`{"account": "a"}`),
			"notification": s(`{"type": 1}`), "processing_info": nil, "date_start_processing": s("0")}},
		{id: noteID{eco: 2, id: 5}, insert: true},
	}, changes)
	for _, bad := range []RowRecord{
		{Table: "1_notifications", TableID: "3"},
		{Table: "1_notifications", TableID: "x,1"},
		{Table: "1_notifications", TableID: "3", Data: `{"closed": "1"}`},
		{Table: "1_notifications", TableID: "3", Data: `{`},
		{Table: sysRecordName, Data: `{"type": "DeleteRow", "table": "1_notifications", "data": "{\"id\": 1}"}`},
	} {
		_, err := noteChanges([]RowRecord{bad})
		require.Error(t, err, bad)
	}
}
