// Package delivery implements the deterministic DL1 room state machine. The
// caller serializes operations, authenticates Actor under the room lock, and
// publishes outputs only after the transaction that produced them commits.
package delivery

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// Seat includes reserved offline seats. Slots never transfer between accounts.
type Seat struct {
	Slot    uint32
	Account string
	Online  bool
}

// Actor is trusted room context, not client-supplied metadata. Host means
// current, ready writer; Candidate means the currently offered successor.
type Actor struct {
	Slot      uint32
	Host      bool
	Candidate bool
	Epoch     uint64
	Seats     []Seat
}

// share 是成员来源的某项整房额度里一个账号的份额：按在册席位（含离线保留的）除去房主均分，至少为 1。
// 有人进房后每人的份额变小；已经占用超过新份额的账号不能再新增，已有的不回收。
func (a Actor) share(pool int) int {
	return max(1, pool/max(1, len(a.Seats)-1))
}

// Output is immutable. Slot zero is a route to the current ready host only,
// never a broadcast; when no host is ready, pending intents live in the ledger
// and are redelivered after Ready. The caller must fence the connection on enqueue.
type Output struct {
	Slot    uint32
	Message wire.DeliveryMessage
}

// Ledger belongs to one room incarnation, not to one host or connection. Its
// exported state can be round-tripped through encoding/json for a transaction.
type Ledger struct {
	Tail       uint64                     `json:"tail,omitempty"`
	Term       uint64                     `json:"term,omitempty"`
	Checkpoint *wire.DeliveryMessage      `json:"checkpoint,omitempty"`
	Events     map[uint64]*entry          `json:"events,omitempty"`
	Requests   map[string]*result         `json:"requests,omitempty"`
	Readers    map[uint32]*reader         `json:"readers,omitempty"`
	Groups     map[string]map[uint32]bool `json:"groups,omitempty"`
	States     map[string]*fullStateDL1   `json:"states,omitempty"`
	// A recovery offer is live connection state, never restored from storage.
	offerSlot            uint32
	offerTerm, offerTail uint64
}

func NewLedger() *Ledger { return &Ledger{} }

// A bounded, checksummed ledger image. Do not accept a truncated but otherwise
// decodable prefix, and never install a new state until the image checks out.
const ledgerMagic = "DLJ2" // DLJ2：意图结果带来源账号标记（result.Owner）；旧镜像不读

func (l *Ledger) MarshalBinary() ([]byte, error) {
	if l == nil {
		return nil, ErrStoreCorrupt
	}
	payload, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	if len(payload) > MaxStoreDataBytes-8192 {
		return nil, ErrCapacity
	}
	sum := sha256.Sum256(payload)
	buf := make([]byte, 0, len(ledgerMagic)+len(sum)+len(payload))
	buf = append(buf, ledgerMagic...)
	buf = append(buf, sum[:]...)
	return append(buf, payload...), nil
}
func (l *Ledger) UnmarshalBinary(b []byte) error {
	const prefix = len(ledgerMagic) + sha256.Size
	if l == nil || len(b) <= prefix || len(b) > MaxStoreDataBytes || string(b[:len(ledgerMagic)]) != ledgerMagic {
		return ErrStoreCorrupt
	}
	sum := sha256.Sum256(b[prefix:])
	if !bytes.Equal(sum[:], b[len(ledgerMagic):prefix]) {
		return ErrStoreCorrupt
	}
	var next Ledger
	if b[prefix] != '{' || jsonv2.Unmarshal(b[prefix:], &next, jsonv2.RejectUnknownMembers(true)) != nil {
		return ErrStoreCorrupt
	}
	if err := next.validateRestoredDL1(); err != nil {
		return err
	}
	*l = next
	return nil
}

var ErrInvalid = errors.New("delivery: invalid operation or metadata")
var ErrUnauthorized = errors.New("delivery: unauthorized")
var ErrCapacity = errors.New("delivery: capacity exhausted")

type entry struct {
	Message wire.DeliveryMessage `json:"m"`
	Debts   int                  `json:"n,omitempty"`
}
type result struct {
	Digest  string                `json:"d"`
	Code    string                `json:"c"`
	Cursor  uint64                `json:"n,omitempty"` // authority cursor (for the writer only)
	Pending *wire.DeliveryMessage `json:"p,omitempty"`
	Order   uint64                `json:"o,omitempty"` // deterministic admission order for Restore
	// Owner 标记成员意图的来源账号（ownerTag），用来按账号核算份额、踢人后释放；房主事件自己的结果为空。
	Owner string `json:"a,omitempty"`
}
type reader struct {
	Streams map[string]*lane `json:"s"`
	Bytes   int              `json:"b,omitempty"` // all its outstanding encoded-envelope budgets
}
type lane struct {
	Group    string   `json:"g,omitempty"`
	High     uint64   `json:"h"`           // highest owed, not necessarily offered
	Offered  uint64   `json:"o,omitempty"` // contiguous offered upper bound
	Catching bool     `json:"p,omitempty"` // partial replay; don't let live events pass it
	Reset    uint64   `json:"r,omitempty"` // obligations explicitly ended by revocation
	IDs      []uint64 `json:"i,omitempty"` // from High-len(IDs)+1 through High
}

// AuthorityStream 是候选恢复流的保留流名：检查点、权威尾部和它的追平边界都在这条流上，席位流不能叫这个名字。
const AuthorityStream = authorityStream

const (
	authorityStream         = "authority"
	maxSeats                = token.MaxMembersLimit
	maxName                 = 128
	maxGroups               = 128
	maxStreamsPerSeat       = 128
	maxPending              = 256
	maxRequests             = 4096 // never evict a retry identity and execute it again
	maxEvents               = 4096
	maxOutstandingPerStream = 1024
	replayPageEvents        = 16
	replayPageBytes         = 32 << 10
	maxSeatDebtBytes        = 512 << 10
	maxFanoutBytes          = 16 << 20 // including offline obligations for strict events
	maxRoutes               = 1024
	maxTTL                  = 60000                       // milliseconds
	imageBudget             = MaxStoreDataBytes - 64*1024 // room metadata and image envelope reserve

	// 成员来源的保留量（意图结果、上行状态）最多占整房额度的一半，另一半留给房主的提交和发布；
	// 这一半再按 Actor.share 分到每个账号。一个成员用完自己的份额，不影响别的成员和房主。
	memberRequests = maxRequests / 2
	memberRoutes   = maxRoutes / 2
	memberBudget   = imageBudget / 2
)

// CapacityError 是指明原因的 ErrCapacity：席位 Slot 在流 Stream 上还没确认的欠账到了上限，房主发往它的
// 严格事件因此被拒。房间把它写进 capacity 回执，房主据此决定等它还是踢它。
type CapacityError struct {
	Slot   uint32
	Stream string
}

func (e *CapacityError) Error() string {
	return "delivery: capacity exhausted by seat " + strconv.FormatUint(uint64(e.Slot), 10) + " on stream " + strconv.Quote(e.Stream)
}
func (e *CapacityError) Is(target error) bool { return target == ErrCapacity }

// ownerTag 是账号在镜像里的短标记：只用来把结果归到同一个账号名下，不用来认证。
func ownerTag(account string) string {
	sum := sha256.Sum256([]byte(account))
	return base64.RawURLEncoding.EncodeToString(sum[:9])
}

// memberUse 是成员来源保留量的一次核算：结果个数、其中待决的个数、上行状态路由数、镜像字节。
type memberUse struct{ results, pending, routes, bytes int }

// memberUse 统计账号 account 和全体成员各占了多少。任期早于 epoch 的上行状态在下一次状态发布时回收，不计入。
func (l *Ledger) memberUse(account string, epoch uint64) (mine, all memberUse) {
	tag := ownerTag(account)
	for _, r := range l.Requests {
		if r.Owner == "" {
			continue
		}
		w := resultWeight(r)
		all.results++
		all.bytes += w
		if r.Pending != nil {
			all.pending++
		}
		if r.Owner == tag {
			mine.results++
			mine.bytes += w
			if r.Pending != nil {
				mine.pending++
			}
		}
	}
	for _, s := range l.States {
		if !s.Uplink || s.Message.Meta.Epoch < epoch {
			continue
		}
		w := s.weight()
		all.routes++
		all.bytes += w
		if s.Owner == account {
			mine.routes++
			mine.bytes += w
		}
	}
	return mine, all
}

func validText(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return r < ' ' || r == 127 }) < 0
}
func roster(a Actor) (map[uint32]Seat, error) {
	if len(a.Seats) == 0 || len(a.Seats) > maxSeats || a.Host && a.Candidate {
		return nil, ErrUnauthorized
	}
	seats := make(map[uint32]Seat, len(a.Seats))
	names := make(map[string]bool, len(a.Seats))
	for _, s := range a.Seats {
		if s.Slot == 0 || !validText(s.Account, 256) || s.Account == "" || seats[s.Slot].Slot != 0 || names[s.Account] {
			return nil, ErrInvalid
		}
		seats[s.Slot] = s
		names[s.Account] = true
	}
	if !seats[a.Slot].Online {
		return nil, ErrUnauthorized
	}
	return seats, nil
}
func receipt(slot uint32, code, req, stream string, n uint64) Output {
	return Output{slot, wire.DeliveryMessage{Kind: wire.DeliveryReceipt, Meta: wire.DeliveryMeta{Code: code, Request: req, Stream: stream, Cursor: n}}}
}
func owned(m wire.DeliveryMessage) wire.DeliveryMessage {
	m.Body = bytes.Clone(m.Body)
	m.Meta.Slots = slices.Clone(m.Meta.Slots)
	return m
}
func makeMap[M ~map[K]V, K comparable, V any](p *M) {
	if *p == nil {
		*p = make(M)
	}
}
func requestKey(account, id string) string {
	sum := sha256.Sum256([]byte(account + "\x00" + id))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
func digest(m wire.DeliveryMessage) (string, error) {
	m.Meta.Epoch, m.Meta.Generation = 0, 0 // retry after a new authority or relay term
	b, err := wire.EncodeDelivery(m)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}
func metaWeight(m wire.DeliveryMeta) int {
	return 192 + 6*(len(m.Request)+len(m.Stream)+len(m.Key)+len(m.Group)+len(m.Code)+len(m.Ref)) + 12*len(m.Slots)
}
func msgWeight(m wire.DeliveryMessage) int { return 64 + metaWeight(m.Meta) + (len(m.Body)+2)/3*4 }
func resultWeight(r *result) int {
	n := 224
	if r.Owner != "" {
		n += 24
	}
	if r.Pending != nil {
		n += msgWeight(*r.Pending)
	}
	return n
}
func laneWeight(stream string, p *lane) int {
	return 144 + 6*(len(stream)+len(p.Group)) + 21*len(p.IDs)
}

// A conservative upper bound for the JSON image, including map keys, escapes,
// base64 and full-width integers; admission checks happen BEFORE any mutation.
func (l *Ledger) weight() int {
	n := 256 + l.stateWeightDL1()
	if l.Checkpoint != nil {
		n += msgWeight(*l.Checkpoint)
	}
	for _, e := range l.Events {
		n += 64 + msgWeight(e.Message)
	}
	for _, r := range l.Requests {
		n += resultWeight(r)
	}
	for _, r := range l.Readers {
		n += 96
		for s, p := range r.Streams {
			n += laneWeight(s, p)
		}
	}
	for g, ss := range l.Groups {
		n += 48 + 6*len(g) + 24*len(ss)
	}
	return n
}
func (l *Ledger) readLane(slot uint32, s string) *lane {
	if r := l.Readers[slot]; r != nil {
		return r.Streams[s]
	}
	return nil
}
func (l *Ledger) writeLane(slot uint32, s, g string) *lane {
	makeMap(&l.Readers)
	r := l.Readers[slot]
	if r == nil {
		r = &reader{Streams: make(map[string]*lane)}
		l.Readers[slot] = r
	}
	p := r.Streams[s]
	if p == nil {
		p = &lane{Group: g}
		r.Streams[s] = p
	}
	return p
}
func (l *Ledger) audience(a Actor, seats map[uint32]Seat, m wire.DeliveryMeta) ([]uint32, error) {
	if !a.Host || m.Target != 0 && m.Group != "" {
		return nil, ErrUnauthorized
	}
	if m.Group != "" && l.Groups[m.Group] == nil {
		return nil, ErrUnauthorized
	}
	if m.Target != 0 {
		if _, ok := seats[m.Target]; !ok || m.Target == a.Slot {
			return nil, ErrInvalid
		}
		return []uint32{m.Target}, nil
	}
	var slots []uint32
	for slot := range seats {
		if slot != a.Slot && (m.Group == "" || l.Groups[m.Group][slot]) {
			slots = append(slots, slot)
		}
	}
	slices.Sort(slots)
	return slots, nil
}

// validAfter：状态的 After 是“这个席位在该流上先应用到第几条”，各席的流序号从自己获得读权时起算，
// 互不相同。所以它只能配单席 Target；广播或组发布带 After 会让序号较小的席位永远等不到，准入时就拒绝。
func validAfter(x wire.DeliveryMeta) bool {
	return x.After == 0 || x.Stream != "" && x.Target != 0
}

// validateMeta is a per-direction allowlist, not just validation of fields
// that happen to be consumed by the current implementation. In particular a
// publisher cannot mint an application ACK or a server subscription boundary.
func validateMeta(m wire.DeliveryMessage) bool {
	x := m.Meta
	if len(m.Body) > wire.DeliveryMaxAssembly || len(x.Slots) > maxSeats || x.Target != 0 && x.Group != "" {
		return false
	}
	for _, s := range []string{x.Request, x.Stream, x.Key, x.Group, x.Ref} {
		if !validText(s, maxName) {
			return false
		}
	}
	// 保留流只出现在检查点、Ready，以及候选对恢复流的 Resume；Applied 与业务发布都不能用它。
	if x.Code != "" || x.Stream == authorityStream && m.Kind != wire.DeliveryCheckpoint && m.Kind != wire.DeliveryReady && m.Kind != wire.DeliveryResume {
		return false
	}
	x.Epoch, x.Generation = 0, 0
	switch m.Kind {
	case wire.DeliveryIntent:
		if x.Request == "" || x.Msg == 0 {
			return false
		}
		x.Request = ""
		x.Msg = 0
	case wire.DeliveryEvent:
		if x.Request == "" || x.Stream == "" || x.Msg == 0 || (x.From == 0) != (x.Ref == "") {
			return false
		}
		x.Request, x.Stream, x.Group, x.Ref = "", "", "", ""
		x.Msg, x.Target, x.From = 0, 0, 0
	case wire.DeliveryLatest, wire.DeliveryDelta:
		if x.Key == "" || x.Version == 0 || x.Msg == 0 || !validAfter(x) {
			return false
		}
		if m.Kind == wire.DeliveryDelta {
			if x.Base == 0 || x.Base >= x.Version {
				return false
			}
			x.Base = 0
		}
		x.Key, x.Stream, x.Group = "", "", ""
		x.Msg, x.Target = 0, 0
		x.After, x.Version = 0, 0
	case wire.DeliveryTransient:
		if x.Msg == 0 || x.TTL == 0 || x.TTL > maxTTL || !validAfter(x) {
			return false
		}
		x.Stream, x.Group = "", ""
		x.Msg, x.Target, x.TTL = 0, 0, 0
		x.After = 0
	case wire.DeliveryCheckpoint, wire.DeliveryReady:
		if m.Kind == wire.DeliveryCheckpoint && len(m.Body) == 0 || x.Stream != "" && x.Stream != authorityStream {
			return false
		}
		x.Cursor = 0
		x.Stream = ""
	case wire.DeliveryApplied, wire.DeliveryResume:
		if x.Stream == "" && (m.Kind != wire.DeliveryResume || x.Cursor != 0) {
			return false
		}
		x.Cursor = 0
		x.Stream = ""
	case wire.DeliveryGroup:
		if x.Group == "" {
			return false
		}
		x.Group = ""
		x.Slots = nil
	case wire.DeliveryQuery:
		if x.Request == "" {
			return false
		}
		x.Request = ""
	case wire.DeliveryRejectIntent:
		if x.From == 0 || x.Ref == "" {
			return false
		}
		x.From = 0
		x.Ref = ""
	case wire.DeliveryNeedFull:
		if x.Key == "" || x.Msg == 0 {
			return false
		}
		x.Stream, x.Group, x.Key = "", "", ""
		x.Version = 0
		x.Msg, x.Target, x.From = 0, 0, 0
	default:
		return false
	}
	if m.Kind >= wire.DeliveryApplied && m.Kind != wire.DeliveryCheckpoint && len(m.Body) != 0 {
		return false
	}
	return x.Request == "" && x.Stream == "" && x.Key == "" && x.Group == "" && x.Ref == "" && x.Msg == 0 && x.Target == 0 && x.From == 0 && len(x.Slots) == 0 && x.Cursor == 0 && x.Version == 0 && x.Base == 0 && x.After == 0 && x.TTL == 0
}

func (l *Ledger) Handle(a Actor, m wire.DeliveryMessage) ([]Output, error) {
	out, err := l.handle(a, m)
	if err != nil {
		return nil, err
	}
	// A replay keeps the same operation identity, not the former transport
	// fence. The room has independently checked the signed relay generation.
	for i := range out {
		out[i].Message.Meta.Epoch = a.Epoch
		out[i].Message.Meta.Generation = m.Meta.Generation
	}
	return out, nil
}

func (l *Ledger) handle(a Actor, m wire.DeliveryMessage) ([]Output, error) {
	if l == nil || a.Epoch != m.Meta.Epoch || a.Epoch < l.Term {
		return nil, ErrUnauthorized
	}
	if !validateMeta(m) {
		return nil, ErrInvalid
	}
	seats, err := roster(a)
	if err != nil {
		return nil, err
	}
	switch m.Kind {
	case wire.DeliveryQuery:
		r := l.Requests[requestKey(seats[a.Slot].Account, m.Meta.Request)]
		return []Output{queryReceipt(a.Slot, m.Meta.Request, r)}, nil
	case wire.DeliveryIntent, wire.DeliveryEvent, wire.DeliveryRejectIntent:
		return l.strict(a, seats, m)
	case wire.DeliveryResume, wire.DeliveryApplied:
		return l.progress(a, seats, m)
	case wire.DeliveryGroup:
		return l.group(a, seats, m)
	case wire.DeliveryCheckpoint, wire.DeliveryReady:
		return l.authority(a, m)
	case wire.DeliveryLatest, wire.DeliveryDelta, wire.DeliveryTransient, wire.DeliveryNeedFull:
		return l.state(a, seats, m)
	}
	return nil, ErrInvalid
}
func queryReceipt(slot uint32, req string, r *result) Output {
	if r == nil {
		return receipt(slot, "unknown", req, "", 0)
	}
	return receipt(slot, r.Code, req, "", r.Cursor)
}

func (l *Ledger) strict(a Actor, seats map[uint32]Seat, m wire.DeliveryMessage) ([]Output, error) {
	x := m.Meta
	intent := m.Kind == wire.DeliveryIntent
	if a.Candidate || intent == a.Host {
		return nil, ErrUnauthorized
	}
	var decision *result
	if x.From != 0 {
		s, ok := seats[x.From]
		if ok {
			decision = l.Requests[requestKey(s.Account, x.Ref)]
		}
	}
	if m.Kind == wire.DeliveryRejectIntent {
		if decision == nil {
			return nil, ErrInvalid
		}
		if decision.Code == "rejected" {
			return []Output{receipt(a.Slot, "rejected", x.Ref, "", 0)}, nil
		}
		if decision.Pending == nil || decision.Pending.Meta.From != x.From {
			return nil, ErrInvalid
		}
		decision.Code, decision.Pending, decision.Order = "rejected", nil, 0
		out := []Output{receipt(a.Slot, "rejected", x.Ref, "", 0)}
		if seats[x.From].Online && x.From != a.Slot {
			out = append(out, queryReceipt(x.From, x.Ref, decision))
		}
		return out, nil
	}
	key := requestKey(seats[a.Slot].Account, x.Request)
	sum, err := digest(m)
	if err != nil {
		return nil, err
	}
	if old := l.Requests[key]; old != nil {
		if old.Digest != sum {
			return nil, ErrInvalid
		}
		return []Output{queryReceipt(a.Slot, x.Request, old)}, nil
	}
	if len(l.Requests) >= maxRequests {
		return nil, ErrCapacity
	}
	if intent {
		pending := 0
		var last uint64
		for _, r := range l.Requests {
			if r.Pending != nil {
				pending++
				last = max(last, r.Order)
			}
		}
		if pending >= maxPending || last == math.MaxUint64 {
			return nil, ErrCapacity
		}
		m = owned(m)
		m.Meta.From = a.Slot
		account := seats[a.Slot].Account
		r := &result{Digest: sum, Code: "admitted", Pending: &m, Order: last + 1, Owner: ownerTag(account)}
		w := resultWeight(r)
		// 去重表不回收：成员只能用自己的份额，用完不影响别的成员，也不占房主提交要用的那一半。
		mine, all := l.memberUse(account, a.Epoch)
		if mine.results >= a.share(memberRequests) || all.results >= memberRequests || mine.pending >= a.share(maxPending) ||
			mine.bytes+w > a.share(memberBudget) || all.bytes+w > memberBudget || l.weight()+w > imageBudget {
			return nil, ErrCapacity
		}
		makeMap(&l.Requests)
		l.Requests[key] = r
		l.Term = a.Epoch
		return []Output{queryReceipt(a.Slot, x.Request, r), {0, m}}, nil
	}
	if x.Ref != "" && (decision == nil || decision.Pending == nil || decision.Pending.Meta.From != x.From) {
		return nil, ErrInvalid
	}
	slots, err := l.audience(a, seats, x)
	if err != nil {
		return nil, err
	}
	if l.Tail == math.MaxUint64 || len(l.Events) >= maxEvents {
		return nil, ErrCapacity
	}
	if x.From == 0 {
		m.Meta.From = a.Slot
	}
	w := msgWeight(m)
	if w*len(slots) > maxFanoutBytes {
		return nil, ErrCapacity
	}
	cost := l.weight() + 224 + 64 + w
	if decision != nil {
		cost -= msgWeight(*decision.Pending)
	}
	for _, slot := range slots {
		r := l.Readers[slot]
		p := l.readLane(slot, x.Stream)
		if w > maxSeatDebtBytes {
			return nil, ErrCapacity
		}
		// 以下三处是这个席位自己的欠账到了上限：指明是谁，房主才知道该等它确认还是踢它。
		if r == nil {
			cost += 96
		} else if r.Bytes+w > maxSeatDebtBytes {
			return nil, &CapacityError{slot, x.Stream}
		}
		if p == nil {
			if r != nil && len(r.Streams) >= maxStreamsPerSeat {
				return nil, &CapacityError{slot, x.Stream}
			}
			cost += laneWeight(x.Stream, &lane{Group: x.Group})
		} else {
			if p.Group != x.Group {
				if p.High != p.Reset || x.Group == "" {
					return nil, ErrInvalid
				}
				cost += 6 * (len(x.Group) - len(p.Group))
			}
			if p.High == math.MaxUint64 || len(p.IDs) >= maxOutstandingPerStream {
				return nil, &CapacityError{slot, x.Stream}
			}
		}
		cost += 21
	}
	if cost > imageBudget {
		return nil, ErrCapacity
	}
	// No fallible work beyond this point. Install the verdict, shared body and
	// frozen obligations together; there is no send-side callback in Ledger.
	m = owned(m)
	l.Tail++
	l.Term = a.Epoch
	makeMap(&l.Events)
	l.Events[l.Tail] = &entry{m, len(slots)}
	makeMap(&l.Requests)
	r := &result{Digest: sum, Code: "committed", Cursor: l.Tail}
	l.Requests[key] = r
	out := []Output{queryReceipt(a.Slot, x.Request, r)}
	for _, slot := range slots {
		p := l.writeLane(slot, x.Stream, x.Group)
		if p.Group != x.Group {
			p.Group = x.Group
			if seats[slot].Online && p.Reset > 0 {
				o := receipt(slot, "reset", "", x.Stream, p.Reset)
				o.Message.Meta.Group = x.Group
				out = append(out, o)
			}
		}
		p.High++
		p.IDs = append(p.IDs, l.Tail)
		l.Readers[slot].Bytes += w
		if !seats[slot].Online {
			continue
		}
		if p.Catching {
			continue
		}
		if p.Offered == p.High-1 {
			p.Offered = p.High
			d := m
			d.Meta.Cursor = p.High
			out = append(out, Output{slot, d})
		} else {
			o := receipt(slot, "resume_required", "", x.Stream, 0)
			o.Message.Meta.Group = x.Group
			out = append(out, o)
		}
	}
	if decision != nil {
		decision.Code, decision.Pending, decision.Order = "committed", nil, 0
		// A promoted member can settle its own previously admitted intent. Its
		// stable intent ID and the event ID each need their own terminal receipt.
		if seats[x.From].Online {
			out = append(out, queryReceipt(x.From, x.Ref, decision))
		}
	}
	return out, nil
}

func (l *Ledger) release(id uint64, slot uint32) {
	e := l.Events[id]
	l.Readers[slot].Bytes -= msgWeight(e.Message)
	e.Debts--
	if e.Debts == 0 && l.Checkpoint != nil && id <= l.Checkpoint.Meta.Cursor {
		delete(l.Events, id)
	}
}
func (l *Ledger) progress(a Actor, seats map[uint32]Seat, m wire.DeliveryMessage) ([]Output, error) {
	x := m.Meta
	r := l.Readers[a.Slot]
	if x.Stream == "" {
		var out []Output
		if r != nil {
			for _, name := range slices.Sorted(maps.Keys(r.Streams)) {
				p := r.Streams[name]
				if p.High > p.Reset && (p.Group == "" || l.Groups[p.Group][a.Slot]) {
					o := receipt(a.Slot, "resume_required", "", name, 0)
					o.Message.Meta.Group = p.Group
					out = append(out, o)
				}
			}
		}
		return append(out, l.reconnectStatesDL1(a, seats)...), nil
	}
	if x.Stream == authorityStream {
		// 恢复流不是席位流：只有当前候选能从它已连续应用到的权威游标续读，没有 Applied。
		if !a.Candidate {
			return nil, ErrUnauthorized
		}
		return l.RestoreTail(a, x.Cursor, 0, 0)
	}
	p := l.readLane(a.Slot, x.Stream)
	revoked := p != nil && p.Group != "" && !l.Groups[p.Group][a.Slot]
	if m.Kind == wire.DeliveryApplied {
		// 客户端在换任期、重连后会把本地游标再确认一次，所以重复的确认必须有确定的答复，不能当成失败。
		// 只有确认没下发过的位置才拒绝：这个席位从没有过这条流，或游标超过已下发的位置。
		if p == nil || x.Cursor > p.Offered {
			return nil, ErrInvalid
		}
		// 读权已收回的流（移出组时欠账已经结束在 Reset）和落在边界之前的确认：回这条流的 reset 边界，
		// 和收回时发给在线席位的那条相同；当时离线的席位从这里得知。
		if revoked || x.Cursor < p.Reset {
			o := receipt(a.Slot, "reset", "", x.Stream, p.Reset)
			o.Message.Meta.Group = p.Group
			return []Output{o}, nil
		}
	}
	if p == nil || revoked {
		return []Output{receipt(a.Slot, "gap", "", x.Stream, 0)}, nil
	}
	low := p.High - uint64(len(p.IDs))
	if m.Kind == wire.DeliveryApplied {
		// 累计确认：不超过已确认位置的重复确认什么都不改，照实回答已确认到哪。
		if x.Cursor > low {
			n := x.Cursor - low
			for _, id := range p.IDs[:n] {
				l.release(id, a.Slot)
			}
			p.IDs = p.IDs[n:]
			if len(p.IDs) == 0 {
				p.IDs = nil
			}
		}
		out := []Output{receipt(a.Slot, "applied", "", x.Stream, max(low, x.Cursor))}
		return append(out, l.appliedStatesDL1(a, seats, x.Stream, low, x.Cursor)...), nil
	}
	if x.Cursor < p.Reset {
		o := receipt(a.Slot, "reset", "", x.Stream, p.Reset)
		o.Message.Meta.Group = p.Group
		return []Output{o}, nil
	}
	if x.Cursor < low || x.Cursor > p.Offered {
		return []Output{receipt(a.Slot, "gap", "", x.Stream, low)}, nil
	}
	out := make([]Output, 0, min(p.High-x.Cursor, replayPageEvents)+1)
	end := x.Cursor
	bytes := 0
	for _, id := range p.IDs[x.Cursor-low:] {
		e := l.Events[id]
		if e == nil {
			return nil, ErrStoreCorrupt
		}
		n := msgWeight(e.Message)
		if len(out) > 0 && (len(out) == replayPageEvents || bytes+n > replayPageBytes) {
			break
		}
		bytes += n
		end++
		d := e.Message
		d.Meta.Cursor = end
		out = append(out, Output{a.Slot, d})
	}
	p.Offered = max(p.Offered, end)
	p.Catching = end < p.High
	code := "caught_up"
	if p.Catching {
		code = "resume_page" // page boundary, unlike discovery: wait until applied before advancing
	}
	o := receipt(a.Slot, code, "", x.Stream, end)
	o.Message.Meta.Group = p.Group
	return append(out, o), nil
}

// One named strict stream at one seat has one revocation domain. A host must
// use different stream names for concurrently readable groups: otherwise a
// group removal could create a hole in the middle of unrelated unpaid events.
// Reject such a submission rather than silently discarding other obligations.
func (l *Ledger) group(a Actor, seats map[uint32]Seat, m wire.DeliveryMessage) ([]Output, error) {
	if !a.Host {
		return nil, ErrUnauthorized
	}
	g := m.Meta.Group
	old := l.Groups[g]
	next := make(map[uint32]bool, len(m.Meta.Slots))
	for _, slot := range m.Meta.Slots {
		if _, ok := seats[slot]; !ok {
			return nil, ErrInvalid
		}
		next[slot] = true
	}
	if maps.Equal(old, next) {
		return nil, nil
	}
	if len(old) == 0 && len(l.Groups) >= maxGroups {
		return nil, ErrCapacity
	}
	cost := 24 * (len(next) - len(old))
	if len(old) == 0 {
		cost += 48 + 6*len(g)
	}
	if cost > 0 && l.weight()+cost > imageBudget {
		return nil, ErrCapacity
	}
	var out []Output
	var removed []uint32
	for _, slot := range slices.Sorted(maps.Keys(old)) {
		if !next[slot] {
			removed = append(removed, slot)
		}
	}
	for _, slot := range removed {
		out = append(out, l.resetGroup(slot, g, seats[slot].Online, true)...)
	}
	for _, slot := range slices.Sorted(maps.Keys(next)) {
		if !old[slot] {
			out = append(out, l.resetGroup(slot, g, seats[slot].Online, false)...)
		}
	}
	makeMap(&l.Groups)
	if len(next) == 0 {
		delete(l.Groups, g)
	} else {
		l.Groups[g] = next
	}
	l.revokeStateGroupDL1(g, removed)
	l.Term = a.Epoch
	return out, nil
}
func (l *Ledger) resetGroup(slot uint32, g string, online, remove bool) []Output {
	var out []Output
	if online {
		o := receipt(slot, "reset", "", "", 0)
		o.Message.Meta.Group = g
		out = append(out, o)
	}
	r := l.Readers[slot]
	if r == nil {
		return out
	}
	for _, name := range slices.Sorted(maps.Keys(r.Streams)) {
		p := r.Streams[name]
		if p.Group != g {
			continue
		}
		if remove {
			for _, id := range p.IDs {
				l.release(id, slot)
			}
			p.IDs = nil
			p.Reset, p.Offered, p.Catching = p.High, p.High, false
		}
		if online && p.Reset > 0 {
			o := receipt(slot, "reset", "", name, p.Reset)
			o.Message.Meta.Group = g
			out = append(out, o)
		}
	}
	return out
}

// endSeatDebts 结束新房主当成员时欠下的席位流事件。它刚在检查点和完整的权威尾部上追平，这些事件的内容已经
// 在它的权威状态里；留着欠账只会占它的席位字节、让事件过了检查点也裁不掉。每条有欠账的流给它一个 reset
// 边界：之前排给它的旧事件不必再确认，以后它再当成员时从边界之后接着收。
func (l *Ledger) endSeatDebts(slot uint32) []Output {
	r := l.Readers[slot]
	if r == nil {
		return nil
	}
	var out []Output
	for _, name := range slices.Sorted(maps.Keys(r.Streams)) {
		p := r.Streams[name]
		if p.Reset == p.High {
			continue
		}
		for _, id := range p.IDs {
			l.release(id, slot)
		}
		p.IDs = nil
		p.Reset, p.Offered, p.Catching = p.High, p.High, false
		o := receipt(slot, "reset", "", name, p.Reset)
		o.Message.Meta.Group = p.Group
		out = append(out, o)
	}
	return out
}

func (l *Ledger) authority(a Actor, m wire.DeliveryMessage) ([]Output, error) {
	if m.Kind == wire.DeliveryReady {
		if !a.Candidate || l.Checkpoint == nil || l.offerSlot != a.Slot || l.offerTerm != a.Epoch || l.offerTail != l.Tail || m.Meta.Cursor != l.Tail {
			return nil, ErrUnauthorized
		}
		l.offerSlot, l.offerTerm, l.offerTail = 0, 0, 0
		l.Term = a.Epoch
		// The room publishes HostChanged BEFORE delivering this batch. These
		// callbacks may now adjudicate, not during a read-only candidate offer.
		return append(l.endSeatDebts(a.Slot), l.pendingFor(a)...), nil
	}
	if !a.Host {
		return nil, ErrUnauthorized
	}
	if m.Meta.Cursor != l.Tail {
		return nil, ErrInvalid
	}
	m.Meta.Stream = authorityStream
	n := l.weight() + msgWeight(m)
	if l.Checkpoint != nil {
		n -= msgWeight(*l.Checkpoint)
	}
	for _, e := range l.Events {
		if e.Debts == 0 {
			n -= 64 + msgWeight(e.Message)
		}
	}
	if n > imageBudget {
		return nil, ErrCapacity
	}
	m = owned(m)
	l.Checkpoint = &m
	l.Term = a.Epoch
	for id, e := range l.Events {
		if e.Debts == 0 {
			delete(l.Events, id)
		}
	}
	return nil, nil
}
func (l *Ledger) state(a Actor, seats map[uint32]Seat, m wire.DeliveryMessage) ([]Output, error) {
	return l.handleStateDL1(a, seats, m)
}

// Revoke ends this membership generation, not just its socket. Pending intents
// reach an explicit queryable rejection. Keep stable retry identities even if
// the same account later enters under a different slot.
func (l *Ledger) Revoke(slot uint32) {
	if l == nil || slot == 0 {
		return
	}
	if r := l.Readers[slot]; r != nil {
		for _, p := range r.Streams {
			for _, id := range p.IDs {
				l.release(id, slot)
			}
		}
		delete(l.Readers, slot)
	}
	for g, ss := range l.Groups {
		delete(ss, slot)
		if len(ss) == 0 {
			delete(l.Groups, g)
		}
	}
	for _, r := range l.Requests {
		if r.Pending != nil && r.Pending.Meta.From == slot {
			r.Code, r.Pending, r.Order = "rejected", nil, 0
		}
	}
	if l.offerSlot == slot {
		l.offerSlot, l.offerTerm, l.offerTail = 0, 0, 0
	}
	l.revokeStatesDL1(slot)
}

// Forget 释放一个被踢账号占用的去重表份额，在 Revoke 之后调用。被踢的账号在房间存续期间不能再进，它的请求
// ID 不会再有重试，保留裁决只是白占整房的额度。仍被未裁剪事件引用的裁决留着：恢复校验靠它对上事件。
// 只是离开的账号不走这里——它可能带着同一个 ID 回来重试，裁决必须留着。
func (l *Ledger) Forget(account string) {
	if l == nil {
		return
	}
	tag := ownerTag(account)
	referenced := make(map[string]bool)
	for _, e := range l.Events {
		if ref := e.Message.Meta.Ref; ref != "" {
			referenced[requestKey(account, ref)] = true
		}
	}
	removed := false
	for key, r := range l.Requests {
		if r.Owner == tag && r.Pending == nil && !referenced[key] {
			delete(l.Requests, key)
			removed = true
		}
	}
	if !removed {
		return
	}
	// 待决次序不能超过剩下的非事件结果个数（恢复校验）：按原先后重新编号。
	var pending []*result
	for _, r := range l.Requests {
		if r.Pending != nil {
			pending = append(pending, r)
		}
	}
	slices.SortFunc(pending, func(a, b *result) int { return cmp.Compare(a.Order, b.Order) })
	for i, r := range pending {
		r.Order = uint64(i + 1)
	}
}

// Restore and RestoreTail are the ONLY exposure of the authority log, including
// private events for which a successor had no rights as an ordinary reader. The
// reserved stream never overlaps a seat stream. Code on an authority-replay
// Event carries the original business stream; From/Ref/Target/Group and
// Request are unchanged.
//
// Restore opens a recovery: the checkpoint and the first page of the tail after
// it. The caller keeps paging with RestoreTail from the last cursor it handed to
// the candidate, at the pace that connection can absorb. A page is bounded by
// events and bytes (ledger weight, an upper bound of the encoded frames); it
// always makes progress by at least one event. Zero limits select the ordinary
// replay page.
func (l *Ledger) Restore(a Actor, events, bytes int) ([]Output, error) {
	base, err := l.restorable(a)
	if err != nil {
		return nil, err
	}
	cp := *l.Checkpoint
	cp.Meta.Stream = authorityStream
	cp.Meta.Epoch = a.Epoch
	tail, err := l.RestoreTail(a, base, events, bytes)
	if err != nil {
		return nil, err
	}
	return append([]Output{{a.Slot, cp}}, tail...), nil
}

func (l *Ledger) restorable(a Actor) (base uint64, err error) {
	if l == nil || (!a.Host && !a.Candidate) || a.Epoch < l.Term {
		return 0, ErrUnauthorized
	}
	if _, err := roster(a); err != nil {
		return 0, err
	}
	if l.Checkpoint == nil {
		return 0, ErrInvalid
	}
	base = l.Checkpoint.Meta.Cursor
	if base > l.Tail || l.Tail-base > maxEvents {
		return 0, ErrStoreCorrupt
	}
	return base, nil
}

// RestoreTail replays the authority log after cursor `after`. The caught_up
// boundary, and with it the candidate's right to Ready, exists only on the page
// that reaches Tail: any replay that stops short withdraws an earlier boundary,
// so paging can never certify a tail the candidate was not handed contiguously.
// A cursor outside checkpoint..Tail is answered with gap(checkpoint cursor).
func (l *Ledger) RestoreTail(a Actor, after uint64, events, bytes int) ([]Output, error) {
	base, err := l.restorable(a)
	if err != nil {
		return nil, err
	}
	if after < base || after > l.Tail {
		o := receipt(a.Slot, "gap", "", authorityStream, base)
		o.Message.Meta.Epoch = a.Epoch
		return []Output{o}, nil
	}
	if events <= 0 {
		events = replayPageEvents
	}
	if bytes <= 0 {
		bytes = replayPageBytes
	}
	out := make([]Output, 0, min(l.Tail-after, uint64(events))+1)
	size, end := 0, after
	for end < l.Tail {
		e := l.Events[end+1]
		if e == nil {
			return nil, ErrStoreCorrupt
		}
		n := msgWeight(e.Message)
		if len(out) > 0 && (len(out) == events || size+n > bytes) {
			break
		}
		size += n
		end++
		d := e.Message
		d.Meta.Code = d.Meta.Stream
		d.Meta.Stream, d.Meta.Epoch, d.Meta.Cursor = authorityStream, a.Epoch, end
		out = append(out, Output{a.Slot, d})
	}
	if a.Candidate {
		l.offerSlot, l.offerTerm, l.offerTail = 0, 0, 0
		l.Term = a.Epoch
	}
	if end < l.Tail {
		return out, nil
	}
	o := receipt(a.Slot, "caught_up", "", authorityStream, l.Tail)
	o.Message.Meta.Epoch = a.Epoch
	if a.Candidate {
		l.offerSlot, l.offerTerm, l.offerTail = a.Slot, a.Epoch, l.Tail
	}
	return append(out, o), nil
}
func (l *Ledger) pendingFor(a Actor) []Output {
	var out []Output
	var pending []*result
	for _, r := range l.Requests {
		if r.Pending != nil {
			pending = append(pending, r)
		}
	}
	slices.SortFunc(pending, func(x, y *result) int {
		if x.Order < y.Order {
			return -1
		}
		if x.Order > y.Order {
			return 1
		}
		return 0
	})
	for _, r := range pending {
		d := *r.Pending
		d.Meta.Epoch = a.Epoch
		out = append(out, Output{a.Slot, d})
	}
	return out
}
