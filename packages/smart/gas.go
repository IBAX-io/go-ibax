package smart

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/pbgo"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"
	"github.com/pkg/errors"
	"github.com/shopspring/decimal"
	log "github.com/sirupsen/logrus"
)

type (
	FuelCategory struct {
		FuelType       FuelType
		Decimal        decimal.Decimal
		ConversionRate float64
		Flag           GasPayAbleType
		Arithmetic     Arithmetic
	}
	Combustion struct {
		Flag    int64
		Percent int64
	}
	PaymentInfo struct {
		TokenEco       int64
		ToID           int64
		TaxesID        int64
		FromID         int64
		PaymentType    PaymentType
		FuelRate       decimal.Decimal
		FuelCategories []FuelCategory
		PayWallet      *sqldb.Key
		Ecosystem      *sqldb.Ecosystem
		TaxesSize      int64
		Combustion     *Combustion
		Penalty        bool
	}
	multiPays []*PaymentInfo
)

func newCombustion(flag int64, percent int64) *Combustion {
	if flag <= 0 {
		flag = 1
	}
	if flag == 1 && percent < 0 {
		percent = 0
	}
	return &Combustion{Flag: flag, Percent: percent}
}

func NewFuelCategory(fuelType FuelType, decimal decimal.Decimal, flag GasPayAbleType, convert float64) FuelCategory {
	f := new(FuelCategory)
	f.writeFuelType(fuelType)
	f.writeDecimal(decimal)
	f.writeFlag(flag)
	f.writeConversionRate(convert)
	return *f
}

func (f *FuelCategory) writeFuelType(fuelType FuelType)      { f.FuelType = fuelType }
func (f *FuelCategory) writeDecimal(decimal decimal.Decimal) { f.Decimal = decimal }
func (f *FuelCategory) writeArithmetic(a Arithmetic)         { f.Arithmetic = a }
func (f *FuelCategory) resetArithmetic()                     { f.Arithmetic = Arithmetic_NATIVE }
func (f *FuelCategory) writeFlag(tf GasPayAbleType) {
	if tf == GasPayAbleType_Invalid {
		tf = GasPayAbleType_Capable
	}
	f.Flag = tf
}

func (f *FuelCategory) writeConversionRate(cr float64) {
	if cr > 0 {
		f.ConversionRate = cr
		return
	}
	f.ConversionRate = 100
}

func (f *FuelCategory) Fees() decimal.Decimal {
	var value decimal.Decimal
	switch f.Arithmetic {
	case Arithmetic_NATIVE:
		value = f.Decimal
	case Arithmetic_MUL:
		value = f.Decimal.Mul(decimal.NewFromFloat(f.ConversionRate).Div(decimal.NewFromFloat(100)))
	case Arithmetic_DIV:
		value = f.Decimal.Div(decimal.NewFromFloat(f.ConversionRate).Div(decimal.NewFromFloat(100)))
	default:
		value = f.Decimal
	}
	return value.Floor()
}

func (c Combustion) Fees(sum decimal.Decimal) decimal.Decimal {
	return sum.Mul(decimal.NewFromInt(c.Percent)).Div(decimal.New(100, 0)).Floor()
}

func (pay *PaymentInfo) PushFuelCategories(fes ...FuelCategory) {
	pay.FuelCategories = append(pay.FuelCategories, fes...)
}

func (pay *PaymentInfo) SetDecimalByType(fuelType FuelType, decimal decimal.Decimal) {
	for i, v := range pay.FuelCategories {
		if v.FuelType == fuelType {
			pay.FuelCategories[i].writeDecimal(decimal)
			break
		}
	}
}

func (pay *PaymentInfo) GetPayMoney() decimal.Decimal {
	var money decimal.Decimal
	for i := 0; i < len(pay.FuelCategories); i++ {
		f := pay.FuelCategories[i]
		money = money.Add(f.Fees())
	}
	return money
}

func (pay *PaymentInfo) GetEstimate() decimal.Decimal {
	var money decimal.Decimal
	for i := 0; i < len(pay.FuelCategories); i++ {
		f := pay.FuelCategories[i]
		if f.FuelType == FuelType_vmCost_fee {
			continue
		}
		money = money.Add(f.Fees())
	}
	return money
}

func (f *PaymentInfo) checkVerify(sc *SmartContract) error {
	eco := f.TokenEco
	if err := sc.hasExistKeyID(eco, f.FromID); err != nil {
		return errors.Wrapf(err, "from ID %d does not exist", f.FromID)
	}
	// the public key of the wallet is compared only for the caller who pays
	get := sc.keys.GetState
	if f.PaymentType == PaymentType_ContractCaller {
		get = sc.keys.Get
	}
	if found, err := get(sc.DbTransaction, f.PayWallet.SetTablePrefix(eco), f.FromID); err != nil || !found {
		if err != nil {
			sc.GetLogger().WithFields(log.Fields{"type": consts.DBError, "error": err}).Log(dbLevel(err), "getting wallet")
			return err
		}
		err = fmt.Errorf(eEcoKeyNotFound, converter.AddressToString(f.FromID), eco)
		sc.GetLogger().WithFields(log.Fields{"type": consts.ContractError, "error": err}).Error("looking for keyid in ecosystem")
		return err
	}
	if f.PaymentType == PaymentType_ContractCaller &&
		!bytes.Equal(sc.Key.PublicKey, f.PayWallet.PublicKey) &&
		!bytes.Equal(sc.SignerKey.Bytes(), f.PayWallet.PublicKey) &&
		sc.TxSmart.SignedBy == 0 {
		sc.GetLogger().WithFields(log.Fields{"type": consts.ParameterExceeded, "error": errDiffKeys}).Error(errDiffKeys)
		return errDiffKeys
	}
	estimate := f.GetEstimate()
	amount := f.PayWallet.CapableAmount()
	if amount.LessThan(estimate) {
		sp := &sqldb.Ecosystem{}
		_, err := sp.Get(sc.DbTransaction, eco)
		if err != nil {
			sc.GetLogger().WithFields(log.Fields{"type": consts.DBError, "error": err}).Log(dbLevel(err), "getting ecosystem")
			return err
		}
		difference, _ := converter.FormatMoney(estimate.Sub(amount).String(), int32(sp.Digits))
		sc.GetLogger().WithFields(log.Fields{"type": consts.NoFunds, "token_eco": eco, "difference": difference}).Error("current balance is not enough")
		return fmt.Errorf(eEcoCurrentBalanceDiff, f.PayWallet.AccountID, eco, difference)
	}
	return nil
}

func (sc *SmartContract) payContract(errNeedPay bool) error {
	sc.Penalty = errNeedPay
	placeholder := `taxes for execution of %s contract`
	comment := fmt.Sprintf(placeholder, sc.TxContract.Name)
	status := pbgo.TxInvokeStatusCode_SUCCESS
	// a penalty runs after the savepoint of the transaction took back what it paid
	sc.FeeCredits = sc.FeeCredits[:0]
	if errNeedPay {
		comment = "(error)" + comment
		status = pbgo.TxInvokeStatusCode_PENALTY
	}
	var paid, tokenPaid decimal.Decimal
	for i := 0; i < len(sc.multiPays); i++ {
		pay := sc.multiPays[i]
		pay.Penalty = sc.Penalty
		pay.SetDecimalByType(FuelType_vmCost_fee, sc.TxUsedCost.Mul(pay.FuelRate).Mul(decimal.New(1, int32(pay.Ecosystem.Digits-sc.multiPays[0].Ecosystem.Digits))))
		money := pay.GetPayMoney()
		wltAmount := pay.PayWallet.CapableAmount()
		if wltAmount.Cmp(money) < 0 {
			if !errNeedPay {
				return fmt.Errorf("%s not enough fee for taxes in ecosystem %d", pay.PayWallet.AccountID, pay.TokenEco)
			}
			money = wltAmount
		}
		if p := sc.feePayer; p.Grant != nil && pay.FromID == p.Payer {
			if pay.TokenEco == consts.DefaultTokenEcosystem {
				paid = paid.Add(money)
			} else {
				tokenPaid = tokenPaid.Add(money)
			}
		}
		if pay.Combustion.Flag == 2 && pay.TokenEco != consts.DefaultTokenEcosystem {
			combustion := pay.Combustion.Fees(money)
			if err := sc.payTaxes(pay, combustion, GasScenesType_Combustion, comment, status); err != nil {
				return err
			}
			money = money.Sub(combustion)
		}
		taxes := money.Mul(decimal.NewFromInt(pay.TaxesSize)).Div(decimal.New(100, 0)).Floor()
		if err := sc.payTaxes(pay, money.Sub(taxes), GasScenesType_Reward, comment, status); err != nil {
			return err
		}
		if err := sc.payTaxes(pay, taxes, GasScenesType_Taxes, comment, status); err != nil {
			return err
		}
	}
	return sc.updateGrantUsage(paid, tokenPaid)
}

func (sc *SmartContract) accountBalanceSingle(eco, id int64) (decimal.Decimal, error) {
	key := &sqldb.Key{}
	_, err := sc.keys.GetState(sc.DbTransaction, key.SetTablePrefix(eco), id)
	if err != nil {
		sc.GetLogger().WithFields(log.Fields{"type": consts.ParameterExceeded, "token_ecosystem": eco, "wallet": id}).Error("get key balance")
		return decimal.Zero, err
	}
	balance, _ := decimal.NewFromString(key.Amount)
	return balance, nil
}

// updateKeyAmount adds sum to the amount of the key of the account id in the ecosystem eco, or
// takes it away for the sign "-", as updateWhere does with where, and tells the balance of the
// account then, as accountBalanceSingle reads it. The balance is the amount the update found less
// or plus the sum when both are integers: PostgreSQL and the state of the block take them so, and
// the read would give it. Otherwise the balance is read.
func (sc *SmartContract) updateKeyAmount(sign string, sum decimal.Decimal, eco, id int64, where *types.Map) (decimal.Decimal, error) {
	_, _, prev, err := sc.writeRows([]string{sign + "amount"}, []any{sum}, "1_keys", where, !sc.ChildChain && sc.Rollback, true, noTarget)
	if err != nil {
		return decimal.Zero, err
	}
	if prev != nil && len(prev.List) == 1 && sum.Equal(sum.Truncate(0)) {
		if amount, err := decimal.NewFromString(prev.List[0]["amount"]); err == nil && amount.Equal(amount.Truncate(0)) {
			if sign == "-" {
				return amount.Sub(sum), nil
			}
			return amount.Add(sum), nil
		}
	}
	return sc.accountBalanceSingle(eco, id)
}

// payTaxes debits the payer with the sum, and leaves the credit of the recipient to the settlement of
// the block (FeeSettlement), so that no transaction writes the rows of the accounts that every
// transaction pays. The history row of the payment has the balance of the payer; the settlement
// row of the block has the balance of the recipient.
func (sc *SmartContract) payTaxes(pay *PaymentInfo, sum decimal.Decimal, t GasScenesType, comment string, status pbgo.TxInvokeStatusCode) error {
	if sum.IsZero() {
		return nil
	}
	var toID int64
	switch t {
	case GasScenesType_Reward, GasScenesType_Direct:
		toID = pay.ToID
	case GasScenesType_Combustion:
		toID = 0
	case GasScenesType_Taxes:
		toID = pay.TaxesID
	}
	var fromIDBalance decimal.Decimal
	var err error
	if pay.FromID != toID {
		if fromIDBalance, err = sc.updateKeyAmount(`-`, sum, pay.TokenEco, pay.FromID,
			keyWhere(pay.TokenEco, pay.FromID)); err != nil {
			return err
		}
		sc.FeeCredits = append(sc.FeeCredits, FeeCredit{Ecosystem: pay.TokenEco, Recipient: toID, Amount: sum})
	} else if fromIDBalance, err = sc.accountBalanceSingle(pay.TokenEco, pay.FromID); err != nil {
		return err
	}
	fields, values := sc.historyRow(pay, toID, fromIDBalance, sum, t, comment, status)
	_, _, err = sc.insert(fields, values, `1_history`, noTarget)
	return err
}

// keyWhere is the condition of the row of the account id in the ecosystem eco: the map
// types.LoadMap of the id and the ecosystem gives, its keys in the order of their names
func keyWhere(eco, id int64) *types.Map {
	where := types.NewMapSize(2)
	where.Set("ecosystem", eco)
	where.Set("id", id)
	return where
}

// historyColumns are the columns of the history row of a payment that each row has, in the order
// of their names
var historyColumns = [...]string{"amount", "block_id", "comment", "created_at", "ecosystem",
	"recipient_id", "sender_balance", "sender_id", "status", "txhash", "type"}

// historyRow is the columns and the values of the history row of a payment: the columns each row
// has in the order of their names, then the balance of the recipient when the payer pays itself and
// the detail of a reward, a direct payment or a combustion, the order types.LoadMap of the columns
// and Set of the others gave them
func (sc *SmartContract) historyRow(pay *PaymentInfo, toID int64, fromIDBalance, sum decimal.Decimal,
	t GasScenesType, comment string, status pbgo.TxInvokeStatusCode) ([]string, []any) {
	fields := make([]string, len(historyColumns), len(historyColumns)+1)
	copy(fields, historyColumns[:])
	values := make([]any, 0, len(historyColumns)+1)
	values = append(values, sum, sc.BlockHeader.BlockId, comment, sc.Timestamp, pay.TokenEco,
		toID, fromIDBalance, pay.FromID, int64(status), sc.Hash, int64(t))
	if pay.FromID == toID {
		fields = append(fields, "recipient_balance")
		values = append(values, fromIDBalance)
	}
	switch t {
	case GasScenesType_Reward, GasScenesType_Direct:
		fields = append(fields, "value_detail")
		values = append(values, pay.Detail())
	case GasScenesType_Combustion:
		fields = append(fields, "value_detail")
		values = append(values, pay.DetailCombustion())
	}
	return fields, values
}

func (sc *SmartContract) needPayment() bool {
	return !sc.ChildChain && sc.PaysFee()
}

// hasExistKeyID adds the account of the id to the ecosystem and to ecosystem 1 where it has none.
// The rows are the fee payment's own entries, not writes of the contract, so the permissions of
// the keys table do not apply to them
func (sc *SmartContract) hasExistKeyID(eco, id int64) error {
	for _, e := range []int64{eco, consts.DefaultTokenEcosystem} {
		found, err := sc.keys.GetState(sc.DbTransaction, (&sqldb.Key{}).SetTablePrefix(e), id)
		if err != nil {
			return err
		}
		if found {
			continue
		}
		if err = sc.insertFeeKey(e, id); err != nil {
			return err
		}
	}
	return nil
}

func (sc *SmartContract) insertFeeKey(eco, id int64) error {
	fullAccess := sc.FullAccess
	sc.FullAccess = true
	defer func() { sc.FullAccess = fullAccess }()
	_, _, err := DBInsert(sc, "@1keys", types.LoadMap(map[string]any{
		"id":        id,
		"account":   converter.IDToAddress(id),
		"ecosystem": eco,
	}))
	return err
}

func (sc *SmartContract) payFreeContract() bool {
	var (
		pfca  []string
		ispay bool
	)

	// a validator submits an evidence for no fee (F18 design 4.5), whatever pay_free_contract says
	if sc.TxContract.Name == BftEvidenceContract && sc.TxSmart.SignedBy != 0 {
		return false
	}
	pfc := syspar.SysString(syspar.PayFreeContract)
	if len(pfc) > 0 {
		pfca = strings.Split(pfc, ",")
	}
	for _, value := range pfca {
		if strings.TrimSpace(value) == sc.TxContract.Name {
			ispay = true
			break
		}
	}
	return !ispay
}

func (sc *SmartContract) fuelRate(eco int64, followFuel float64) (decimal.Decimal, error) {
	var (
		fuelRate decimal.Decimal
		err      error
		zero     = decimal.Zero
	)
	if _, ok := syspar.HasFuelRate(eco); !ok {
		fuels := make([][]string, 0)
		err = json.Unmarshal([]byte(syspar.SysString(syspar.FuelRate)), &fuels)
		if err != nil {
			return zero, err
		}
		follow, _ := decimal.NewFromString(syspar.GetFuelRate(consts.DefaultTokenEcosystem))
		times := decimal.NewFromFloat(followFuel)
		if times.LessThanOrEqual(zero) {
			times = decimal.New(1, 0)
		}
		follow = follow.Mul(times)

		var newFuel []string
		newFuel = append(newFuel, strconv.FormatInt(eco, 10), follow.String())
		fuels = append(fuels, newFuel)
		fuel, err := json.Marshal(fuels)
		if err != nil {
			return zero, err
		}
		_, err = updatePlatformParam(sc, syspar.FuelRate, string(fuel), "", false)
		if err != nil {
			return zero, err
		}
	}
	fuelRate, err = decimal.NewFromString(syspar.GetFuelRate(eco))
	if err != nil {
		return zero, err
	}
	if fuelRate.Cmp(zero) <= 0 {
		sc.GetLogger().WithFields(log.Fields{"type": consts.ParameterExceeded, "token_ecosystem": eco}).Error("fuel rate must be greater than 0")
		err = fmt.Errorf(eEcoFuelRate, eco)
		return zero, err
	}
	return fuelRate, nil
}

func (sc *SmartContract) taxesWallet(eco int64) (taxesID int64, err error) {
	if _, ok := syspar.HasTaxesWallet(eco); !ok {
		var taxesPub []byte
		err = sqldb.GetDB(sc.DbTransaction).Select("pub").
			Model(&sqldb.Key{}).Where("id = ? AND ecosystem = 1",
			syspar.GetTaxesWallet(1)).Row().Scan(&taxesPub)
		if err != nil {
			return
		}
		id := PubToID(fmt.Sprintf("%x", taxesPub))
		if err = sc.hasExistKeyID(eco, id); err != nil {
			return
		}

		taxes := make([][]string, 0)
		err = json.Unmarshal([]byte(syspar.SysString(syspar.TaxesWallet)), &taxes)
		if err != nil {
			return
		}
		var newTaxes []string
		var tax []byte
		newTaxes = append(newTaxes, strconv.FormatInt(eco, 10), strconv.FormatInt(id, 10))
		taxes = append(taxes, newTaxes)
		tax, err = json.Marshal(taxes)
		if err != nil {
			return
		}
		_, err = updatePlatformParam(sc, syspar.TaxesWallet, string(tax), "", false)
		if err != nil {
			return
		}
	}
	taxesID = converter.StrToInt64(syspar.GetTaxesWallet(eco))
	if taxesID == 0 {
		err = fmt.Errorf("get eco[%d] taxes wallet err", eco)
	}
	return
}

func storageFeeBy(txSize int64, digits int32) decimal.Decimal {
	var (
		storageFee decimal.Decimal
		zero       = decimal.Zero
	)
	storageFee = decimal.NewFromInt(syspar.SysInt64(syspar.PriceTxSize)).
		Mul(decimal.New(1, digits)).
		Mul(decimal.NewFromInt(txSize)).
		Div(decimal.NewFromInt(consts.ChainSize))
	if storageFee.LessThanOrEqual(zero) {
		storageFee = decimal.New(1, 0)
	}
	return storageFee
}

func expediteFeeBy(expedite string, digits int32) (decimal.Decimal, error) {
	zero := decimal.Zero
	if len(expedite) > 0 {
		expedite, err := decimal.NewFromString(expedite)
		if err != nil {
			return zero, fmt.Errorf("expediteFeeBy: %s", err)
		}
		if expedite.LessThan(zero) {
			return zero, fmt.Errorf(eGreaterThan, expedite)
		}
		return expedite.Shift(digits), nil
	}
	return zero, nil
}
