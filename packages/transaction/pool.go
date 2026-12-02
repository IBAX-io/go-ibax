/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package transaction

import (
	"bytes"
	"errors"
	"math"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/google/btree"
	"github.com/shopspring/decimal"
	log "github.com/sirupsen/logrus"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf"
	"github.com/IBAX-io/go-ibax/packages/conf/syspar"
	"github.com/IBAX-io/go-ibax/packages/consts"
	"github.com/IBAX-io/go-ibax/packages/faults"
	"github.com/IBAX-io/go-ibax/packages/metrics"
	"github.com/IBAX-io/go-ibax/packages/smart"
	"github.com/IBAX-io/go-ibax/packages/types"
)

// Rate orders the transactions of the pool: a lower rate goes into a block first
type Rate int8

const (
	// RateOnBlock is a transaction the node makes for the next block
	RateOnBlock Rate = iota + 1
	// RateClient is a transaction a client or another node sent
	RateClient
	// RateStopNetwork is the transaction that stops the network
	RateStopNetwork
)

const (
	defaultPoolCount    = 100000
	defaultPoolBytes    = 256 << 20
	defaultPerKey       = 4096
	defaultReserveCount = 1024
	defaultReserveBytes = 16 << 20
	defaultBadMinutes   = 60
)

var (
	// ErrPoolFull refuses a transaction the pool has no room for: the client sends it again later
	ErrPoolFull = errors.New("the transaction pool of the node is full, send the transaction again later")
	// ErrPoolKeyFull refuses a transaction of an account that has MaxPerKey in the pool
	ErrPoolKeyFull = errors.New("the account has as many transactions as it may in the pool of the node, send the transaction again once a block takes some")
	// ErrKeyBanned refuses a transaction of an account the node banned for its bad transactions
	ErrKeyBanned = errors.New("the account is banned for its bad transactions")
)

// The status of a transaction the pool took out to make room
const (
	statusExpired = "the transaction is too old for a block"
	statusEvicted = "the pool of the node was full of transactions before it in the order of the blocks, send the transaction again with a higher expedite"
)

// Pending is a transaction the pool hands to a block
type Pending struct {
	Tx   *Transaction
	Data []byte
	Rate Rate
}

type poolEntry struct {
	hash     []byte
	data     []byte
	tx       *Transaction // parsed, until the pool hands it out
	rate     Rate
	expedite decimal.Decimal
	time     int64
	seq      uint64
	sent     bool
	key      int64
	signed   int64
	reserved bool   // a transaction of the node or an evidence of a validator, in the reserve
	funds    *funds // what it holds of a balance, nil if none
}

type badStatus struct {
	Refusal
	at time.Time
}

// Refusal is why the pool refused a transaction or took it out. Retry tells the node did for its
// room, not for the transaction: the pool takes the same transaction sent again once a block
// takes some of its transactions.
type Refusal struct {
	Msg   string
	Retry bool
}

// Pool holds in memory the transactions of the blocks to come, verified and checked, in the order
// they go into a block: by rate, by expedite descending, by time. A transaction leaves it when the
// block of the transaction is committed, when it is found bad, or when it is taken out to make
// room, whose status the pool answers for conf TxPool.BadMinutes. The pool of a node that restarts
// is empty: the clients send again what no block took.
//
// The transactions of clients and other nodes fill conf TxPool.MaxCount and MaxBytes, MaxPerKey of
// an account at most, each with the funds a block takes of it beyond those the others of its
// account hold. The transactions the node makes and the evidences validators sign go into a
// reserve beyond, ReserveCount and ReserveBytes, which no transaction of a client takes.
type Pool struct {
	mu      sync.Mutex
	entries map[string]*poolEntry
	bytes   int64
	seq     uint64
	bad     map[string]badStatus
	pruned  time.Time
	// the transactions of the reserve and their bytes, of entries and bytes
	reserved      int
	reservedBytes int64
	perKey        map[int64]int // the transactions of clients and other nodes of each account
	expired       int64         // the second the pool last took out the transactions too old
	// order is the entries in the order of the blocks, and unsent those not sent to the other
	// nodes: a block, the gossip and a full pool take the first or the last in log n
	order, unsent *btree.BTreeG[*poolEntry]
	// what the transactions hold of each balance
	held map[fundsBucket]decimal.Decimal
	// commits counts the removals of committed transactions, admitting is the admissions running
	// by the count when each started, and recent is the hashes each removal took out while one
	// ran: an admission checks its transactions against the blocks before it takes the lock, so
	// a block committed in between found none of them in the pool to take out, and the
	// admission must not put them in after it
	commits   uint64
	admitting map[uint64]int
	recent    []removal
}

// removal is the hashes of committed transactions the pool took out at a count of commits
type removal struct {
	commit uint64
	hashes map[string]bool
}

// TxPool is the pool of the node
var TxPool = NewPool()

// NewPool is an empty pool
func NewPool() *Pool {
	return &Pool{entries: make(map[string]*poolEntry), bad: make(map[string]badStatus), perKey: make(map[int64]int), held: make(map[fundsBucket]decimal.Decimal),
		admitting: make(map[uint64]int), order: btree.NewG(32, before), unsent: btree.NewG(32, before)}
}

func maxPoolCount() int {
	if n := conf.Config.TxPool.MaxCount; n > 0 {
		return n
	}
	return defaultPoolCount
}

func maxPoolBytes() int64 {
	if n := conf.Config.TxPool.MaxBytes; n > 0 {
		return n
	}
	return defaultPoolBytes
}

func maxPerKey() int {
	if n := conf.Config.TxPool.MaxPerKey; n > 0 {
		return n
	}
	return defaultPerKey
}

func reserveCount() int {
	if n := conf.Config.TxPool.ReserveCount; n > 0 {
		return n
	}
	return defaultReserveCount
}

func reserveBytes() int64 {
	if n := conf.Config.TxPool.ReserveBytes; n > 0 {
		return n
	}
	return defaultReserveBytes
}

func badRetention() time.Duration {
	if n := conf.Config.TxPool.BadMinutes; n > 0 {
		return time.Duration(n) * time.Minute
	}
	return defaultBadMinutes * time.Minute
}

// VerifyAll verifies the transactions in parallel, each error at the index of its transaction
func VerifyAll(txs []*Transaction) []error {
	errs := make([]error, len(txs))
	workers := min(runtime.GOMAXPROCS(0), len(txs))
	var wg sync.WaitGroup
	next := make(chan int)
	for range workers {
		wg.Go(func() {
			for i := range next {
				errs[i] = txs[i].Verify()
			}
		})
	}
	for i := range txs {
		next <- i
	}
	close(next)
	wg.Wait()
	return errs
}

// Stored is each transaction of the hashes in the form a block stores it, compressed, nil for one
// the pool does not have: a validator fills in the block of a compact proposal with them
func (p *Pool) Stored(hashes [][]byte) [][]byte {
	data := make([][]byte, len(hashes))
	p.mu.Lock()
	for i, h := range hashes {
		if e, ok := p.entries[string(h)]; ok {
			data[i] = e.data
		}
	}
	p.mu.Unlock()
	stored := make([][]byte, len(hashes))
	workers := min(runtime.GOMAXPROCS(0), len(hashes))
	var wg sync.WaitGroup
	next := make(chan int)
	for range workers {
		wg.Go(func() {
			for i := range next {
				stored[i] = types.DoZlibCompress(data[i])
			}
		})
	}
	for i, d := range data {
		if d != nil {
			next <- i
		}
	}
	close(next)
	wg.Wait()
	return stored
}

// Raw is the bodies of the transactions of the hashes the pool holds, as they were sent, nil for
// those it does not hold
func (p *Pool) Raw(hashes [][]byte) [][]byte {
	data := make([][]byte, len(hashes))
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, h := range hashes {
		if e, ok := p.entries[string(h)]; ok {
			data[i] = e.data
		}
	}
	return data
}

// Admit puts the transactions in the pool once Check takes them, each error at the index of its
// transaction. A transaction the pool holds is taken again as it is. A transaction Check refuses
// is bad; take refuses the others it has no room or no funds for.
func (p *Pool) Admit(txs []*Transaction, rate Rate) []error { return p.admit(txs, rate, false) }

// admit is Admit; sent marks the transactions it takes as sent to the other nodes
func (p *Pool) admit(txs []*Transaction, rate Rate, sent bool) []error {
	errs := make([]error, len(txs))
	fresh := make([]*Transaction, 0, len(txs))
	index := make([]int, 0, len(txs))
	p.mu.Lock()
	for i, t := range txs {
		if _, ok := p.entries[string(t.Hash())]; !ok {
			fresh = append(fresh, t)
			index = append(index, i)
		}
	}
	start := p.commits
	p.admitting[start]++
	p.mu.Unlock()
	// the window of the signed times is of the clock of the node, as the times of its blocks
	now := faults.Now().Unix()
	checked := CheckBatch(fresh, now)
	fund, l := make([]*funds, len(fresh)), newBatchLedger()
	for j, t := range fresh {
		if checked[j] == nil && !p.reservedTx(t, rate) {
			if checked[j] = checkSigner(t, l); checked[j] == nil {
				fund[j], checked[j] = fundsOf(t, l)
			}
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.admitted(start)
	for j, t := range fresh {
		i, h := index[j], string(t.Hash())
		if err := checked[j]; err == nil && p.removedSince(start, h) {
			// a block took it after CheckBatch read the blocks: it is done, not bad
			checked[j] = ErrDuplicatedTx
		}
		if err := checked[j]; err != nil {
			errs[i] = err
			bad, ban := refusal(err)
			if ban {
				BadTxForBan(t.KeyID())
			}
			if bad {
				p.setBad(h, err.Error(), false)
			}
			continue
		}
		if _, ok := p.entries[h]; ok {
			continue
		}
		errs[i] = p.take(t, rate, now, fund[j])
		if errs[i] == nil && sent {
			p.markSent(h)
		}
	}
	p.gauge()
	return errs
}

// removedSince reports whether a removal of committed transactions after the count start took
// out the hash
func (p *Pool) removedSince(start uint64, h string) bool {
	for _, r := range p.recent {
		if r.commit > start && r.hashes[h] {
			return true
		}
	}
	return false
}

// admitted ends an admission that started at the count start, and drops the removals no running
// admission needs: those at or before the earliest start
func (p *Pool) admitted(start uint64) {
	if p.admitting[start]--; p.admitting[start] <= 0 {
		delete(p.admitting, start)
	}
	if len(p.admitting) == 0 {
		p.recent = nil
		return
	}
	earliest := uint64(math.MaxUint64)
	for s := range p.admitting {
		earliest = min(earliest, s)
	}
	p.recent = slices.DeleteFunc(p.recent, func(r removal) bool { return r.commit <= earliest })
}

// take places a transaction. The status of one it refuses is the refusal, until the pool takes
// it, but for a full pool, which the client is answered with.
func (p *Pool) take(t *Transaction, rate Rate, now int64, f *funds) error {
	err := p.place(t, rate, now, f)
	if err != nil && !errors.Is(err, ErrPoolFull) {
		p.setBad(string(t.Hash()), err.Error(), errors.Is(err, ErrPoolKeyFull))
	}
	return err
}

// place puts a transaction in the pool, or refuses it. A transaction of the node or an evidence of
// a validator goes into the reserve. One of a client or another node is refused when the node
// banned its account, the account has MaxPerKey in the pool, or the balance it draws on has not
// its funds beyond those the transactions in the pool hold. When the pool is full, the
// transactions too old for a block leave it, then the last in the order of the blocks, if the
// transaction comes before them: a flood of transactions takes out none that come before it, as
// a higher expedite does.
func (p *Pool) place(t *Transaction, rate Rate, now int64, f *funds) error {
	size := len(t.FullData)
	if p.reservedTx(t, rate) {
		if p.reserved >= reserveCount() || p.reservedBytes+int64(size) > reserveBytes() {
			return ErrPoolFull
		}
		p.put(t, rate, false, nil)
		return nil
	}
	key := t.KeyID()
	if IsKeyBanned(key) {
		return ErrKeyBanned
	}
	if p.perKey[key] >= maxPerKey() {
		return ErrPoolKeyFull
	}
	if !p.hold(f) {
		return ErrPoolNoFunds
	}
	if !p.fits(size) {
		p.expire(now)
	}
	if !p.fits(size) && !p.evict(t, size) {
		return ErrPoolFull
	}
	p.put(t, rate, false, f)
	return nil
}

// honorNodes are the nodes whose evidences go into the reserve
var honorNodes = syspar.GetNodes

// reservedTx reports whether the transaction goes into the reserve: the node made it, it stops the
// network, or it is an evidence a validator signed with the key of its node, as the evidences of
// other validators come
func (p *Pool) reservedTx(t *Transaction, rate Rate) bool {
	if rate != RateClient || t.Type() == types.StopNetworkTxType {
		return true
	}
	if !t.IsSmartContract() {
		return false
	}
	sc := t.SmartContract()
	if sc.TxContract == nil || sc.TxContract.Name != smart.BftEvidenceContract || sc.TxSmart.SignedBy == 0 {
		return false
	}
	for _, node := range honorNodes() {
		if crypto.Address(node.PublicKey) == sc.TxSmart.SignedBy {
			return bytes.Equal(crypto.NodeAccountKey(node.PublicKey).Bytes(), sc.TxSmart.PublicKey)
		}
	}
	return false
}

// expire takes out, once a second at most, the transactions of clients and other nodes too old
// for a block
func (p *Pool) expire(now int64) {
	if p.expired == now {
		return
	}
	p.expired = now
	for h, e := range p.entries {
		if !e.reserved && e.signed < now-consts.MaxTxBack {
			p.remove(h)
			p.setBad(h, statusExpired, false)
		}
	}
}

// evict takes out the last transactions of clients and other nodes in the order of the blocks, all
// after the transaction, to make room for size bytes of it, and reports whether it did. It takes
// out none when it cannot make the room.
func (p *Pool) evict(t *Transaction, size int) bool {
	next := &poolEntry{rate: RateClient, expedite: t.Expedite(), time: t.Timestamp(), seq: p.seq + 1}
	count, room := len(p.entries)-p.reserved, maxPoolBytes()-(p.bytes-p.reservedBytes)
	var out []*poolEntry
	fits := false
	p.order.Descend(func(e *poolEntry) bool {
		if e.reserved {
			return true
		}
		if !before(next, e) {
			return false
		}
		out = append(out, e)
		count--
		room += int64(len(e.data))
		fits = count < maxPoolCount() && int64(size) <= room
		return !fits
	})
	if !fits {
		return false
	}
	for _, e := range out {
		h := string(e.hash)
		p.remove(h)
		p.setBad(h, statusEvicted, true)
	}
	return true
}

// Restore puts back the transactions of a block rolled back, beyond the bounds of the pool: the
// other nodes have them, and no client sends them again. The block ran them, so Take parses them
// again.
func (p *Pool) Restore(txs []*Transaction) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range txs {
		for _, r := range p.recent {
			delete(r.hashes, string(t.Hash()))
		}
		if _, ok := p.entries[string(t.Hash())]; !ok {
			p.put(t, RateClient, true, nil)
			p.entries[string(t.Hash())].tx = nil
		}
	}
	p.gauge()
}

// fits reports whether the pool has room for one more transaction of a client or another node of
// size bytes
func (p *Pool) fits(size int) bool {
	return len(p.entries)-p.reserved < maxPoolCount() && p.bytes-p.reservedBytes+int64(size) <= maxPoolBytes()
}

func (p *Pool) put(t *Transaction, rate Rate, sent bool, f *funds) {
	reserved := p.reservedTx(t, rate)
	if t.Type() == types.StopNetworkTxType {
		rate = RateStopNetwork
	}
	p.seq++
	h := string(t.Hash())
	e := &poolEntry{
		hash: t.Hash(), data: t.FullData, tx: t, rate: rate, expedite: t.Expedite(), time: t.Timestamp(), seq: p.seq, sent: sent,
		key: t.KeyID(), signed: t.SignedTime(), reserved: reserved,
	}
	if !reserved && f != nil {
		e.funds = f
		p.held[f.bucket] = p.held[f.bucket].Add(f.amount)
	}
	p.entries[h] = e
	p.order.ReplaceOrInsert(e)
	if !sent {
		p.unsent.ReplaceOrInsert(e)
	}
	p.bytes += int64(len(t.FullData))
	if reserved {
		p.reserved++
		p.reservedBytes += int64(len(t.FullData))
	} else {
		p.perKey[e.key]++
	}
	delete(p.bad, h)
}

func (p *Pool) remove(h string) {
	e, ok := p.entries[h]
	if !ok {
		return
	}
	p.bytes -= int64(len(e.data))
	delete(p.entries, h)
	p.order.Delete(e)
	if !e.sent {
		p.unsent.Delete(e)
	}
	if e.reserved {
		p.reserved--
		p.reservedBytes -= int64(len(e.data))
		return
	}
	if p.perKey[e.key]--; p.perKey[e.key] <= 0 {
		delete(p.perKey, e.key)
	}
	if f := e.funds; f != nil {
		if p.held[f.bucket] = p.held[f.bucket].Sub(f.amount); !p.held[f.bucket].IsPositive() {
			delete(p.held, f.bucket)
		}
	}
}

func (p *Pool) gauge() {
	metrics.TxPool.WithLabelValues("count").Set(float64(len(p.entries)))
	metrics.TxPool.WithLabelValues("bytes").Set(float64(p.bytes))
}

// first is the first limit entries of the tree, all for a limit of 0 or less
func first(t *btree.BTreeG[*poolEntry], limit int) []*poolEntry {
	n := t.Len()
	if limit > 0 && limit < n {
		n = limit
	}
	list := make([]*poolEntry, 0, n)
	t.Ascend(func(e *poolEntry) bool {
		list = append(list, e)
		return len(list) < n
	})
	return list
}

// before reports whether a goes into a block before b
func before(a, b *poolEntry) bool {
	if a.rate != b.rate {
		return a.rate < b.rate
	}
	if c := cmpExpedite(a.expedite, b.expedite); c != 0 {
		return c > 0
	}
	if a.time != b.time {
		return a.time < b.time
	}
	return a.seq < b.seq
}

// cmpExpedite compares two expedites; most are zero, which it compares without allocating
func cmpExpedite(a, b decimal.Decimal) int {
	sa, sb := a.Sign(), b.Sign()
	if sa != sb || sa == 0 {
		return sa - sb
	}
	return a.Cmp(b)
}

// Take is the first limit transactions in the order of the blocks, parsed. They stay in the pool
// until their block is committed; a transaction is handed out parsed once, and parsed again after,
// as a block that runs it changes it.
func (p *Pool) Take(limit int) []*Pending {
	p.mu.Lock()
	list := first(p.order, limit)
	out := make([]*Pending, 0, len(list))
	for _, e := range list {
		out = append(out, &Pending{Tx: e.tx, Data: e.data, Rate: e.rate})
		e.tx = nil
	}
	p.mu.Unlock()
	taken := out[:0]
	for _, pd := range out {
		if pd.Tx == nil {
			tx, err := UnmarshallTransaction(bytes.NewBuffer(pd.Data), true)
			if err != nil {
				log.WithFields(log.Fields{"type": consts.ParseError, "error": err}).Error("parsing a transaction of the pool")
				continue
			}
			pd.Tx = tx
		}
		taken = append(taken, pd)
	}
	return taken
}

// Head is the data of the first transactions in the order of the blocks, at most count of them
// and maxBytes together
func (p *Pool) Head(count int, maxBytes int64) [][]byte {
	if count <= 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var data [][]byte
	p.order.Ascend(func(e *poolEntry) bool {
		if int64(len(e.data)) > maxBytes {
			return false
		}
		maxBytes -= int64(len(e.data))
		data = append(data, e.data)
		return len(data) < count
	})
	return data
}

// Unsent is the data and the hashes of the first limit transactions not sent to the other nodes
func (p *Pool) Unsent(limit int) (data, hashes [][]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range first(p.unsent, limit) {
		data = append(data, e.data)
		hashes = append(hashes, e.hash)
	}
	return data, hashes
}

// MarkSent records the transactions sent to the other nodes
func (p *Pool) MarkSent(hashes [][]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, h := range hashes {
		p.markSent(string(h))
	}
}

func (p *Pool) markSent(h string) {
	if e, ok := p.entries[h]; ok && !e.sent {
		e.sent = true
		p.unsent.Delete(e)
	}
}

// Remove takes out the transactions of a block committed. An admission that runs keeps them out
// of the pool though it checked them before the block was committed.
func (p *Pool) Remove(hashes [][]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.commits++
	var r removal
	if len(p.admitting) > 0 {
		r = removal{commit: p.commits, hashes: make(map[string]bool, len(hashes))}
	}
	for _, h := range hashes {
		p.remove(string(h))
		if r.hashes != nil {
			r.hashes[string(h)] = true
		}
	}
	if r.hashes != nil {
		p.recent = append(p.recent, r)
	}
	p.gauge()
}

// Bad takes out a transaction found bad, whose status the pool answers for conf
// TxPool.BadMinutes
func (p *Pool) Bad(hash []byte, msg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.remove(string(hash))
	p.setBad(string(hash), msg, false)
	p.gauge()
}

func (p *Pool) setBad(h, msg string, retry bool) {
	now := time.Now()
	p.bad[h] = badStatus{Refusal: Refusal{Msg: msg, Retry: retry}, at: now}
	if now.Sub(p.pruned) < time.Minute {
		return
	}
	p.pruned = now
	keep := badRetention()
	for k, b := range p.bad {
		if now.Sub(b.at) > keep {
			delete(p.bad, k)
		}
	}
}

// Has reports whether the pool holds the transaction
func (p *Pool) Has(hash []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.entries[string(hash)]
	return ok
}

// Len is the transactions of the pool
func (p *Pool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// Live reports whether the pool has a transaction a block of the time now may take. Once it has
// none it takes out those of clients and other nodes too old, which no block takes; a reserved one
// too old the block that tries it takes out as bad.
func (p *Pool) Live(now int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.entries {
		if e.signed >= now-consts.MaxTxBack {
			return true
		}
	}
	p.expire(now)
	p.gauge()
	return false
}

// HasStopNetwork reports whether the pool holds the transaction that stops the network
func (p *Pool) HasStopNetwork() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	// the transaction that stops the network is last in the order of the blocks
	e, ok := p.order.Max()
	return ok && e.rate == RateStopNetwork
}

// Status is whether the pool holds the transaction, or why it refused it or took it out
func (p *Pool) Status(hash []byte) (pending bool, bad Refusal, found bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.entries[string(hash)]; ok {
		return true, Refusal{}, true
	}
	if b, ok := p.bad[string(hash)]; ok && time.Since(b.at) <= badRetention() {
		return false, b.Refusal, true
	}
	return false, Refusal{}, false
}

// Receive parses the transactions another node sent, verifies them in parallel and puts them in
// the pool. It refuses the packet at the first transaction that does not parse or verify; one the
// pool refuses is left out. sent marks those it takes as sent: the node they came from sends its
// transactions to every other node itself, so this node relays none of them. A transaction the
// pool holds, or one twice in the packet, is not verified again. taken is the transactions it put
// in the pool, full those a full pool or account left out.
func (p *Pool) Receive(datas [][]byte, sent bool) (taken, full int, err error) {
	txs := make([]*Transaction, 0, len(datas))
	seen := make(map[string]bool, len(datas))
	for _, data := range datas {
		tx := &Transaction{}
		if err := tx.Unmarshall(bytes.NewBuffer(data), true); err != nil {
			log.WithFields(log.Fields{"type": consts.UnmarshallingError, "error": err}).Error("unmarshalling transaction")
			return 0, 0, err
		}
		if h := string(tx.Hash()); !seen[h] {
			seen[h] = true
			txs = append(txs, tx)
		}
	}
	// the transactions the pool holds are not verified again
	p.mu.Lock()
	fresh := txs[:0]
	for _, tx := range txs {
		if _, ok := p.entries[string(tx.Hash())]; !ok {
			fresh = append(fresh, tx)
		}
	}
	p.mu.Unlock()
	for _, err := range VerifyAll(fresh) {
		if err != nil {
			log.WithFields(log.Fields{"type": consts.UnmarshallingError, "error": err}).Error("verifying transaction")
			return 0, 0, err
		}
	}
	for i, err := range p.admit(fresh, RateClient, sent) {
		switch {
		case err == nil:
			taken++
		case errors.Is(err, ErrPoolFull), errors.Is(err, ErrPoolKeyFull):
			full++
			fallthrough
		default:
			log.WithFields(log.Fields{"tx_hash": fresh[i].Hash(), "error": err}).Debug("a transaction of another node left out")
		}
	}
	return taken, full, nil
}
