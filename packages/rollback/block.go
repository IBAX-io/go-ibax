/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/
package rollback

import (
	"bytes"
	"errors"
	"strconv"

	"github.com/IBAX-io/go-ibax/packages/block"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/transaction"
	log "github.com/sirupsen/logrus"
)

var (
	ErrLastBlock = errors.New("block is not the last")
)

// RollbackBlock is blocking rollback
func RollbackBlock(data []byte) error {
	bl, err := block.UnmarshallBlock(bytes.NewBuffer(data), true)
	if err != nil {
		return err
	}

	b := &sqldb.BlockChain{}
	if _, err = b.GetMaxBlock(); err != nil {
		return err
	}

	if b.ID != bl.Header.BlockId {
		return ErrLastBlock
	}
	hashes := make([][]byte, len(bl.Transactions))
	for i, t := range bl.Transactions {
		hashes[i] = t.Hash()
	}

	dbTx, err := sqldb.StartTransaction()
	if err != nil {
		log.WithFields(log.Fields{"type": consts.DBError, "error": err}).Error("starting transaction")
		return err
	}

	err = sqldb.CheckRollbackTo(dbTx, bl.Header.BlockId-1)
	if err == nil {
		err = rollbackBlock(dbTx, bl)
	}
	if err != nil {
		dbTx.Rollback()
		return err
	}

	if err = b.DeleteById(dbTx, bl.Header.BlockId); err != nil {
		log.WithFields(log.Fields{"type": consts.DBError, "error": err}).Error("deleting block by id")
		dbTx.Rollback()
		return err
	}

	b = &sqldb.BlockChain{}
	if _, err = b.Get(bl.Header.BlockId - 1); err != nil {
		dbTx.Rollback()
		return err
	}

	prev, err := block.UnmarshallBlock(bytes.NewBuffer(b.Data), false)
	if err != nil {
		dbTx.Rollback()
		return err
	}

	ib := &sqldb.InfoBlock{
		Hash:           b.Hash,
		RollbacksHash:  b.RollbacksHash,
		BlockID:        b.ID,
		NodePosition:   strconv.Itoa(int(b.NodePosition)),
		KeyID:          b.KeyID,
		Time:           b.Time,
		CurrentVersion: strconv.Itoa(int(prev.Header.Version)),
		ConsensusMode:  b.ConsensusMode,
		CandidateNodes: b.CandidateNodes,
	}
	err = ib.Update(dbTx)
	if err != nil {
		dbTx.Rollback()
		return err
	}

	if err = dbTx.Commit(); err != nil {
		return err
	}
	sqldb.TxWindow.Remove(hashes)
	// the transactions of the block rolled back go back to the pool, not those of the block before it
	transaction.TxPool.Restore(bl.Transactions)
	return nil
}

func rollbackBlock(dbTx *sqldb.DbTransaction, block *block.Block) error {
	// the settlement of the fees ran after the transactions, and the transactions in their order
	logger := block.GetLogger()
	records, err := getBlockRecords(block.Header.BlockId, dbTx, logger)
	if err != nil {
		return err
	}
	notes, err := sqldb.ReadBlockNotifications(dbTx, recordRows(records))
	if err != nil {
		return err
	}
	if err := rollbackTransaction(records, len(block.Transactions), dbTx, logger); err != nil {
		return err
	}
	for i := len(block.Transactions) - 1; i >= 0; i-- {
		t := block.Transactions[i]
		t.DbTransaction = dbTx

		_, err := sqldb.DeleteLogTransactionsByHash(dbTx, block.Header.BlockId, t.Hash())
		if err != nil {
			logger.WithFields(log.Fields{"type": consts.DBError, "error": err}).Error("deleting log transactions by hash")
			return err
		}

		switch t.Inner.(type) {
		case *transaction.SmartTransactionParser:
			t.Inner.(*transaction.SmartTransactionParser).DbTransaction = t.DbTransaction
			if err = rollbackTransaction(records, i, t.DbTransaction, logger); err != nil {
				return err
			}
		}
		err = t.Inner.TxRollback()
		if err != nil {
			return err
		}
	}

	if err = notes.CountRollback(dbTx); err != nil {
		logger.WithFields(log.Fields{"type": consts.DBError, "error": err}).Error("counting the notifications of the rollback")
		return err
	}
	if err = deleteBlockRecords(block.Header.BlockId, dbTx, logger); err != nil {
		return err
	}
	err = sqldb.RollbackOutputs(block.Header.BlockId, dbTx, logger)
	if err != nil {
		logger.WithFields(log.Fields{"type": consts.DBError, "error": err}).Error("updating outputs by block id")
		return err
	}
	if sqldb.IsRetentionBoundary(block.Header.BlockId) {
		if err = sqldb.RestoreRetired(dbTx, block.Header.BlockId); err != nil {
			logger.WithFields(log.Fields{"type": consts.DBError, "error": err}).Error("restoring the retired partitions")
			return err
		}
	}

	return nil
}

// recordRows are the rollback records of the block as notification counting reads them
func recordRows(records blockRecords) []sqldb.RowRecord {
	var rows []sqldb.RowRecord
	for _, list := range records {
		for _, r := range list {
			rows = append(rows, sqldb.RowRecord{Table: r["table_name"], TableID: r["table_id"], Data: r["data"]})
		}
	}
	return rows
}
