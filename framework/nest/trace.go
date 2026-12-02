package nest

import (
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	flog "github.com/tjbdwanghaibo/roost-core/infra/observe/log"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
)

// 慢派发阈值：达到即计入慢派发并打日志；详细慢日志按进程限频。
const (
	nestSlowDispatchThreshold      = 200 * time.Millisecond
	nestSlowDispatchTraceThreshold = nestSlowDispatchThreshold
	nestSlowDispatchLogInterval    = 5 * time.Second
)

// observeDispatch 记录一次派发的计数、耗时与结果，慢派发另打告警日志。
func observeDispatch(msg *Msg, err error, cost time.Duration) {
	if msg == nil {
		return
	}
	labels := metrics.Labels{
		"handler": msg.Name,
		"type":    msg.Type.String(),
	}
	if err != nil {
		labels["result"] = "error"
	} else {
		labels["result"] = "ok"
	}
	metrics.IncCounter("nest.dispatch.total", labels, 1)
	metrics.ObserveDuration("nest.dispatch.cost", labels, cost)
	if msg.HasRemote {
		metrics.IncCounter("nest.dispatch.remote.total", labels, 1)
	}
	if shouldLogSlowDispatch(cost) {
		flog.NewELog().Title("nest").Warn("slow dispatch",
			"handler", msg.Name,
			"type", msg.Type.String(),
			"key", msg.Key(),
			"tid", msg.Tid,
			"tids", len(msg.Tids),
			"groups", len(msg.GroupTIds),
			"cost_ms", cost.Milliseconds(),
			"cost", cost.String(),
			"result", labels["result"],
			"cost_pool", msg.Cost,
			"remote", msg.HasRemote,
		)
	}
}

func shouldLogSlowDispatch(cost time.Duration) bool {
	return cost >= nestSlowDispatchThreshold
}

func shouldTraceSlowDispatch(cost time.Duration) bool {
	return cost > nestSlowDispatchTraceThreshold
}

func dispatchResult(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// watch 在 stop 确认计时回调结束后才可复用；完成信号只由计时回调发送。
// timer 回调会读取 msg；即使完成路径已经记过日志，也要等待回调退出才能释放 msg。
// 快请求只 Stop 计时器，无需每次分配 channel、Timer 和回调闭包。
type slowDispatchTraceWatch struct {
	timer  *time.Timer
	msg    *Msg
	start  time.Time
	done   chan struct{}
	traced atomic.Bool
	owner  *slowDispatchWatches
}

// slowDispatchWatches 是一个 Nest 引擎自己的 watch 池，不做成进程级共享池。
// 计时器属于创建它的 goroutine 所在的 synctest 泡泡：共享池会把泡泡里的引擎（测试）建的计时器
// 交给泡泡外的引擎 Reset，运行时直接 fatal（reset of synctest timer from outside bubble），
// 与之并行的整包测试随之崩溃。一个引擎的分发都跑在它自己启动的工作 goroutine 上，按引擎复用不会跨泡泡；
// 生产进程只有一个引擎，复用效果与共享池相同。零值可用。
type slowDispatchWatches struct {
	pool sync.Pool
}

func (watches *slowDispatchWatches) start(msg *Msg, start time.Time) *slowDispatchTraceWatch {
	if msg == nil || watches == nil {
		return nil
	}
	watch, _ := watches.pool.Get().(*slowDispatchTraceWatch)
	if watch == nil {
		watch = &slowDispatchTraceWatch{done: make(chan struct{}, 1), owner: watches}
	}
	watch.msg, watch.start = msg, start
	watch.traced.Store(false)
	if watch.timer == nil {
		watch.timer = time.AfterFunc(nestSlowDispatchTraceThreshold, func() {
			defer func() { watch.done <- struct{}{} }()
			watch.trace(time.Since(watch.start), "running")
		})
	} else {
		watch.timer.Reset(nestSlowDispatchTraceThreshold)
	}
	return watch
}

func (watch *slowDispatchTraceWatch) stop(cost time.Duration, result string) {
	if watch == nil {
		return
	}
	if !watch.timer.Stop() {
		if shouldTraceSlowDispatch(cost) {
			watch.trace(cost, result)
		}
		<-watch.done
	}
	watch.msg = nil
	watch.start = time.Time{}
	watch.owner.pool.Put(watch)
}

func (watch *slowDispatchTraceWatch) trace(cost time.Duration, result string) {
	if !watch.traced.CompareAndSwap(false, true) {
		return
	}
	allowed, suppressed := slowDispatchLogGate.take(time.Now())
	if !allowed {
		metrics.IncCounter("nest.dispatch.slow_trace_suppressed", nil, 1)
		return
	}
	logSlowDispatchTrace(newNestMsgDebugInfo(watch.msg), cost, result, suppressed)
}

// 详细慢日志按进程限频，完成耗时与指标仍逐请求记录。
// 自动诊断不抓全进程栈：runtime.Stack(all=true) 会暂停全部业务，
// 将短暂延迟放大为网络超时；全栈仅由运维显式采集。
type slowTraceGate struct {
	mu         sync.Mutex
	next       time.Time
	suppressed uint64
}

var slowDispatchLogGate slowTraceGate

func (gate *slowTraceGate) take(now time.Time) (bool, uint64) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if now.Before(gate.next) {
		gate.suppressed++
		return false, 0
	}
	suppressed := gate.suppressed
	gate.suppressed = 0
	gate.next = now.Add(nestSlowDispatchLogInterval)
	return true, suppressed
}

// 阶段指标按引擎显式启用，避免给所有热请求添加细粒度计时和标签构造开销。
func startNestStage(enabled bool) time.Time {
	if enabled {
		return time.Now()
	}
	return time.Time{}
}

func observeNestStage(handler, stage string, start time.Time) {
	if !start.IsZero() {
		metrics.ObserveDuration("nest.stage.duration", metrics.Labels{"handler": handler, "stage": stage}, time.Since(start))
	}
}

type nestMsgDebugInfo struct {
	Handler      string
	Type         string
	Key          int64
	Tid          int64
	Tids         []int64
	Groups       [][]int64
	ParamsCount  int
	ParamTypes   []string
	ParamSamples []string
	RefCount     int
	HasRetChan   bool
	CostPool     bool
	Remote       bool
	ContextValid bool
	TraceID      string
	TraceEnabled bool
	TraceReason  string
	TraceTags    map[string]string
	MsgString    string
}

func newNestMsgDebugInfo(msg *Msg) nestMsgDebugInfo {
	if msg == nil {
		return nestMsgDebugInfo{}
	}
	return nestMsgDebugInfo{
		Handler:      msg.Name,
		Type:         msg.Type.String(),
		Key:          msg.Key(),
		Tid:          msg.Tid,
		Tids:         cloneInt64s(msg.Tids),
		Groups:       cloneInt64Groups(msg.GroupTIds),
		ParamsCount:  len(msg.Params),
		ParamTypes:   nestParamTypes(msg.Params),
		ParamSamples: nestParamSamples(msg.Params),
		RefCount:     msg.RefCount,
		HasRetChan:   msg.RetChan != nil,
		CostPool:     msg.Cost,
		Remote:       msg.HasRemote,
		ContextValid: msg.Context.Valid,
		TraceID:      msg.Context.Trace.TraceID,
		TraceEnabled: msg.Context.Trace.Active(),
		TraceReason:  msg.Context.Trace.Reason,
		TraceTags:    msg.Context.Trace.Tags,
		MsgString:    msg.String(),
	}
}

func (info nestMsgDebugInfo) fields() map[string]any {
	return map[string]any{
		"handler":       info.Handler,
		"type":          info.Type,
		"key":           info.Key,
		"tid":           info.Tid,
		"tids":          info.Tids,
		"tids_count":    len(info.Tids),
		"groups":        info.Groups,
		"groups_count":  len(info.Groups),
		"params_count":  info.ParamsCount,
		"param_types":   info.ParamTypes,
		"param_samples": info.ParamSamples,
		"ref_count":     info.RefCount,
		"has_ret_chan":  info.HasRetChan,
		"cost_pool":     info.CostPool,
		"remote":        info.Remote,
		"context_valid": info.ContextValid,
		"trace_id":      info.TraceID,
		"trace_enabled": info.TraceEnabled,
		"trace_reason":  info.TraceReason,
		"trace_tags":    info.TraceTags,
		"msg":           info.MsgString,
	}
}

func cloneInt64s(src []int64) []int64 {
	if len(src) == 0 {
		return nil
	}
	dst := make([]int64, len(src))
	copy(dst, src)
	return dst
}

func cloneInt64Groups(src [][]int64) [][]int64 {
	if len(src) == 0 {
		return nil
	}
	dst := make([][]int64, len(src))
	for i, group := range src {
		dst[i] = cloneInt64s(group)
	}
	return dst
}

func nestParamTypes(params []any) []string {
	if len(params) == 0 {
		return nil
	}
	ret := make([]string, len(params))
	for i, param := range params {
		if param == nil {
			ret[i] = "nil"
		} else {
			ret[i] = fmt.Sprintf("%T", param)
		}
	}
	return ret
}

// nestParamSamples 给慢派发 trace 取参数样本。它可能在 handler 还在执行时由计时 goroutine 调用（result=running），
// 不能按反射读任意参数：handler 正在改写的指针、切片、map 或含引用的值会与它发生数据竞争（-race 报告，日志里是撕裂
// 的值）。所以只打印两类：按值装箱的标量（布尔、数字、字符串：装进 interface 时已复制，之后不会变），以及实现了
// fmt.GoStringer 的参数——实现它即表示作者保证 GoString 可以在 handler 执行期间从另一个 goroutine 调用（只读构造后
// 不变的字段，例如 *heartbeat.Reg）。其余只给类型名，内容要进 trace 就让参数类型实现 GoString。
func nestParamSamples(params []any) []string {
	if len(params) == 0 {
		return nil
	}
	ret := make([]string, len(params))
	for i, param := range params {
		ret[i] = truncateNestDebugText(nestParamSample(param), 256)
	}
	return ret
}

func nestParamSample(param any) string {
	if param == nil {
		return "nil"
	}
	if stringer, ok := param.(fmt.GoStringer); ok {
		return stringer.GoString()
	}
	switch reflect.TypeOf(param).Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.String:
		return fmt.Sprintf("%#v", param)
	default:
		return fmt.Sprintf("<%T>", param)
	}
}

func truncateNestDebugText(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	return text[:limit] + "...(truncated)"
}

func logSlowDispatchTrace(info nestMsgDebugInfo, cost time.Duration, result string, suppressed uint64) {
	flog.NewELog().Title("nest").Warn("slow dispatch trace",
		"handler", info.Handler,
		"type", info.Type,
		"key", info.Key,
		"cost_ms", cost.Milliseconds(),
		"cost", cost.String(),
		"result", result,
		"msg_info", info.fields(),
		"suppressed_since_last_trace", suppressed,
	)
}

type nestTraceEventInfo struct {
	Active      bool
	Handler     string
	Type        string
	Key         int64
	Tid         int64
	TidsCount   int
	GroupsCount int
	Remote      bool
	TraceID     string
	Reason      string
	Tags        map[string]string
	Source      string
	PlayerID    int64
	MsgID       uint32
	Seq         uint32
}

func newNestTraceEventInfo(msg *Msg) nestTraceEventInfo {
	if msg == nil || !msg.Context.Trace.Active() {
		return nestTraceEventInfo{}
	}
	return nestTraceEventInfo{
		Active:      true,
		Handler:     msg.Name,
		Type:        msg.Type.String(),
		Key:         msg.Key(),
		Tid:         msg.Tid,
		TidsCount:   len(msg.Tids),
		GroupsCount: len(msg.GroupTIds),
		Remote:      msg.HasRemote,
		TraceID:     msg.Context.Trace.TraceID,
		Reason:      msg.Context.Trace.Reason,
		Tags:        msg.Context.Trace.Clone().Tags,
		Source:      msg.Context.Meta.Source,
		PlayerID:    msg.Context.Meta.PlayerID,
		MsgID:       msg.Context.Meta.MsgID,
		Seq:         msg.Context.Meta.Seq,
	}
}

func emitNestTraceEvent(msg *Msg, event string, result string, cost time.Duration) {
	emitNestTraceEventInfo(newNestTraceEventInfo(msg), event, result, cost)
}

func emitNestTraceEventInfo(info nestTraceEventInfo, event string, result string, cost time.Duration) {
	if !info.Active {
		return
	}
	labels := metrics.Labels{
		"handler": info.Handler,
		"type":    info.Type,
		"event":   event,
		"result":  result,
	}
	metrics.IncCounter("nest.trace.events.total", labels, 1)
	if cost > 0 {
		metrics.ObserveDuration("nest.trace.cost", labels, cost)
	}
	flog.NewELog().Title("nest_trace").Info("nest trace event",
		"trace_id", info.TraceID,
		"reason", info.Reason,
		"event", event,
		"result", result,
		"handler", info.Handler,
		"type", info.Type,
		"key", info.Key,
		"tid", info.Tid,
		"tids", info.TidsCount,
		"groups", info.GroupsCount,
		"cost_ms", cost.Milliseconds(),
		"cost", cost.String(),
		"remote", info.Remote,
		"source", info.Source,
		"player", info.PlayerID,
		"msg_id", info.MsgID,
		"seq", info.Seq,
		"tags", info.Tags,
	)
}

func logAsyncDispatchError(msg *Msg, err error) {
	if msg == nil || err == nil {
		return
	}
	flog.NewELog().Title("nest").Warn("async handler failed",
		"handler", msg.Name,
		"type", msg.Type.String(),
		"key", msg.Key(),
		"tid", msg.Tid,
		"tids", len(msg.Tids),
		"groups", len(msg.GroupTIds),
		"cost", msg.Cost,
		"remote", msg.HasRemote,
		"err", err,
	)
}

// observeLockHold 记录每个 handler 持有实体锁的时长，超过阈值的另计数并告警——这是“哪个 handler 在实体锁内做慢
// 工作”的运维信号（正是 DurabilityPipelined 要消除的那类开销）。
func (mgr *NestMgr) observeLockHold(handler string, hold time.Duration) {
	metrics.ObserveDuration("nest.handler.lock_hold", metrics.Labels{"handler": handler}, hold)
	if threshold := mgr.slowLockThreshold; threshold > 0 && hold >= threshold {
		metrics.IncCounter("nest.handler.lock_hold.slow.total", metrics.Labels{"handler": handler}, 1)
		slog.Warn("nest handler held entity locks beyond threshold", "handler", handler, "hold", hold, "threshold", threshold)
	}
}
