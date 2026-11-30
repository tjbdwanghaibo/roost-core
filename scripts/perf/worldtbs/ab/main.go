//go:build worldtbsperf

// ab 逐组运行若干个对照对象（同机、同参数、相邻进程、轮换先后），按进程取远区 p95
// （最近秩）与整批吞吐，再对相邻配对求差。对照对象可以是同一个驱动加不同参数。
//
//	ab -arm default=B/soak -arm 'direct=B/soak -direct' -scene after -c 1 -pairs 12 -out runs.jsonl
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
)

type sample struct {
	Epoch, CitySize, Rounds, P, Z, C, Closed, Delayed, PendingBefore, PendingAfter int
	Scene                                                                          string
	GapUS, GapActualNS, ActiveWallNS                                               int64
	FarNS, RoundNS                                                                 []int64
}
type row struct {
	Pair, Slot int
	Arm        string
	Args       []string
	Epochs     []sample
}
type stat struct{ p50, p95, p99, mean, thr float64 }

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
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func main() {
	var arms armList
	flag.Var(&arms, "arm", "name=path [driver flags]; repeat, the first is the baseline")
	scene := flag.String("scene", "after", "mixed, after or far")
	z := flag.Int("z", 2, "zone workers")
	c := flag.Int("c", 1, "compute workers")
	p := flag.Int("p", 2, "GOMAXPROCS")
	city := flag.Int("city-size", 128, "attackers")
	rounds := flag.Int("rounds", 96, "rounds per epoch")
	epochs := flag.Int("epochs", 10, "epochs per process")
	warm := flag.Int("warm-epochs", 2, "dropped leading epochs")
	drop := flag.Int("drop", 16, "dropped leading rounds per kept epoch")
	gap := flag.Int("gap-us", 0, "gap before far Submit")
	pairs := flag.Int("pairs", 8, "adjacent groups")
	out := flag.String("out", "", "append raw rows (JSON lines) here")
	extra := flag.String("extra", "", "extra driver flags, space separated")
	gogc := flag.String("gogc", "100", "GOGC for the driver (diagnostic runs only)")
	flag.Parse()
	if len(arms) < 2 {
		panic("need at least two -arm")
	}
	var names []string
	for _, a := range arms {
		names = append(names, a.name)
	}
	var sink *os.File
	if *out != "" {
		var err error
		if sink, err = os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err != nil {
			panic(err)
		}
		defer sink.Close()
	}
	per := map[string][]stat{}
	for i := 0; i < *pairs; i++ {
		for s := range names {
			k := (s + i) % len(names) // rotate who goes first
			args := []string{"-scene=" + *scene, fmt.Sprint("-z=", *z), fmt.Sprint("-c=", *c), fmt.Sprint("-city-size=", *city),
				fmt.Sprint("-rounds=", *rounds), fmt.Sprint("-epochs=", *epochs), fmt.Sprint("-gap-us=", *gap)}
			if *extra != "" {
				args = append(args, strings.Fields(*extra)...)
			}
			args = append(args, arms[k].args...)
			cmd := exec.Command(arms[k].path, args...)
			cmd.Env = append(os.Environ(), fmt.Sprint("GOMAXPROCS=", *p), "GOGC="+*gogc, "GOMEMLIMIT=off")
			var stdout bytes.Buffer
			cmd.Stdout = &stdout
			if err := cmd.Run(); err != nil {
				panic(fmt.Sprint(names[k], ": ", err))
			}
			r := row{Pair: i, Slot: s, Arm: names[k], Args: args}
			sc := bufio.NewScanner(&stdout)
			sc.Buffer(make([]byte, 1<<20), 1<<26)
			for sc.Scan() {
				var m sample
				if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
					panic(err)
				}
				r.Epochs = append(r.Epochs, m)
			}
			if len(r.Epochs) != *epochs {
				panic("epoch count")
			}
			var far, round []int64
			lines := 0
			for _, m := range r.Epochs[*warm:] {
				far = append(far, m.FarNS[*drop:]...)
				round = append(round, m.RoundNS[*drop:]...)
				lines += m.Closed * (len(m.RoundNS) - *drop) / len(m.RoundNS)
			}
			var sumFar, sumRound int64
			for _, v := range far {
				sumFar += v
			}
			for _, v := range round {
				sumRound += v
			}
			per[names[k]] = append(per[names[k]], stat{rank(far, .5), rank(far, .95), rank(far, .99), float64(sumFar) / float64(len(far)) / 1e3, float64(lines) / (float64(sumRound) / 1e9)})
			if sink != nil {
				b, _ := json.Marshal(r)
				sink.Write(append(b, '\n'))
			}
		}
		line := fmt.Sprintf("pair %2d", i)
		for _, n := range names {
			st := per[n][i]
			line += fmt.Sprintf(" | %s p50=%.2f p95=%.2f p99=%.2f thr=%.0f", n, st.p50, st.p95, st.p99, st.thr)
		}
		fmt.Println(line)
	}
	base := per[names[0]]
	col := func(v []stat, f func(stat) float64) []float64 {
		o := make([]float64, len(v))
		for i := range v {
			o[i] = f(v[i])
		}
		return o
	}
	fmt.Printf("scene=%s C=%d Z=%d P=%d city=%d gap=%dus GOGC=%s pairs=%d formal obs/process=%d\n", *scene, *c, *z, *p, *city, *gap, *gogc, *pairs, (*epochs-*warm)*(*rounds-*drop))
	for _, n := range names {
		v := per[n]
		fmt.Printf("%-8s median of per-process: p50=%.2f p95=%.2f p99=%.2f mean=%.2f µs, throughput=%.0f lines/s\n", n,
			median(col(v, func(s stat) float64 { return s.p50 })), median(col(v, func(s stat) float64 { return s.p95 })),
			median(col(v, func(s stat) float64 { return s.p99 })), median(col(v, func(s stat) float64 { return s.mean })), median(col(v, func(s stat) float64 { return s.thr })))
		if n == names[0] {
			continue
		}
		var d95, r95, d50, rthr []float64
		slower := 0
		for i := range v {
			d95 = append(d95, v[i].p95-base[i].p95)
			r95 = append(r95, 100*(v[i].p95/base[i].p95-1))
			d50 = append(d50, v[i].p50-base[i].p50)
			rthr = append(rthr, 100*(v[i].thr/base[i].thr-1))
			if v[i].p95 > base[i].p95 {
				slower++
			}
		}
		fmt.Printf("  vs %s: paired p95 Δ median %+.2f µs (%+.2f%%), slower in %d/%d; paired p50 Δ median %+.2f µs; throughput %+.2f%%\n",
			names[0], median(d95), median(r95), slower, len(v), median(d50), median(rthr))
	}
}
