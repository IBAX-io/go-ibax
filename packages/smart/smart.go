/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package smart

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/IBAX-io/go-ibax/packages/common"
	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf"
	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/script"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	qb "github.com/IBAX-io/go-ibax/packages/storage/sqldb/queryBuilder"
	"github.com/IBAX-io/go-ibax/packages/types"
	"github.com/IBAX-io/go-ibax/packages/utils"
	"github.com/pkg/errors"

	"github.com/shopspring/decimal"
	log "github.com/sirupsen/logrus"
)

const (
	// MaxPrice is a maximal value that price function can return
	MaxPrice = 100000000000000000
)

const (
	CallDelayedContract = "@1CallDelayedContract"
	NewUserContract     = "@1NewUser"
	NewBadBlockContract = "@1NewBadBlock"
)

var (
	builtinContract = map[string]bool{
		CallDelayedContract: true,
		NewBadBlockContract: true,
		BftEvidenceContract: true,
	}
)

// SmartContract is storing smart contract data
type SmartContract struct {
	ChildChain bool
	Rollback   bool
	// nameEco is the ecosystem of the row whose expression EvalIf evaluates, 0 outside of it: a
	// short name of a contract in the expression means the contract of that ecosystem
	nameEco int64
	// evalDepth counts the expressions being evaluated: no function that writes the database
	// runs in one, nor in a contract one calls
	evalDepth      int
	SysUpdate      bool
	VM             *script.VM
	TxSmart        *types.SmartTransaction
	TxData         map[string]any
	TxContract     *Contract
	TxFuel         int64           // The fuel of executing contract
	TxCost         int64           // Maximum cost of executing contract
	TxUsedCost     decimal.Decimal // Used cost of CPU resources
	TXBlockFuel    decimal.Decimal
	BlockHeader    *types.BlockHeader
	PreBlockHeader *types.BlockHeader
	Loop           map[string]bool
	Hash           []byte
	Payload        []byte
	Timestamp      int64
	TxSignature    []byte
	TxSize         int64
	Size           common.StorageSize
	SignerKey      crypto.AccountKey // the key that signed the transaction
	DbTransaction  *sqldb.DbTransaction
	Rand           *rand.Rand
	FlushRollback  []*FlushInfo
	Notifications  types.Notifications
	GenBlock       bool
	TimeLimit      int64
	Key            *sqldb.Key
	RollBackTx     []*types.RollbackTx
	multiPays      multiPays
	// feePayer is who pays the fee of the transaction, which prepareMultiPay resolved
	feePayer FeePayer
	// FeeCredits are the fees the transaction pays to accounts, which the block credits
	FeeCredits   []FeeCredit
	Penalty      bool
	OutputsMap   map[sqldb.KeyUTXO][]sqldb.SpentInfo
	TxInputsMap  map[sqldb.KeyUTXO][]sqldb.SpentInfo
	TxOutputsMap map[sqldb.KeyUTXO][]sqldb.SpentInfo
	PrevSysPar   map[string]string
	EcoParams    []sqldb.EcoParam
	// System is a transaction the execution of a block makes, never one received: a delayed
	// contract due at the height, signed by no key (direction A). Only the executor sets it.
	System bool
	// callAs is the account that CallContractAs runs a contract as, 0 outside it
	callAs int64
	// keys are the rows of 1_keys the run of the transaction read, which it reads again from them
	keys sqldb.KeyMemo
	// tables are the rows of 1_tables and their permissions the run of the transaction read, which
	// the checks of access read again from them
	tables sqldb.TableMemo
	// writeBuf and writeKeys are the scratch of the rollback records of writeRows: the bound
	// statement it hashes, the data of a record and the sorted columns of a row
	writeBuf  []byte
	writeKeys []string
	// walks are the walks of the shapes of the statements of the contract database functions, one
	// for each of them running: a check of access in a select runs a select again
	walks     []*shapeWalk
	walkDepth int
	// logger is the entry of GetLogger, for the fields loggerKey
	logger    *log.Entry
	loggerKey loggerKey
}

// loggerKey are the fields of the entry of GetLogger
type loggerKey struct {
	hash  string
	clb   bool
	name  string
	txEco int64
}

// AppendStack adds an element to the stack of contract call or removes the top element when name is empty
func (sc *SmartContract) AppendStack(fn string) error {
	if sc.isAllowStack(fn) {
		cont := sc.TxContract
		for _, item := range cont.StackCont {
			if item == fn {
				return fmt.Errorf(eContractLoop, fn)
			}
		}
		cont.StackCont = append(cont.StackCont, fn)
		sc.TxContract.Extend[script.Extend_stack] = cont.StackCont
	}
	return nil
}

func (sc *SmartContract) PopStack(fn string) {
	if sc.isAllowStack(fn) {
		cont := sc.TxContract
		if len(cont.StackCont) > 0 {
			cont.StackCont = cont.StackCont[:len(cont.StackCont)-1]
			sc.TxContract.Extend[script.Extend_stack] = cont.StackCont
		}
	}
}

func (sc *SmartContract) isAllowStack(fn string) bool {
	// Stack contains only contracts
	if len(fn) == 0 {
		return false
	}
	obj, ok := sc.VM.Objects[script.StateName(uint32(sc.TxSmart.EcosystemID), fn)]
	return ok && obj.Type == script.ObjectType_Contract
}

func InitVM() {
	script.GetVM().SetExtendCost(getCost)
	script.GetVM().SetFuncCallsDB(funcCallsDBP)
	script.GetVM().Extend(extendData(defineVMType()))
}

// extendData is what the contracts of a VM of the type call in Go, and the parameters of it the
// VM passes by itself
func extendData(vt script.VMType) *script.ExtendData {
	return &script.ExtendData{
		Objects: EmbedFuncs(vt), AutoPars: map[string]string{
			`*smart.SmartContract`: `sc`,
			`*script.RunTime`:      `rt`,
		},
		WriteFuncs: writeFuncs,
		Calls:      ExtCallOf,
	}
}

func defineVMType() script.VMType {
	if conf.Config.IsChildChain() {
		return script.VMType_CLB
	}
	if conf.Config.IsChainHost() {
		return script.VMType_CLBMaster
	}
	return script.VMType_Smart
}

// GetLogger is returning logger
func (sc *SmartContract) GetLogger() *log.Entry {
	var name string
	if sc.TxContract != nil {
		name = sc.TxContract.Name
	}
	// the callers take it whether they log or not: it is made once a contract
	key := loggerKey{clb: sc.ChildChain, name: name, txEco: sc.TxSmart.EcosystemID}
	if sc.logger == nil || sc.loggerKey.hash != string(sc.Hash) || sc.loggerKey.clb != key.clb ||
		sc.loggerKey.name != name || sc.loggerKey.txEco != key.txEco {
		key.hash = string(sc.Hash)
		sc.logger = log.WithFields(log.Fields{"tx": fmt.Sprintf("%x", sc.Hash), "clb": key.clb, "name": name, "tx_eco": key.txEco})
		sc.loggerKey = key
	}
	return sc.logger
}

func GetAllContracts() (string, error) {
	var ret []string
	for k := range script.GetVM().Objects {
		ret = append(ret, k)
	}

	sort.Strings(ret)
	resultByte, err := json.Marshal(ret)
	result := string(resultByte)
	return result, err
}

// ActivateContract sets Active status of the contract in script.GetVM()
func ActivateContract(tblid, state int64, active bool) {
	for i, item := range script.GetVM().CodeBlock.Children {
		if item != nil && item.Type == script.ObjectType_Contract {
			cinfo := item.GetContractInfo()
			if cinfo.Owner.TableID == tblid && cinfo.Owner.StateID == uint32(state) {
				script.GetVM().Children[i].GetContractInfo().Owner.Active = active
			}
		}
	}
}

// SetContractWallet changes WalletID of the contract in script.GetVM()
func SetContractWallet(sc *SmartContract, tblid, state int64, wallet int64) error {
	if err := sc.serialOnly("the wallet of a contract"); err != nil {
		return err
	}
	if err := validateAccess(sc, "SetContractWallet"); err != nil {
		return err
	}
	for i, item := range script.GetVM().CodeBlock.Children {
		if item != nil && item.Type == script.ObjectType_Contract {
			cinfo := item.GetContractInfo()
			if cinfo.Owner.TableID == tblid && cinfo.Owner.StateID == uint32(state) {
				script.GetVM().Children[i].GetContractInfo().Owner.WalletID = wallet
			}
		}
	}
	return nil
}

func (sc *SmartContract) getExtend() map[string]any {
	var block, blockTime, blockKeyID, blockNodePosition int64
	var perBlockHash string
	if sc.BlockHeader != nil {
		block = sc.BlockHeader.BlockId
		blockKeyID = sc.BlockHeader.KeyId
		blockTime = sc.BlockHeader.Timestamp
		blockNodePosition = sc.BlockHeader.NodePosition
	}
	if sc.PreBlockHeader != nil {
		perBlockHash = hex.EncodeToString(sc.PreBlockHeader.BlockHash)
	}
	head := sc.TxSmart
	// sized for all the values at once: the map grows past its literal with the data of the
	// transaction otherwise
	extend := make(map[string]any, 24+len(sc.TxData))
	extend[script.Extend_type] = head.ID
	extend[script.Extend_time] = sc.Timestamp
	extend[script.Extend_ecosystem_id] = head.EcosystemID
	extend[script.Extend_node_position] = blockNodePosition
	extend[script.Extend_block] = block
	extend[script.Extend_key_id] = sc.Key.ID
	extend[script.Extend_account_id] = sc.Key.AccountID
	extend[script.Extend_block_key_id] = blockKeyID
	extend[script.Extend_parent] = ``
	extend[script.Extend_txcost] = sc.GetContractLimit()
	extend[script.Extend_txhash] = sc.Hash
	extend[script.Extend_sc] = sc
	extend[script.Extend_contract] = sc.TxContract
	extend[script.Extend_block_time] = blockTime
	extend[script.Extend_original_contract] = ``
	extend[script.Extend_this_contract] = ``
	extend[script.Extend_guest_key] = consts.GuestKey
	extend[script.Extend_guest_account] = consts.GuestAddress
	extend[script.Extend_black_hole_key] = converter.HoleAddrMap[converter.BlackHoleAddr].K
	extend[script.Extend_black_hole_account] = converter.HoleAddrMap[converter.BlackHoleAddr].S
	extend[script.Extend_white_hole_key] = converter.HoleAddrMap[converter.WhiteHoleAddr].K
	extend[script.Extend_white_hole_account] = converter.HoleAddrMap[converter.WhiteHoleAddr].S
	extend[script.Extend_pre_block_data_hash] = perBlockHash
	extend[script.Extend_gen_block] = sc.GenBlock
	extend[script.Extend_time_limit] = sc.TimeLimit
	// The contracts called so far, so that code run apart from the transaction's contract
	// (ContractConditions, the conditions of rows and tables) sees the same $stack. A copy: the
	// stack grows and shrinks in place
	if sc.TxContract != nil && len(sc.TxContract.StackCont) > 0 {
		extend[script.Extend_stack] = append([]any(nil), sc.TxContract.StackCont...)
	}
	for key, val := range sc.TxData {
		extend[key] = val
	}

	return extend
}

func PrefixName(table string) (prefix, name string) {
	name = table
	if off := strings.IndexByte(table, '_'); off > 0 && table[0] >= '0' && table[0] <= '9' {
		prefix = table[:off]
		name = table[off+1:]
	}
	return
}

func (sc *SmartContract) IsCustomTable(table string) (isCustom bool, err error) {
	prefix, name := PrefixName(table)
	if len(prefix) > 0 {
		tables := &sqldb.Table{}
		tables.SetTablePrefix(prefix)
		found, err := sc.tables.Get(sc.DbTransaction, tables, name)
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// isParamsTable tells whether a write is to the parameters of the ecosystem of the transaction, the
// parameters or the parameters of its applications. A write names its table as its permission
// table, <ecosystem>_<name> (Target.PermTable): the prefix is the ecosystem of the transaction and
// the name parameters or app_params.
func (sc *SmartContract) isParamsTable(table string) bool {
	return paramsTable(table, sc.TxSmart.EcosystemID)
}

// paramsTable tells whether table, named <ecosystem>_<name>, is the parameters or the
// parameters of the applications of the ecosystem eco
func paramsTable(table string, eco int64) bool {
	prefix, name := PrefixName(table)
	if prefix != strconv.FormatInt(eco, 10) {
		return false
	}
	return name == `parameters` || name == `app_params`
}

// readsParams tells whether a read of the table is a read of the parameters, which no permission
// checks: the table as a contract or a page names it, parameters or app_params
func (sc *SmartContract) readsParams(table string) bool {
	name := qb.GetTableName(sc.TxSmart.EcosystemID, table)
	return name == `1_parameters` || name == `1_app_params`
}

// founderGate tells how a write of the parameters of the ecosystem of the transaction is checked.
// See paramsFounderGate.
func (sc *SmartContract) founderGate() (gated, allowed bool, err error) {
	founder, err := EcosysParam(sc, `founder_account`)
	if err != nil {
		return false, false, err
	}
	gated, allowed = paramsFounderGate(sc.actingKeyID(), converter.StrToInt64(founder))
	return gated, allowed, nil
}

// paramsFounderGate tells how a write of the parameters of an ecosystem is checked. While the
// ecosystem has a founder, the founder alone writes them (gated is true; allowed tells whether the
// key is his). An ecosystem whose founder_account is 0 has handed its governance over (ecosystem 1
// at the activation of the change stack, which sets it to the account no key signs for): the
// permissions of the tables and of their columns check the write (gated is false), and they name
// the contracts that change the parameters.
func paramsFounderGate(keyID, founder int64) (gated, allowed bool) {
	if founder == 0 {
		return false, false
	}
	return true, keyID != 0 && keyID == founder
}

// bftTables are the tables of the evidence and the reviews of the BFT consensus (F18). The
// evidence and review transactions of the node write them; no contract writes them or changes
// their columns or permissions, whatever their permissions say.
var bftTables = map[string]bool{`1_bft_evidence`: true, `1_bft_reviews`: true}

// errBftTable refuses a contract a write or a change of a table of bftTables
var errBftTable = errors.New(`the table is written by the consensus only`)

// denyBftTable refuses a change of a table of bftTables, named as a contract names it
func (sc *SmartContract) denyBftTable(name string) error {
	if table := qb.GetTableName(sc.TxSmart.EcosystemID, strings.ToLower(name)); bftTables[table] {
		return fmt.Errorf("table %s: %w", table, errBftTable)
	}
	return nil
}

// AccessTablePerm checks the access right of the action to the table, and gives the permissions
// of a custom table, which the caller does not change
func (sc *SmartContract) AccessTablePerm(table, action string) (map[string]string, error) {
	var (
		err             error
		tablePermission map[string]string
	)
	isRead := action == `read`
	if !isRead && bftTables[strings.ToLower(table)] {
		return tablePermission, fmt.Errorf("table %s: %w", table, errBftTable)
	}
	if isRead && sc.readsParams(table) {
		return tablePermission, nil
	}
	if !isRead && sc.isParamsTable(table) {
		gated, allowed, err := sc.founderGate()
		if err != nil {
			return tablePermission, err
		}
		if gated {
			if allowed {
				return tablePermission, nil
			}
			sc.GetLogger().WithFields(log.Fields{"type": consts.AccessDenied}).Error("Access denied")
			return tablePermission, errAccessDenied
		}
	}

	if isCustom, err := sc.IsCustomTable(table); err != nil {
		sc.GetLogger().WithFields(log.Fields{"table": table, "error": err, "type": consts.DBError}).Log(dbLevel(err), "checking custom table")
		return tablePermission, err
	} else if !isCustom {
		if isRead {
			return tablePermission, nil
		}
		return tablePermission, fmt.Errorf(eNotCustomTable, table)
	}

	prefix, name := PrefixName(table)
	tables := &sqldb.Table{}
	tables.SetTablePrefix(prefix)
	tablePermission, err = sc.tables.Permissions(sc.DbTransaction, tables, name)
	if err != nil {
		sc.GetLogger().WithFields(log.Fields{"type": consts.DBError, "error": err}).Log(dbLevel(err), "getting table permissions")
		return tablePermission, err
	}
	if len(tablePermission[action]) > 0 {
		ret, err := sc.EvalIf(tablePermission[action], sc.permEcosystem(table))
		if err != nil {
			sc.GetLogger().WithFields(log.Fields{"table": table, "action": action, "permissions": tablePermission[action], "error": err, "type": consts.EvalError}).Error("evaluating table permissions for action")
			return tablePermission, err
		}
		if !ret {
			sc.GetLogger().WithFields(log.Fields{"table": table, "action": action, "permissions": tablePermission[action], "type": consts.EvalError}).Error("access denied")
			return tablePermission, fmt.Errorf("table: %w", errAccessDenied)
		}
	}
	return tablePermission, nil
}

// AccessTable checks the access right to the table
func (sc *SmartContract) AccessTable(table, action string) error {
	if action != `read` && bftTables[strings.ToLower(table)] {
		return fmt.Errorf("table %s: %w", table, errBftTable)
	}
	_, err := sc.AccessTablePerm(table, action)
	return err
}

func getPermColumns(input string) (perm permColumn, err error) {
	if strings.HasPrefix(input, `{`) {
		err = unmarshalJSON([]byte(input), &perm, `on perm columns`)
	} else {
		perm.Update = input
	}
	return
}

// AccessColumns checks access rights to the columns
func (sc *SmartContract) AccessColumns(table string, columns *[]string, update bool) error {
	if !update && sc.readsParams(table) {
		return nil
	}
	if update && sc.isParamsTable(table) {
		gated, allowed, err := sc.founderGate()
		if err != nil {
			return err
		}
		if gated {
			if allowed {
				return nil
			}
			log.WithFields(log.Fields{"key_id": sc.actingKeyID()}).Error("ACCESS DENIED")
			return errAccessDenied
		}
	}
	prefix, name := PrefixName(table)
	tables := &sqldb.Table{}
	tables.SetTablePrefix(prefix)
	found, err := sc.tables.Get(sc.DbTransaction, tables, name)
	if err != nil {
		sc.GetLogger().WithFields(log.Fields{"type": consts.DBError, "error": err}).Log(dbLevel(err), "getting table columns")
		return err
	}
	if !found {
		if !update {
			return nil
		}
		return fmt.Errorf(eTableNotFound, table)
	}
	cols, err := parseColumns(tables.Columns)
	if err != nil {
		sc.GetLogger().WithFields(log.Fields{"type": consts.JSONUnmarshallError, "error": err}).Error("getting table columns")
		return err
	}
	colNames := make([]string, 0, len(*columns))
	for _, col := range *columns {
		if col == `*` {
			for column := range cols {
				colNames = append(colNames, column)
			}
			continue
		}
		colNames = append(colNames, col)
	}

	colList := make([]string, len(colNames))
	for i, col := range colNames {
		colname := converter.Sanitize(col, `->`)
		if strings.Contains(colname, `->`) {
			colname = colname[:strings.Index(colname, `->`)]
		}
		colList[i] = colname
	}
	checked := make(map[string]bool)
	var notaccess bool
	for i, name := range colList {
		if status, ok := checked[name]; ok {
			if !status {
				colList[i] = ``
			}
			continue
		}
		cond := cols[name]
		if len(cond) > 0 {
			perm, err := getPermColumns(cond)
			if err != nil {
				sc.GetLogger().WithFields(log.Fields{"type": consts.InvalidObject, "error": err}).Error("getting access columns")
				return err
			}
			if update {
				cond = perm.Update
			} else {
				cond = perm.Read
			}
			if len(cond) > 0 {
				ret, err := sc.EvalIf(cond, sc.permEcosystem(table))
				if err != nil {
					sc.GetLogger().WithFields(log.Fields{"condition": cond, "column": name,
						"type": consts.EvalError}).Error("evaluating condition")
					return err
				}
				checked[name] = ret
				if !ret {
					if update {
						sc.GetLogger().WithFields(log.Fields{"table": table, "column": name, "condition": cond, "type": consts.EvalError}).Error("access denied")
						return fmt.Errorf("column: %w", errAccessDenied)
					}
					colList[i] = ``
					notaccess = true
				}
			}
		}
	}
	if !update && notaccess {
		retColumn := make([]string, 0)
		for i, val := range colList {
			if val != `` {
				retColumn = append(retColumn, colNames[i])
			}
		}
		if len(retColumn) == 0 {
			return errAccessDenied
		}
		*columns = retColumn
	}
	return nil
}

// parsedColumns are the columns of tables parsed, by their JSON: the permissions of the columns
// by column, or the error of parsing them. The maps are read only.
var (
	parsedColumns     sync.Map
	parsedColumnCount atomic.Int64
)

// maxParsedColumns bounds parsedColumns
const maxParsedColumns = 4096

type columnsParse struct {
	cols map[string]string
	err  error
}

// parseColumns are the permissions of the columns of a table by column, which the caller does
// not change
func parseColumns(columns string) (map[string]string, error) {
	if v, ok := parsedColumns.Load(columns); ok {
		p := v.(columnsParse)
		return p.cols, p.err
	}
	var p columnsParse
	p.err = json.Unmarshal([]byte(columns), &p.cols)
	if parsedColumnCount.Load() < maxParsedColumns {
		if _, loaded := parsedColumns.LoadOrStore(columns, p); !loaded {
			parsedColumnCount.Add(1)
		}
	}
	return p.cols, p.err
}

// AccessRights checks the access right by executing the condition value
func (sc *SmartContract) AccessRights(condition string, iscondition bool) error {
	sp := &sqldb.StateParameter{}
	prefix := converter.Int64ToStr(sc.TxSmart.EcosystemID)

	sp.SetTablePrefix(prefix)
	_, err := sp.Get(sc.DbTransaction, condition)
	if err != nil {
		return err
	}
	conditions := sp.Value
	if iscondition {
		conditions = sp.Conditions
	}
	if len(conditions) > 0 {
		ret, err := sc.EvalIf(conditions, sc.TxSmart.EcosystemID)
		if err != nil {
			return err
		}
		if !ret {
			return errAccessDenied
		}
	} else {
		return fmt.Errorf(eNotCondition, condition)
	}
	return nil
}

// EvalIf evaluates the expression of a row of the ecosystem eco: a permission, a conditions
// column or a parameter. A short name of a contract in it, called or given to ContractAccess or
// ContractConditions, means the contract of eco, whatever the ecosystem of the transaction.
func (sc *SmartContract) EvalIf(conditions string, eco int64) (bool, error) {
	// the constants, which most permissions are, need no run of the virtual machine
	switch strings.TrimSpace(conditions) {
	case `true`:
		return true, nil
	case `false`:
		return false, nil
	}
	if names := contractAccessNames(conditions); names != nil {
		return contractAccessIn(sc, eco, names...), nil
	}
	prev := sc.nameEco
	sc.nameEco = eco
	defer func() { sc.nameEco = prev }()
	defer sc.asEcosystem(eco)()
	return sc.EvalReadOnly(conditions, uint32(eco), sc.getExtend())
}

// EvalReadOnly runs the expression with the VM; no function that writes the database runs until
// it returns
func (sc *SmartContract) EvalReadOnly(conditions string, eco uint32, vars map[string]any) (bool, error) {
	sc.evalDepth++
	defer func() { sc.evalDepth-- }()
	return sc.VM.EvalIf(conditions, eco, vars)
}

// CheckWrite refuses fn, a function that writes the database, during the evaluation of an expression
func (sc *SmartContract) CheckWrite(fn string) error {
	if sc.evalDepth > 0 {
		return fmt.Errorf("%s: an expression of a permission, a condition or a parameter writes nothing", fn)
	}
	return nil
}

// asEcosystem makes eco the ecosystem of the transaction until the function it returns is called: the
// expression of a row of eco, and every contract it calls, is evaluated as one of eco. $ecosystem_id,
// EcosysParam, AppParam with $ecosystem_id, RoleAccess and a short table name are those of eco, so
// a condition such as @1DeveloperCondition checks the founder and the roles of the ecosystem whose
// row it guards, not those of the ecosystem the transaction came from.
func (sc *SmartContract) asEcosystem(eco int64) func() {
	txEco := sc.TxSmart.EcosystemID
	if eco == 0 || eco == txEco {
		return func() {}
	}
	sc.TxSmart.EcosystemID = eco
	return func() { sc.TxSmart.EcosystemID = txEco }
}

// nameEcosystem is the ecosystem a short name of a contract means: that of the row whose
// expression is evaluated, the ecosystem of the transaction outside of one
func (sc *SmartContract) nameEcosystem() int64 {
	if sc.nameEco != 0 {
		return sc.nameEco
	}
	return sc.TxSmart.EcosystemID
}

// permEcosystem is the ecosystem of the permission row of a table named <ecosystem>_<name>, the
// ecosystem of the transaction for a name without one
func (sc *SmartContract) permEcosystem(table string) int64 {
	if prefix, _ := PrefixName(table); len(prefix) > 0 {
		return converter.StrToInt64(prefix)
	}
	return sc.TxSmart.EcosystemID
}

// accessConds are the conditions parsed by contractAccessNames, by their text: the names of the
// contracts of a ContractAccess, nil for a condition of another form
var (
	accessConds     sync.Map
	accessCondCount atomic.Int64
)

// maxAccessConds bounds accessConds
const maxAccessConds = 4096

// contractAccessNames are the names of a condition that is ContractAccess of literal names alone,
// which the permissions of the tables and the columns the contracts write mostly are, nil for any
// other condition. Such a condition needs no run of the virtual machine: ContractAccess is a
// function of the virtual machine no contract hides, it reads nothing but the contracts called,
// and a condition does not charge its cost to the transaction.
func contractAccessNames(conditions string) []any {
	if v, ok := accessConds.Load(conditions); ok {
		return v.([]any)
	}
	names := parseContractAccess(conditions)
	if accessCondCount.Load() < maxAccessConds {
		if _, loaded := accessConds.LoadOrStore(conditions, names); !loaded {
			accessCondCount.Add(1)
		}
	}
	return names
}

// parseContractAccess parses ContractAccess("name", ...), each name of letters, digits, _ and @
func parseContractAccess(cond string) []any {
	args, ok := strings.CutPrefix(strings.TrimSpace(cond), `ContractAccess(`)
	if !ok {
		return nil
	}
	if args, ok = strings.CutSuffix(args, `)`); !ok {
		return nil
	}
	var names []any
	for arg := range strings.SplitSeq(args, `,`) {
		arg = strings.TrimSpace(arg)
		if len(arg) < 3 || arg[0] != '"' || arg[len(arg)-1] != '"' {
			return nil
		}
		name := arg[1 : len(arg)-1]
		for _, c := range name {
			if c != '@' && c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c) {
				return nil
			}
		}
		names = append(names, name)
	}
	return names
}

// GetContractLimit returns the default maximal cost of contract
func (sc *SmartContract) GetContractLimit() (ret int64) {
	// default maximum cost of F
	if len(sc.TxSmart.MaxSum) > 0 {
		sc.TxCost = converter.StrToInt64(sc.TxSmart.MaxSum)
	} else {
		sc.TxCost = syspar.GetMaxCost()
	}
	return sc.TxCost
}

func (sc *SmartContract) GetSignedBy(public []byte) (int64, error) {
	signedBy := sc.TxSmart.KeyID
	if sc.System && sc.TxSmart.SignedBy == 0 {
		return 0, fmt.Errorf("%w: %v", errDelayedContract, `a transaction of the execution without a validator`)
	}
	if sc.TxSmart.SignedBy != 0 {
		var isNode bool
		signedBy = sc.TxSmart.SignedBy
		// A transaction that names a signer other than its own key is a node-signed delayed
		// contract. The transfer transactions carry no contract, so such a signer is refused
		// here: without this a header could name a node and skip the contract rule below.
		if sc.TxContract == nil {
			return 0, fmt.Errorf("%w: %v", errDelayedContract, `signed by another key without a contract`)
		}
		if syspar.IsCandidateNodeMode() {
			return signedBy, nil
		}
		honorNodes := syspar.GetNodes()
		delay := sqldb.DelayedContract{}
		if ok, _ := delay.GetByContract(sc.DbTransaction, sc.TxContract.Name); !ok && !builtinContract[sc.TxContract.Name] {
			return 0, fmt.Errorf("%w: %v", errDelayedContract, sc.TxContract.Name)
		}
		if len(honorNodes) > 0 {
			for _, node := range honorNodes {
				if crypto.Address(node.PublicKey) == signedBy {
					isNode = true
					break
				}
			}
		} else {
			isNode = crypto.Address(syspar.GetNodePubKey()) == signedBy
		}

		if !isNode {
			return 0, errDelayedContract
		}
	} else if len(public) > 0 {
		key, err := crypto.ParseAccountKey(public)
		if err != nil {
			return 0, err
		}
		if key.Address() != sc.TxSmart.KeyID {
			return 0, errDiffKeys
		}
	}
	return signedBy, nil
}

// CallContract calls the contract functions according to the specified flags
func (sc *SmartContract) CallContract(point string) (string, error) {
	var (
		result string
		err    error
	)
	logger := sc.GetLogger()

	retError := func(err error) (string, error) {
		eText := err.Error()
		if !strings.HasPrefix(eText, `{`) && err != script.ErrVMTimeLimit {
			err = script.SetVMError(`panic`, eText)
		}
		return ``, err
	}

	// The signer is checked before the transaction runs (CheckTxSign, called from
	// SmartTransactionParser.Action for every transaction type); a contract body is never
	// entered without it.
	sc.FeeCredits = nil
	needPayment := sc.needPayment()
	if needPayment {
		err = sc.prepareMultiPay()
		if err != nil {
			logger.WithError(err).Error("prepare multi")
			return ``, err
		}
	}

	sc.TxContract.Extend = sc.getExtend()
	if err = sc.AppendStack(sc.TxContract.Name); err != nil {
		logger.WithFields(log.Fields{"type": consts.ContractError, "error": err}).Error("loop in contract")
		return retError(err)
	}
	sc.VM = script.GetVM()

	ctrctExtend := sc.TxContract.Extend
	before := ctrctExtend[script.Extend_txcost].(int64)
	txSizeFuel := syspar.GetSizeFuel() * sc.TxSize / 1024
	ctrctExtend[script.Extend_txcost] = ctrctExtend[script.Extend_txcost].(int64) - txSizeFuel

	_, nameContract := converter.ParseName(sc.TxContract.Name)
	ctrctExtend[script.Extend_original_contract] = nameContract
	ctrctExtend[script.Extend_this_contract] = nameContract

	methods := []string{`conditions`, `action`}
	start := time.Now()
	err = script.RunContractById(sc.VM, int32(sc.TxSmart.ID), methods, sc.TxContract.Extend, sc.Hash)
	if err != nil && sc.GenBlock && syspar.IsBftConsensus() && time.Since(start) >= time.Duration(sc.TimeLimit)*time.Millisecond {
		// the time limit of the proposer stopped the contract, and the validators run it with
		// no limit: the block leaves it out rather than takes it as failed
		return ``, ErrTimeLeft
	}
	if ctrctExtend[script.Extend_txcost].(int64) < 0 {
		sc.TxFuel = before
	} else {
		sc.TxFuel = before - ctrctExtend[script.Extend_txcost].(int64)
	}
	sc.TxUsedCost = decimal.New(sc.TxFuel, 0)

	if err == nil {
		if ctrctExtend[script.Extend_result] != nil {
			result = fmt.Sprint(ctrctExtend[script.Extend_result])
			if !utf8.ValidString(result) {
				result, err = retError(errNotValidUTF)
			}
			if len(result) > 255 {
				result = result[:255] + `...`
			}
		}
	}
lp:
	if err != nil {
		sc.RollBackTx = nil
		if errReset := sc.DbTransaction.ResetSavepoint(point); errReset != nil {
			return retError(errors.Wrap(err, errReset.Error()))
		}
		if needPayment {
			if errPay := sc.payContract(true); errPay != nil {
				sc.RollBackTx = nil
				sc.FeeCredits = nil
				if errRollsp := sc.DbTransaction.RollbackSavepoint(point); errRollsp != nil {
					return retError(errors.Wrap(err, errRollsp.Error()))
				}
				return errors.Wrap(err, errPay.Error()).Error(), nil
			}
			return err.Error(), nil
		}
		// A contract that pays nothing and fails in its body is a failed transaction of the block
		// all the same, with no fee: the failure is a fact of the chain, the hash is spent, and
		// no other validator runs it again later on another state. Only a transaction that fails
		// its checks before the body runs stays out of the block.
		_, err = retError(err)
		sc.Penalty = true
		return err.Error(), nil
	}

	if needPayment {
		if errPay := sc.payContract(false); errPay != nil {
			err = errPay
			goto lp
		}
	}
	return result, nil
}

// registersItself reports whether a key its ecosystem does not know may sign the transaction: only
// its own registration, @1NewUser in ecosystem 1, with the public key in the header (GetSignedBy
// has checked that it is the signer's). Another ecosystem takes its members through its admission:
// a key it does not know signs nothing there.
func registersItself(contract *Contract, ecosystem, signedBy int64, public []byte) bool {
	return contract != nil && contract.Name == NewUserContract && ecosystem == consts.DefaultTokenEcosystem &&
		signedBy == 0 && len(public) > 0
}

// CheckTxSign verifies that the key that signs the transaction is the signer the header names,
// and that the signature holds. It is called before a transaction runs, whatever its type: a
// contract transaction does not reach its contract body and a transfer transaction does not move
// funds until this passes. The key is the one registered for the signer in 1_keys when there is
// one, otherwise the public key in the header for a signer that is still registering.
func (sc *SmartContract) CheckTxSign() error {
	var public []byte
	if len(sc.TxSmart.PublicKey) > 0 && string(sc.TxSmart.PublicKey) != `null` {
		public = sc.TxSmart.PublicKey
	}
	signedBy, err := sc.GetSignedBy(public)
	if err != nil {
		return err
	}

	// A frozen ecosystem (a suspended agency of the federal chain) runs no transaction until ecosystem
	// 1 resumes it
	frozen, err := sqldb.IsFrozen(sc.DbTransaction, sc.TxSmart.EcosystemID)
	if err != nil {
		sc.GetLogger().WithFields(log.Fields{"type": consts.DBError, "error": err}).Log(dbLevel(err), "getting ecosystem")
		return err
	}
	if frozen {
		err = fmt.Errorf(eEcoFrozen, sc.TxSmart.EcosystemID)
		sc.GetLogger().WithFields(log.Fields{"type": consts.AccessDenied, "error": err}).Error("frozen ecosystem")
		return err
	}
	isFound, err := sc.keys.Get(sc.DbTransaction, sc.Key.SetTablePrefix(sc.TxSmart.EcosystemID), signedBy)
	if err != nil {
		sc.GetLogger().WithFields(log.Fields{"type": consts.DBError, "error": err}).Log(dbLevel(err), "getting wallet")
		return err
	}

	if !isFound {
		if !registersItself(sc.TxContract, sc.TxSmart.EcosystemID, sc.TxSmart.SignedBy, public) {
			err = fmt.Errorf(eEcoKeyNotFound, converter.AddressToString(signedBy), sc.TxSmart.EcosystemID)
			sc.GetLogger().WithFields(log.Fields{"type": consts.ContractError, "error": err}).Error("looking for keyid")
			return err
		}
		// $key_id and $account_id are the signer's, as for any other transaction
		sc.Key.ID = signedBy
		sc.Key.AccountID = converter.AddressToString(signedBy)
	}
	if isFound && len(sc.Key.Conditions) > 0 {
		err = fmt.Errorf(eKeyControlled, converter.AddressToString(signedBy))
		sc.GetLogger().WithFields(log.Fields{"type": consts.AccessDenied, "error": err}).Error("signed by an account of contracts")
		return err
	}
	if isFound && sc.Key.Disable() {
		err = fmt.Errorf(eEcoKeyDisable, converter.AddressToString(signedBy), sc.TxSmart.EcosystemID)
		sc.GetLogger().WithFields(log.Fields{"type": consts.ContractError, "error": err}).Error("disable keyid")
		return err
	}
	// a transaction of the execution has no signature: GetSignedBy has checked that it runs a
	// delayed contract as a validator of the chain
	if sc.System {
		return nil
	}
	var registered []byte
	if isFound {
		registered = sc.Key.PublicKey
	}
	key, err := syspar.GetAccountAlgorithms().Signer(registered, public, signedBy, sc.blockTime())
	if err != nil {
		sc.GetLogger().WithFields(log.Fields{"type": consts.CryptoError, "error": err, "key_id": signedBy}).Error("account key of the signer")
		return err
	}
	signature, err := utils.TxSignature(sc.TxSignature)
	if err != nil {
		sc.GetLogger().WithFields(log.Fields{"type": consts.UnmarshallingError, "error": err}).Error("reading tx signature")
		return err
	}
	ok, err := key.Verify(sc.Hash, signature)
	if err != nil || !ok {
		sc.GetLogger().WithFields(log.Fields{"type": consts.InvalidObject, "error": err}).Error("incorrect sign")
		return errIncorrectSign
	}
	sc.SignerKey = key
	return nil
}

// blockTime is the time of the block the transaction is in, in Unix seconds: what the days of
// account_algorithms are compared with. Off the chain (child chains, checks before a block) it is
// the clock.
func (sc *SmartContract) blockTime() int64 {
	if sc.BlockHeader == nil || sc.ChildChain {
		return time.Now().Unix()
	}
	return sc.BlockHeader.Timestamp
}
