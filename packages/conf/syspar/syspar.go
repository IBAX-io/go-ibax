/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package syspar

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/converter"
	"github.com/IBAX-io/go-ibax/packages/storage/sqldb"
	"github.com/IBAX-io/go-ibax/packages/types"

	log "github.com/sirupsen/logrus"
)

const (
	// NumberNodes is the number of nodes
	NumberNodes = `number_of_nodes`
	// FuelRate is the rate
	FuelRate = `fuel_rate`
	// HonorNodes is the list of nodes
	HonorNodes = `honor_nodes`
	// HonorSlotMs is the length in ms of a time slot of a chain of honor nodes: a node makes at
	// most one block in a slot, a whole number of seconds, as the time of a block is in seconds
	HonorSlotMs = `honor_slot_ms`
	// MaxBlockSize is the maximum size of the block
	MaxBlockSize = `max_block_size`
	// MaxTxSize is the maximum size of the transaction
	MaxTxSize = `max_tx_size`
	// MaxForsignSize is the maximum size of the forsign of transaction
	MaxForsignSize = `max_forsign_size`
	// MaxBlockFuel is the maximum fuel of the block
	MaxBlockFuel = `max_fuel_block`
	// MaxTxFuel is the maximum fuel of the transaction
	MaxTxFuel = `max_fuel_tx`
	// MaxTxCount is the maximum count of the transactions
	MaxTxCount = `max_tx_block`
	// MaxBlockGenerationTime is the time limit for block generation (in ms)
	MaxBlockGenerationTime = `max_block_generation_time`
	// MaxColumns is the maximum columns in tables
	MaxColumns = `max_columns`
	// MaxIndexes is the maximum indexes in tables
	MaxIndexes = `max_indexes`
	// MaxBlockUserTx is the maximum number of user's transactions in one block
	MaxBlockUserTx = `max_tx_block_per_user`
	// SizeFuel is the fuel cost of 1024 bytes of the transaction data
	SizeFuel = `price_tx_data`
	// TaxesWallet is the address for taxess
	TaxesWallet = `taxes_wallet`
	// RbBlocks1 rollback from queue_bocks
	RbBlocks1 = `rollback_blocks`
	// HistoryBlocks is the window of blocks whose bodies, rollback records and history the active
	// tables keep
	HistoryBlocks = `history_blocks`
	// BlockReward value of reward, which is chrged on block generation
	BlockReward = "block_reward"
	// IncorrectBlocksPerDay is value of incorrect blocks per day before global ban
	IncorrectBlocksPerDay = `incorrect_blocks_per_day`
	// NodeBanTime is value of ban time for bad nodes (in ms)
	NodeBanTime = `node_ban_time`
	// LocalNodeBanTime is value of local ban time for bad nodes (in ms)
	LocalNodeBanTime = `local_node_ban_time`
	// TaxesSize is the value of the taxes
	TaxesSize = `taxes_size`
	// PriceTxSize is the size of a user's resource in the database
	PriceTxSize = `price_tx_size`
	// PriceCreateRate is new element rate, include table,contract,column,ecosystem,page,menu
	PriceCreateRate = `price_create_rate`
	// Test equals true or 1 if we have a test blockchain
	Test = `test`
	// PrivateBlockchain is value defining blockchain mode
	PrivateBlockchain = `private_blockchain`
	// HonorNodesOnly is 1 on a chain whose blocks only the honor nodes generate: it never
	// enters the candidate node mode. The first block sets it, nothing changes it.
	HonorNodesOnly = `honor_nodes_only`
	// BftConsensus is 1 on a chain whose blocks the validators commit one by one, each by the
	// votes of more than two thirds of them (F18). The first block sets it, nothing changes it.
	BftConsensus = `bft_consensus`

	// CostDefault is the default maximum cost of F
	CostDefault = int64(20000000)

	PriceExec       = "price_exec_"
	AccessExec      = "access_exec_"
	PriceCreateExec = "price_create_exec_"
	PayFreeContract = "pay_free_contract"
	// PlatformParamExecutor is empty while the founder of ecosystem 1 changes the platform
	// parameters; set once, it names the one contract that calls @1UpdatePlatformParam
	PlatformParamExecutor = "platform_param_executor"
	// FeeGrantWriters are the contracts, comma separated, that may write the fee grants and the
	// fee categories (B6 design 4)
	FeeGrantWriters = "fee_grant_writers"
	// EcosystemWalletController is the contract, by its full name, that the conditions of every
	// ecosystem wallet the engine creates name: the one that withdraws from it (B6 design 6.2)
	EcosystemWalletController = "ecosystem_wallet_controller"
)

var (
	cache               = map[string]string{}
	nodes               = make(map[string]*HonorNode)
	nodesByPosition     = make([]*HonorNode, 0)
	fuels               = make(map[int64]string)
	wallets             = make(map[int64]string)
	mutex               = &sync.RWMutex{}
	firstBlockData      *types.FirstBlock
	firstBlockTimestamp int64
	errFirstBlockData   = errors.New("failed to get data of the first block")
	errNodeDisabled     = errors.New("node is disabled")
	nodePubKey          []byte
	nodePrivKey         []byte
	cacheTableColType   = make(map[string]map[string]string)
	runModel            uint8
	accountAlgos        AccountAlgorithmSet
)

func ReadNodeKeys() (err error) {
	var (
		nprivkey []byte
	)
	nprivkey, err = os.ReadFile(filepath.Join(conf.Config.DirPathConf.KeysDir, consts.NodePrivateKeyFilename))
	if err != nil {
		log.WithFields(log.Fields{"type": consts.IOError, "error": err}).Error("reading node private key from file")
		return
	}
	nodePrivKey, err = hex.DecodeString(string(nprivkey))
	if err != nil {
		log.WithFields(log.Fields{"type": consts.ConversionError, "error": err}).Error("decoding node private key from hex")
		return
	}
	nodePubKey, err = crypto.NodePrivateToPublic(nodePrivKey)
	if err != nil {
		log.WithFields(log.Fields{"type": consts.CryptoError, "error": err}).Error("converting node private key to public")
		return
	}
	return
}

func GetSysParCache() map[string]string {
	var cp = make(map[string]string, len(cache))
	for k, v := range cache {
		cp[k] = v
	}
	return cp
}

func GetNodePubKey() []byte {
	return nodePubKey
}

func GetNodePrivKey() []byte {
	return nodePrivKey
}

// SysUpdate reloads/updates values of platform parameters
func SysUpdate(dbTx *sqldb.DbTransaction) error {
	var err error
	platformParameters, err := sqldb.GetAllPlatformParameters(dbTx, nil, nil, nil)
	if err != nil {
		log.WithFields(log.Fields{"type": consts.DBError, "error": err}).Error("getting all platform parameters")
		return err
	}
	mutex.Lock()
	defer mutex.Unlock()
	for _, param := range platformParameters {
		cache[param.Name] = param.Value
	}
	if len(cache[HonorNodes]) > 0 {
		if err = updateNodes(); err != nil {
			return err
		}
	}
	getParams := func(name string) (map[int64]string, error) {
		res := make(map[int64]string)
		if len(cache[name]) > 0 {
			ifuels := make([][]string, 0)
			err = json.Unmarshal([]byte(cache[name]), &ifuels)
			if err != nil {
				log.WithFields(log.Fields{"type": consts.JSONUnmarshallError, "error": err}).Error("unmarshalling params from json")
				return res, err
			}
			for _, item := range ifuels {
				if len(item) < 2 {
					continue
				}
				res[converter.StrToInt64(item[0])] = item[1]
			}
		}
		return res, nil
	}
	fuels, err = getParams(FuelRate)
	wallets, err = getParams(TaxesWallet)
	if err != nil {
		return err
	}
	return updateAccountAlgorithms()
}

// updateAccountAlgorithms reads account_algorithms. A node that cannot verify every algorithm of
// the set stops: it would refuse the transactions of the accounts the other nodes accept.
func updateAccountAlgorithms() error {
	if len(cache[AccountAlgorithms]) == 0 {
		accountAlgos = nil
		return nil
	}
	set, err := ParseAccountAlgorithms(cache[AccountAlgorithms])
	if err != nil {
		log.WithFields(log.Fields{"type": consts.JSONUnmarshallError, "error": err}).Error("reading account algorithms")
		return err
	}
	if err := set.CheckNode(); err != nil {
		log.WithFields(log.Fields{"type": consts.CryptoError, "error": err}).Fatal("this node cannot verify the account algorithms of the network")
	}
	accountAlgos = set
	return nil
}

func updateNodes() (err error) {
	items := make([]*HonorNode, 0)
	if len(cache[HonorNodes]) > 0 {
		err = json.Unmarshal([]byte(cache[HonorNodes]), &items)

		if err != nil {
			log.WithFields(log.Fields{"type": consts.JSONUnmarshallError, "error": err, "v": cache[HonorNodes]}).Error("unmarshalling honor nodes from json")
			return err
		}
	}
	if len(items) > 1 {
		if err = DuplicateHonorNode(items); err != nil {
			return err
		}
	}
	nodes = make(map[string]*HonorNode)
	nodesByPosition = []*HonorNode{}
	for i := 0; i < len(items); i++ {
		nodes[hex.EncodeToString(items[i].PublicKey)] = items[i]

		if !items[i].Stopped {
			nodesByPosition = append(nodesByPosition, items[i])
		}
	}

	return nil
}

// addHonorNodeKeys adds node by keys to list of nodes
func addHonorNodeKeys(publicKey []byte) {
	nodesByPosition = append(nodesByPosition, &HonorNode{
		PublicKey: publicKey,
	})
}

func GetNodes() []HonorNode {
	mutex.RLock()
	defer mutex.RUnlock()

	result := make([]HonorNode, 0, len(nodesByPosition))
	for _, node := range nodesByPosition {
		result = append(result, *node)
	}

	return result
}

func GetThisNodePosition() (int64, error) {
	return GetNodePositionByPublicKey(GetNodePubKey())
}

func GetHonorNodeType() bool {
	d, err := GetNodePositionByPublicKey(GetNodePubKey())
	if err == nil {
		return true
	}
	if d == 0 && err != nil {
		return false
	}
	return false
}

// GetNodePositionByPublicKey is returning node position by key id
func GetNodePositionByPublicKey(publicKey []byte) (int64, error) {
	mutex.RLock()
	defer mutex.RUnlock()

	for i, item := range nodesByPosition {
		if item.Stopped {
			if bytes.Equal(item.PublicKey, publicKey) {
				return 0, errNodeDisabled
			}
			continue
		}

		if bytes.Equal(item.PublicKey, publicKey) {
			return int64(i), nil
		}
	}

	return 0, fmt.Errorf("incorrect public key")
}

// GetCountOfActiveNodes is count of nodes with stopped = false
func GetCountOfActiveNodes() int64 {
	return int64(len(nodesByPosition))
}

// GetNumberOfNodes is count number of nodes
func GetNumberOfNodes() int64 {
	return int64(len(nodesByPosition))
}

func GetNumberOfNodesFromDB(transaction *sqldb.DbTransaction) int64 {
	var bk sqldb.BlockChain
	f, err := bk.GetMaxBlock()
	if err != nil || !f {
		return 1
	}
	if bk.ConsensusMode == consts.CandidateNodeMode {
		var candidate sqldb.CandidateNode
		var total int64
		pledgeAmount, err := sqldb.GetPledgeAmount()
		if err != nil {
			return 1
		}
		err = sqldb.GetDB(transaction).Table(candidate.TableName()).Where("deleted = 0 AND earnest_total >= ?", pledgeAmount).Limit(SysInt(NumberNodes)).Count(&total).Error
		if err != nil {
			return 1
		}
		if total < 1 {
			total = 1
		}
		return total
	}
	sp := &sqldb.PlatformParameter{}
	sp.GetTransaction(transaction, HonorNodes)
	var honorNodes []map[string]any
	if len(sp.Value) > 0 {
		if err := json.Unmarshal([]byte(sp.Value), &honorNodes); err != nil {
			log.WithFields(log.Fields{"type": consts.JSONUnmarshallError, "error": err, "value": sp.Value}).Error("unmarshalling honor nodes from JSON")
		}
	}
	if len(honorNodes) == 0 {
		return 1
	}
	return int64(len(honorNodes))
}

// GetNodeByPosition is retrieving node by position
func GetNodeByPosition(position int64) (*HonorNode, error) {
	mutex.RLock()
	defer mutex.RUnlock()
	if int64(len(nodesByPosition)) <= position {
		return nil, fmt.Errorf("incorrect position")
	}
	return nodesByPosition[position], nil
}

func GetNodeByHost(host string) (HonorNode, error) {
	mutex.RLock()
	defer mutex.RUnlock()
	for _, n := range nodes {
		if n.TCPAddress == host {
			return *n, nil
		}
	}

	return HonorNode{}, fmt.Errorf("incorrect host")
}

// GetNodeHostByPosition is retrieving node host by position
func GetNodeHostByPosition(position int64) (string, error) {
	mutex.RLock()
	defer mutex.RUnlock()
	if IsCandidateNodeMode() {
		candidateNode := &sqldb.CandidateNode{}
		err := candidateNode.GetCandidateNodeById(position)
		if err != nil {
			return "", err
		}
		nodePublicKey, err := hex.DecodeString(candidateNode.NodePubKey)
		if err != nil {
			return "", err
		}
		nodePublicKey = crypto.CutPub(nodePublicKey)

		return candidateNode.TcpAddress, nil
	}

	nodeData, err := GetNodeByPosition(position)
	if err != nil {
		return "", err
	}
	return nodeData.TCPAddress, nil
}

// GetNodePublicKeyByPosition is retrieving node public key by position
func GetNodePublicKeyByPosition(position int64) ([]byte, error) {
	mutex.RLock()
	defer mutex.RUnlock()
	if IsCandidateNodeMode() {
		candidateNode := &sqldb.CandidateNode{}
		err := candidateNode.GetCandidateNodeById(position)
		if err != nil {
			return nil, err
		}
		nodePublicKey, err := hex.DecodeString(candidateNode.NodePubKey)
		if err != nil {
			return nil, err
		}
		nodePublicKey = crypto.CutPub(nodePublicKey)

		return nodePublicKey, nil
	}
	if int64(len(nodesByPosition)) <= position {
		return nil, fmt.Errorf("incorrect position")
	}
	nodeData, err := GetNodeByPosition(position)
	if err != nil {
		return nil, err
	}

	return nodeData.PublicKey, nil
}

// SysInt64 is converting sys string to int64
func SysInt64(name string) int64 {
	return converter.StrToInt64(SysString(name))
}

// SysInt is converting sys string to int
func SysInt(name string) int {
	return converter.StrToInt(SysString(name))
}

// GetSizeFuel is returns fuel size
func GetSizeFuel() int64 {
	return SysInt64(SizeFuel)
}

// GetFuelRate is returning fuel rate
func GetFuelRate(ecosystem int64) string {
	mutex.RLock()
	defer mutex.RUnlock()
	if ret, ok := fuels[ecosystem]; ok {
		return ret
	}
	return ``
}

// HasFuelRate is returns fuels exist
func HasFuelRate(ecosystem int64) (string, bool) {
	mutex.RLock()
	defer mutex.RUnlock()
	if ret, ok := fuels[ecosystem]; ok {
		return ret, ok
	}
	return "", false
}

// GetTaxesWallet is returns taxes wallet
func GetTaxesWallet(ecosystem int64) string {
	mutex.RLock()
	defer mutex.RUnlock()
	if ret, ok := wallets[ecosystem]; ok {
		return ret
	}
	return ``
}

// HasTaxesWallet is returns taxes exist
func HasTaxesWallet(ecosystem int64) (string, bool) {
	mutex.RLock()
	defer mutex.RUnlock()
	if ret, ok := wallets[ecosystem]; ok {
		return ret, ok
	}
	return "", false
}

// GetMaxBlockSize is returns max block size
func GetMaxBlockSize() int64 {
	return converter.StrToInt64(SysString(MaxBlockSize))
}

// GetMaxBlockFuel is returns max block fuel
func GetMaxBlockFuel() int64 {
	return converter.StrToInt64(SysString(MaxBlockFuel))
}

// GetMaxTxFuel is returns max tx fuel
func GetMaxTxFuel() int64 {
	return converter.StrToInt64(SysString(MaxTxFuel))
}

// GetMaxBlockGenerationTime is returns max block generation time (in ms)
func GetMaxBlockGenerationTime() int64 {
	return converter.StrToInt64(SysString(MaxBlockGenerationTime))
}

// GetHonorSlot is the length of a time slot of a chain of honor nodes, honor_slot_ms
func GetHonorSlot() time.Duration {
	return time.Millisecond * time.Duration(converter.StrToInt64(SysString(HonorSlotMs)))
}

// GetMaxTxSize is returns max tx size
func GetMaxTxSize() int64 {
	return converter.StrToInt64(SysString(MaxTxSize))
}

// GetMaxTxTextSize is returns max tx text size
func GetMaxForsignSize() int64 {
	return converter.StrToInt64(SysString(MaxForsignSize))
}

// GetMaxTxCount is returns max tx count
func GetMaxTxCount() int {
	return converter.StrToInt(SysString(MaxTxCount))
}

// GetMaxColumns is returns max columns
func GetMaxColumns() int {
	return converter.StrToInt(SysString(MaxColumns))
}

// GetMaxIndexes is returns max indexes
func GetMaxIndexes() int {
	return converter.StrToInt(SysString(MaxIndexes))
}

// GetMaxBlockUserTx is returns max tx block user
func GetMaxBlockUserTx() int {
	return converter.StrToInt(SysString(MaxBlockUserTx))
}

func IsTestMode() bool {
	return SysString(Test) == `true` || SysString(Test) == `1`
}

func GetIncorrectBlocksPerDay() int {
	return converter.StrToInt(SysString(IncorrectBlocksPerDay))
}

func GetNodeBanTime() time.Duration {
	return time.Millisecond * time.Duration(converter.StrToInt64(SysString(NodeBanTime)))
}

func GetLocalNodeBanTime() time.Duration {
	return time.Millisecond * time.Duration(converter.StrToInt64(SysString(LocalNodeBanTime)))
}

// GetDefaultRemoteHosts returns array of hostnames excluding myself
func GetDefaultRemoteHosts() []string {
	ret := make([]string, 0)

	mutex.RLock()
	defer mutex.RUnlock()

	nodeKey := hex.EncodeToString(GetNodePubKey())
	for pubKey, item := range nodes {
		if pubKey != nodeKey && !item.Stopped {
			ret = append(ret, item.TCPAddress)
		}
	}
	if len(ret) == 0 && len(conf.Config.BootNodes.NodesAddr) > 0 {
		ret = append(ret, conf.Config.BootNodes.NodesAddr[0])
	}
	return ret
}

// GetNodeTCPAddress is the TCP address of the honor node of the public key, if one has it
func GetNodeTCPAddress(publicKey []byte) (string, bool) {
	mutex.RLock()
	defer mutex.RUnlock()
	item, ok := nodes[hex.EncodeToString(publicKey)]
	if !ok {
		return "", false
	}
	return item.TCPAddress, true
}

// GetRemoteHosts returns array of hostnames excluding myself
func GetRemoteHosts() []string {
	ret := make([]string, 0)

	mutex.RLock()
	defer mutex.RUnlock()

	nodeKey := hex.EncodeToString(GetNodePubKey())
	for pubKey, item := range nodes {
		if pubKey != nodeKey && !item.Stopped {
			ret = append(ret, item.TCPAddress)
		}
	}
	return ret
}

// SysString returns string value of the system parameter
func SysString(name string) string {
	mutex.RLock()
	ret := cache[name]
	mutex.RUnlock()
	return ret
}

// IsFeeGrantWriter tells whether fee_grant_writers names the contract
func IsFeeGrantWriter(contract string) bool {
	if contract == "" {
		return false
	}
	for name := range strings.SplitSeq(SysString(FeeGrantWriters), ",") {
		if strings.TrimSpace(name) == contract {
			return true
		}
	}
	return false
}

// GetRbBlocks1 is returns RbBlocks1
func GetRbBlocks1() int64 {
	return SysInt64(RbBlocks1)
}

// DefaultHistoryBlocks is the window of history_blocks of a chain that does not set it
const DefaultHistoryBlocks = 10000

// GetHistoryBlocks is the window of blocks the active tables keep
func GetHistoryBlocks() int64 {
	if v := SysInt64(HistoryBlocks); v > 0 {
		return v
	}
	return DefaultHistoryBlocks
}

// HasSys returns boolean whether this system parameter exists
func HasSys(name string) bool {
	mutex.RLock()
	_, ok := cache[name]
	mutex.RUnlock()
	return ok
}

func SetFirstBlockTimestamp(data int64) {
	mutex.Lock()
	defer mutex.Unlock()
	firstBlockTimestamp = data
}

// SetFirstBlockData sets data of first block to global variable
func SetFirstBlockData(data *types.FirstBlock) {
	mutex.Lock()
	defer mutex.Unlock()

	firstBlockData = data

	// If list of nodes is empty, then used node from the first block
	if len(nodesByPosition) == 0 {
		addHonorNodeKeys(firstBlockData.NodePublicKey)

		nodesByPosition = []*HonorNode{{
			PublicKey: firstBlockData.NodePublicKey,
			Stopped:   false,
		}}
	}
}

func GetFirstBlockTimestamp() int64 {
	mutex.RLock()
	defer mutex.RUnlock()

	return firstBlockTimestamp
}

// GetFirstBlockData gets data of first block from global variable
func GetFirstBlockData() (*types.FirstBlock, error) {
	mutex.RLock()
	defer mutex.RUnlock()

	if firstBlockData == nil {
		return nil, errFirstBlockData
	}

	return firstBlockData, nil
}

// IsBftConsensus reports whether the validators commit the blocks of the chain by the BFT
// consensus. The first block fixes it: the node reads it from the data of the first block, which
// no transaction changes, and not from the platform parameter, which only shows it.
func IsBftConsensus() bool {
	mutex.RLock()
	defer mutex.RUnlock()
	return firstBlockData != nil && firstBlockData.BftConsensus == 1
}

// SnapshotHeights is the interval of the snapshots of the state of a chain of the BFT consensus
// and the delay after a snapshot at which a block carries its state hash, as the first block
// fixes them; 0, 0 on another chain
func SnapshotHeights() (interval, delay int64) {
	mutex.RLock()
	defer mutex.RUnlock()
	if firstBlockData == nil || firstBlockData.BftConsensus != 1 {
		return 0, 0
	}
	return int64(firstBlockData.SnapshotInterval), int64(firstBlockData.SnapshotDelay)
}

// IsHonorNodesOnly reports whether only the honor nodes generate the blocks of the chain. The
// first block fixes it, as it fixes IsBftConsensus: the node reads it from the data of the first
// block and not from the platform parameter, which only shows it.
func IsHonorNodesOnly() bool {
	mutex.RLock()
	defer mutex.RUnlock()
	return firstBlockData != nil && firstBlockData.HonorNodesOnly == 1
}

// IsPrivateBlockchain returns the value of private_blockchain system parameter or true
func IsPrivateBlockchain() bool {
	par := SysString(PrivateBlockchain)
	return len(par) > 0 && par != `0` && par != `false`
}

func GetMaxCost() int64 {
	cost := GetMaxTxFuel()
	if cost == 0 {
		cost = CostDefault
	}
	return cost
}

func GetAccessExec(s string) string {
	return SysString(AccessExec + s)
}

// GetPriceExec returns the price of an extended function by the name of its parameter, PriceExec and
// the name of the function in snake case
func GetPriceExec(param string) (price int64, ok bool) {
	mutex.RLock()
	value, ok := cache[param]
	mutex.RUnlock()
	if ok {
		price = converter.StrToInt64(value)
	}
	return
}

func GetPriceCreateExec(s string) (price int64) {
	if ok := HasSys(PriceCreateExec + s); !ok {
		return
	}
	price = SysInt64(PriceCreateExec + s)
	return
}

// SysTableColType reloads the data types of the ecosystem table columns whose values the query
// builder treats apart: bytea, date and time
func SysTableColType(dbTx *sqldb.DbTransaction) error {
	rows, err := dbTx.GetAllTransaction(`
		SELECT table_name,column_name,data_type
		FROM information_schema.columns Where table_schema = current_schema() AND table_name ~ '[\d]'
		AND (data_type = 'bytea' OR data_type = 'date' OR data_type LIKE 'time%') ORDER BY ordinal_position ASC;`, -1)
	if err != nil {
		return err
	}
	colTypes := make(map[string]map[string]string)
	for _, row := range rows {
		table := row["table_name"]
		if colTypes[table] == nil {
			colTypes[table] = make(map[string]string)
		}
		colTypes[table][row["column_name"]] = row["data_type"]
	}
	SetTableColType(colTypes)
	return nil
}

// colTypeVersion counts the replacements of the data types of the columns: what is made of them,
// such as the statements of a shape, is made again when it changed. SetTableColType is its only
// writer
var colTypeVersion atomic.Uint64

// SetTableColType replaces the data types of the columns, by table and column. The version
// advances after the types are replaced, so that what is made of the new types with the version
// before is made again
func SetTableColType(colTypes map[string]map[string]string) {
	mutex.Lock()
	defer mutex.Unlock()
	cacheTableColType = colTypes
	colTypeVersion.Add(1)
}

// ColTypeVersion is the version of the data types of the columns, which SetTableColType advances
func ColTypeVersion() uint64 {
	return colTypeVersion.Load()
}

// GetTableColType returns the data types SysTableColType loaded, by table and column
func GetTableColType() map[string]map[string]string {
	mutex.RLock()
	defer mutex.RUnlock()
	return cacheTableColType
}

// ColumnDataType returns the data type of a bytea, date or time column, empty for any other column
func ColumnDataType(table, column string) string {
	return GetTableColType()[table][column]
}

func IsByteColumn(table, column string) bool {
	return ColumnDataType(table, column) == "bytea"
}

func SetRunModel(setVal uint8) {
	runModel = setVal
}

// IsHonorNodeMode reports whether the honor nodes generate the blocks. A chain of honor nodes
// only is in this mode whatever its tables hold: its first block fixes it.
func IsHonorNodeMode() bool {
	return runModel == consts.HonorNodeMode || IsHonorNodesOnly()
}

// IsCandidateNodeMode reports whether the candidate nodes generate the blocks. A chain of honor
// nodes only, as any chain of the BFT consensus, never is: its first block fixes it.
func IsCandidateNodeMode() bool {
	return runModel == consts.CandidateNodeMode && !IsHonorNodesOnly()
}

// GetCandidateNodes returns the candidate nodes that generate the blocks, none on a chain of
// honor nodes only whatever its tables hold: its first block fixes it, not the platform
// parameter, which only shows it.
func GetCandidateNodes() (sqldb.CandidateNodes, error) {
	if IsHonorNodesOnly() {
		return nil, nil
	}
	return sqldb.GetCandidateNode(SysInt(NumberNodes))
}
