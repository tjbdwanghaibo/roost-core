//go:build worldtbsperf

// sweep 做相位扫描：城战 Wait 返回后，驱动空闲等待一段固定延迟（-gap-us，不计入远区时钟）
// 再发远区请求。每个延迟点、每种计算 worker 数下，各对照对象相邻进程配对并轮换先后；延迟点
// 的先后也逐组轮换，避免机器漂移只落在某个延迟上。给出 p95 逐对差中位数、更慢 / 更快的
// 组数和精确二项符号检验的双侧 p 值。
//
// 加 -gc 时另设 GODEBUG=gctrace=1，还原每个 GC 周期的起止，统计每个进程里「远区提交时 GC
// 正在标记」的请求占比，并逐组列出延迟 0 的 p95 与占比。打印有扰动，延迟结论取不加 -gc 的一轮。
//
//	sweep -arm default=B/soak -arm 'direct=B/soak -direct' -gc -c 1,2 -delays 0,100,600 -pairs 20 -out raw.jsonl
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type sample struct {
	Rounds               int
	GapActualNS          int64
	FarNS                []int64
	FrontStart, FarStart []int64
	NumGC                int64
	PauseEnd             []int64
}

// proc 是一个进程的全部正式观测。时间单位 ns。
type proc struct {
	Mode             string // plain 或 gc
	C, DelayUS, Pair int
	Slot             int // 本组内第几个运行
	Arm              string
	GapActualUS      float64 // 实测平均等待
	P50, P95, P99    float64 // µs，最近秩
	N                int
	ArriveUS         float64    `json:",omitempty"` // 城战提交到远区提交，中位数
	Running, Inside  int        `json:",omitempty"` // 远区提交时 GC 正在运行 / GC 在远区请求内开始
	EndedInFront     int        `json:",omitempty"` // GC 在本轮城战开始后、远区提交前结束
	P95Clear         float64    `json:",omitempty"` // 去掉 Running 和 Inside 之后的 p95
	Far              []int64    // 每个正式远区请求的延迟
	FrontToFar       []int64    `json:",omitempty"` // 同下标：城战提交到远区提交
	GC               [][3]int64 `json:",omitempty"` // 下标，周期起点 − 远区提交，周期终点 − 远区提交；只列 Running / Inside
}

var gcLine = regexp.MustCompile(`^gc (\d+) @[\d.]+s \d+%: ([\d.]+)\+([\d.]+)\+([\d.]+) ms clock`)

// arm 是一个被比较的对象：名字、驱动可执行文件和附加的驱动参数。
type arm struct {
	name, path string
	args       []string
}
type armList []arm

func (a *armList) String() string { return fmt.Sprint(*a) }
func (a *armList) Set(v string) error {
	name, rest, ok := strings.Cut(v, "=")
	f := strings.Fields(rest)
	if !ok || name == "" || len(f) == 0 {
		return fmt.Errorf("want name=path [driver flags]")
	}
	*a = append(*a, arm{name, f[0], f[1:]})
	return nil
}

func rank(v []int64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]int64(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(float64(len(s))*q+0.999999) - 1
	if i < 0 {
		i = 0
	}
	return float64(s[i]) / 1e3
}
func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	switch {
	case n == 0:
		return math.NaN()
	case n%2 == 1:
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// signTest 返回精确二项符号检验的双侧 p 值；相等的配对不计。
func signTest(pos, neg int) float64 {
	n, k := pos+neg, min(pos, neg)
	if n == 0 {
		return 1
	}
	tail, c := 0.0, 1.0 // c = C(n, i)
	for i := 0; i <= k; i++ {
		tail += c
		c = c * float64(n-i) / float64(i+1)
	}
	return math.Min(1, 2*tail/math.Pow(2, float64(n)))
}

func ints(s string) []int {
	var out []int
	for _, f := range strings.Split(s, ",") {
		v, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil {
			panic(err)
		}
		out = append(out, v)
	}
	return out
}

func run(a arm, mode string, c, delay, pair, slot, epochs, warm, drop int) *proc {
	cmd := exec.Command(a.path, append([]string{"-scene=after", "-z=2", fmt.Sprint("-c=", c), fmt.Sprint("-epochs=", epochs), fmt.Sprint("-gap-us=", delay)}, a.args...)...)
	cmd.Env = append(os.Environ(), "GOMAXPROCS=2", "GOGC=100", "GOMEMLIMIT=off")
	if mode == "gc" {
		cmd.Env = append(cmd.Env, "GODEBUG=gctrace=1")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		panic(fmt.Sprint(a.name, ": ", err, "\n", stderr.String()))
	}
	var eps []sample
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var m sample
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			panic(err)
		}
		eps = append(eps, m)
	}
	if len(eps) != epochs {
		panic("epoch count")
	}
	p := &proc{Mode: mode, C: c, DelayUS: delay, Pair: pair, Slot: slot, Arm: a.name}
	type cycle struct{ start, end int64 }
	var cs []cycle
	if mode == "gc" {
		dur := map[int64]int64{}
		sc = bufio.NewScanner(&stderr)
		for sc.Scan() {
			if m := gcLine.FindStringSubmatch(sc.Text()); m != nil {
				n, _ := strconv.ParseInt(m[1], 10, 64)
				var d float64
				for _, x := range m[2:5] {
					f, _ := strconv.ParseFloat(x, 64)
					d += f
				}
				dur[n] = int64(d * 1e6)
			}
		}
		ends := map[int64]int64{}
		for _, m := range eps {
			for j, e := range m.PauseEnd {
				ends[m.NumGC-int64(j)] = e
			}
		}
		for n, e := range ends {
			d, ok := dur[n]
			if !ok {
				panic("gctrace line missing")
			}
			cs = append(cs, cycle{e - d, e})
		}
		sort.Slice(cs, func(a, b int) bool { return cs[a].start < cs[b].start })
	}
	var gap int64
	var clear []int64
	for _, m := range eps[warm:] {
		gap += m.GapActualNS
		for r := drop; r < len(m.FarNS); r++ {
			idx := len(p.Far)
			p.Far = append(p.Far, m.FarNS[r])
			if mode != "gc" {
				continue
			}
			fs, fe := m.FarStart[r], m.FarStart[r]+m.FarNS[r]
			p.FrontToFar = append(p.FrontToFar, fs-m.FrontStart[r])
			j := sort.Search(len(cs), func(x int) bool { return cs[x].end > fs }) // 第一个在远区提交之后才结束的周期
			switch {
			case j < len(cs) && cs[j].start < fs:
				p.Running++
				p.GC = append(p.GC, [3]int64{int64(idx), cs[j].start - fs, cs[j].end - fs})
			case j < len(cs) && cs[j].start < fe:
				p.Inside++
				p.GC = append(p.GC, [3]int64{int64(idx), cs[j].start - fs, cs[j].end - fs})
			default:
				clear = append(clear, m.FarNS[r])
				if j > 0 && cs[j-1].end > m.FrontStart[r] {
					p.EndedInFront++
				}
			}
		}
	}
	p.N = len(p.Far)
	p.GapActualUS = float64(gap) / float64(p.N+drop*(epochs-warm)) / 1e3
	p.P50, p.P95, p.P99 = rank(p.Far, .5), rank(p.Far, .95), rank(p.Far, .99)
	if mode == "gc" {
		p.ArriveUS, p.P95Clear = rank(p.FrontToFar, .5), rank(clear, .95)
	}
	return p
}

func main() {
	var arms armList
	flag.Var(&arms, "arm", "name=path [driver flags]; repeat, the first is the baseline")
	diag := flag.Bool("gc", false, "add gctrace and classify far requests by GC position")
	cList := flag.String("c", "1,2", "compute worker counts")
	dList := flag.String("delays", "0,50,100,200,300,400,600,1000", "idle delays after the front returns, µs")
	pairs := flag.Int("pairs", 20, "adjacent groups per delay and worker count")
	epochs := flag.Int("epochs", 10, "epochs per process")
	warm := flag.Int("warm-epochs", 2, "dropped leading epochs")
	drop := flag.Int("drop", 16, "dropped leading rounds per kept epoch")
	out := flag.String("out", "", "append one JSON line per process")
	flag.Parse()
	if len(arms) < 2 {
		panic("need at least two -arm")
	}
	var names []string
	for _, a := range arms {
		names = append(names, a.name)
	}
	mode := "plain"
	if *diag {
		mode = "gc"
	}
	cs, delays := ints(*cList), ints(*dList)
	var sink *os.File
	if *out != "" {
		var err error
		if sink, err = os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err != nil {
			panic(err)
		}
		defer sink.Close()
	}
	type key struct {
		c, delay int
		arm      string
	}
	all := map[key][]*proc{} // 下标 = 组号
	for i := 0; i < *pairs; i++ {
		for _, c := range cs {
			for dj := range delays {
				d := delays[(dj+i)%len(delays)]
				for s := range names {
					k := (s + i + dj) % len(names)
					p := run(arms[k], mode, c, d, i, s, *epochs, *warm, *drop)
					all[key{c, d, names[k]}] = append(all[key{c, d, names[k]}], p)
					if sink != nil {
						b, _ := json.Marshal(p)
						sink.Write(append(b, '\n'))
					}
				}
			}
		}
		fmt.Fprintf(os.Stderr, "group %d/%d done\n", i+1, *pairs)
	}

	share := func(v []*proc, f func(*proc) int) float64 {
		a, n := 0, 0
		for _, p := range v {
			a += f(p)
			n += p.N
		}
		return 100 * float64(a) / float64(n)
	}
	col := func(v []*proc, f func(*proc) float64) []float64 {
		o := make([]float64, len(v))
		for i, p := range v {
			o[i] = f(p)
		}
		return o
	}
	p95 := func(p *proc) float64 { return p.P95 }
	fmt.Printf("mode=%s scene=after P=2 Z=2 city=128 GOGC=100 groups=%d formal obs/process=%d; delay = idle sleep after the front returned, outside the far clock\n",
		mode, *pairs, (*epochs-*warm)*(96-*drop))
	for _, c := range cs {
		fmt.Printf("\n### C=%d\n", c)
		for _, d := range delays {
			base := all[key{c, d, names[0]}]
			fmt.Printf("delay %4d µs (actual mean %.0f µs)\n", d, median(col(base, func(p *proc) float64 { return p.GapActualUS })))
			for _, n := range names {
				v := all[key{c, d, n}]
				line := fmt.Sprintf("  %-6s per-process p95 median %6.2f µs, p50 median %5.2f", n, median(col(v, p95)), median(col(v, func(p *proc) float64 { return p.P50 })))
				if *diag {
					line += fmt.Sprintf("; far submitted %4.0f µs after front submit; GC running at submit %5.2f%%, GC starts inside %4.2f%%, GC ended during front %5.2f%%; p95 without GC overlap %5.2f",
						median(col(v, func(p *proc) float64 { return p.ArriveUS })), share(v, func(p *proc) int { return p.Running }), share(v, func(p *proc) int { return p.Inside }),
						share(v, func(p *proc) int { return p.EndedInFront }), median(col(v, func(p *proc) float64 { return p.P95Clear })))
				}
				fmt.Println(line)
			}
			for _, n := range names[1:] {
				v := all[key{c, d, n}]
				var dp, dc []float64
				pos, neg := 0, 0
				for i := range v {
					dp = append(dp, v[i].P95-base[i].P95)
					dc = append(dc, v[i].P95Clear-base[i].P95Clear)
					switch {
					case v[i].P95 > base[i].P95:
						pos++
					case v[i].P95 < base[i].P95:
						neg++
					}
				}
				line := fmt.Sprintf("  %s − %s: paired p95 Δ median %+6.2f µs; slower %d, faster %d, tied %d of %d; sign test p=%.3f",
					n, names[0], median(dp), pos, neg, len(v)-pos-neg, len(v), signTest(pos, neg))
				if *diag {
					line += fmt.Sprintf("; paired Δ of p95 without GC overlap median %+5.2f µs", median(dc))
				}
				fmt.Println(line)
			}
		}
	}
	if !*diag {
		return
	}
	// 延迟 0（原口径）逐组列出：每个进程自己的 p95 和它自己「撞上 GC」的请求占比。
	for _, c := range cs {
		fmt.Printf("\n### C=%d, delay 0: every group. gc%% = share of this process's far requests submitted while GC was running or with GC starting inside\n", c)
		over := func(p *proc) float64 { return 100 * float64(p.Running+p.Inside) / float64(p.N) }
		base := all[key{c, 0, names[0]}]
		if len(base) == 0 {
			continue
		}
		for i := range base {
			line := fmt.Sprintf("group %2d  %s p95 %6.2f gc%% %5.2f", i, names[0], base[i].P95, over(base[i]))
			for _, n := range names[1:] {
				p := all[key{c, 0, n}][i]
				line += fmt.Sprintf(" | %s p95 %6.2f gc%% %5.2f  Δp95 %+6.2f Δgc%% %+5.2f", n, p.P95, over(p), p.P95-base[i].P95, over(p)-over(base[i]))
			}
			fmt.Println(line)
		}
		for _, n := range names[1:] {
			v := all[key{c, 0, n}]
			same, slowerMore, more := 0, 0, 0
			var xs, ys []float64
			for i := range v {
				dg, dp := over(v[i])-over(base[i]), v[i].P95-base[i].P95
				xs, ys = append(xs, dg), append(ys, dp)
				if (dg > 0) == (dp > 0) {
					same++
				}
				if dg > 0 {
					more++
					if dp > 0 {
						slowerMore++
					}
				}
			}
			fmt.Printf("  %s vs %s: Δp95 and Δgc%% have the same sign in %d of %d groups; of the %d groups where %s hit GC more often, it was slower in %d; Pearson r(Δgc%%, Δp95) = %.2f\n",
				n, names[0], same, len(v), more, n, slowerMore, pearson(xs, ys))
		}
		var xs, ys []float64
		for _, n := range names {
			for _, p := range all[key{c, 0, n}] {
				xs, ys = append(xs, over(p)), append(ys, p.P95)
			}
		}
		fmt.Printf("  all %d processes at delay 0: Pearson r(gc%%, p95) = %.2f\n", len(xs), pearson(xs, ys))
	}
}

func pearson(x, y []float64) float64 {
	n := float64(len(x))
	var sx, sy, sxx, syy, sxy float64
	for i := range x {
		sx, sy = sx+x[i], sy+y[i]
		sxx, syy, sxy = sxx+x[i]*x[i], syy+y[i]*y[i], sxy+x[i]*y[i]
	}
	return (sxy - sx*sy/n) / math.Sqrt((sxx-sx*sx/n)*(syy-sy*sy/n))
}
