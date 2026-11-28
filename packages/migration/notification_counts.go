/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package migration

// NotificationCountsSQL creates notification_counts, the counts of the open notifications that
// clients are pushed. The node keeps them with 1_notifications once a block, at its end and at
// its rollback (sqldb.CountBlockNotifications): 1_notifications has no trigger, so the state of a
// block holds its rows as those of any table. A key is a kind, the recipient and the account:
//
//	kind 1, the notifications of an account:          role "0", the account of the recipient
//	kind 2, of a role, which no account processes:   the role of the recipient, account ""
//	kind 2, of a role, which an account processes:   the role of the recipient, the account
//
// The count of an account is that of its kind 1 key, and for every role of the account those of
// the kind 2 keys of the role with account "" and with the account. Reading it costs a few index
// lookups whatever the number of open notifications, where counting them cost a row each. The
// table is of the state hash; a key whose count comes to 0 is deleted. No contract reads it.
const NotificationCountsSQL = `
DROP TABLE IF EXISTS "notification_counts";
CREATE TABLE "notification_counts" (
	"ecosystem" bigint NOT NULL,
	"kind" smallint NOT NULL,
	"role_id" text NOT NULL,
	"account" text NOT NULL,
	"count" bigint NOT NULL,
	PRIMARY KEY ("ecosystem", "kind", "role_id", "account")
);
`
