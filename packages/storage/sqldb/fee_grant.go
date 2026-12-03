/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package sqldb

import (
	"github.com/shopspring/decimal"
)

// FeeGrant is a row of 1_fee_grants: the wallet payer pays the fees of the account that signs for
// an identity, within its limits per period (B6 design 3.1)
type FeeGrant struct {
	ID               int64
	Payer            int64
	Identity         string
	Account          int64
	Categories       int64
	PeriodSeconds    int64
	PeriodLimit      decimal.Decimal
	TokenPeriodLimit decimal.Decimal
	ExpiresAt        int64
	Suspended        int64
	Period           int64
	Used             decimal.Decimal
	TokenUsed        decimal.Decimal
}

// TableName returns name of table
func (FeeGrant) TableName() string { return "1_fee_grants" }

// GetFeeGrant is the grant of the wallet payer to the account, nil for none
func GetFeeGrant(db *DbTransaction, payer, account int64) (*FeeGrant, error) {
	g := &FeeGrant{}
	found, err := isFound(GetDB(db).Where("payer = ? AND account = ?", payer, account).Take(g))
	if err != nil || !found {
		return nil, err
	}
	return g, nil
}

// HasFeeGrants tells whether the wallet payer granted any account: a wallet without grants pays
// for no signer, so its grant of an account need not be read
func HasFeeGrants(db *DbTransaction, payer int64) (bool, error) {
	var row struct{ ID int64 }
	return isFound(GetDB(db).Table("1_fee_grants").Select("id").Where("payer = ?", payer).Take(&row))
}

// GetFeeGrantByID is the grant of the id, nil for none
func GetFeeGrantByID(db *DbTransaction, id int64) (*FeeGrant, error) {
	g := &FeeGrant{}
	found, err := isFound(GetDB(db).Where("id = ?", id).Take(g))
	if err != nil || !found {
		return nil, err
	}
	return g, nil
}

// GetEcosystemWallet is the wallet of the ecosystem the engine created with it, 0 for none
func GetEcosystemWallet(db *DbTransaction, eco int64) (int64, error) {
	var row struct{ ID int64 }
	found, err := isFound(GetDB(db).Table("1_ecosystem_wallets").Select("id").Where("ecosystem = ?", eco).Take(&row))
	if err != nil || !found {
		return 0, err
	}
	return row.ID, nil
}

// GetFeeCategory is the category of the contract of the id in 1_contracts, and whether it has one
func GetFeeCategory(db *DbTransaction, contract int64) (int64, bool, error) {
	var row struct{ Category int64 }
	found, err := isFound(GetDB(db).Table("1_fee_categories").Select("category").Where("contract = ?", contract).Take(&row))
	if err != nil || !found {
		return 0, false, err
	}
	return row.Category, true, nil
}
