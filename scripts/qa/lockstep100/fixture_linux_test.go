//go:build linux

package lockstep100

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	serverNS      = "roost-ls100-s"
	clientNS      = "roost-ls100-c"
	fixtureSchema = "lockstep100/v1"
)

func fns() int64 {
	var t unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &t); err != nil {
		panic(err)
	}
	return t.Nano()
}
func until(ctx context.Context, ns int64) bool {
	if ctx.Err() != nil {
		return false
	}
	d := time.Duration(ns - fns())
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func fixedTool(name string) (string, error) {
	for _, prefix := range []string{"/usr/sbin", "/sbin", "/usr/bin", "/bin"} {
		p := filepath.Join(prefix, name)
		if s, e := os.Stat(p); e == nil && s.Mode().IsRegular() && s.Mode().Perm()&0111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("missing system tool %s", name)
}
func systemRead(ctx context.Context, name string, args ...string) ([]byte, error) {
	tool, err := fixedTool(name)
	if err != nil {
		return nil, err
	}
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, tool, args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	return cmd.Output()
}
func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}
func contents(p string) (string, error) {
	b, e := os.ReadFile(p)
	return strings.TrimSpace(string(b)), e
}
func shaExe() (string, error) {
	f, err := os.Open("/proc/self/exe")
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type proof struct {
	Boot   string `json:"boot_id"`
	TimeNS string `json:"time_namespace"`
	NetNS  string `json:"net_namespace"`
	SHA    string `json:"exe_sha256"`
	Dev    string `json:"device"`
	Index  int    `json:"ifindex"`
	Peer   int    `json:"iflink"`
}

func inspectRole(ctx context.Context, client bool) (proof, error) {
	var p proof
	ns, dev, addr := serverNS, "rdwn-host", serverIP
	if client {
		ns, dev, addr = clientNS, "rdwn-client", clientIP
	}
	st, err := os.Lstat("/etc/roost-dual-weaknet-profile")
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != 0 {
		return p, errors.New("not the dedicated VM marker")
	}
	marker, e := contents("/etc/roost-dual-weaknet-profile")
	if e != nil || marker != "roost-dual-weaknet" || !sameFile("/proc/self/ns/net", "/run/netns/"+ns) || sameFile("/run/netns/"+serverNS, "/run/netns/"+clientNS) {
		return p, errors.New("dedicated namespace identity mismatch")
	}
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) != 2 {
		return p, errors.New("fixture must have exactly lo and its dedicated veth")
	}
	iface, err := net.InterfaceByName(dev)
	if err != nil || iface.Flags&net.FlagUp == 0 {
		return p, errors.New("fixture interface unavailable")
	}
	lo, err := net.InterfaceByName("lo")
	if err != nil || lo.Flags&net.FlagLoopback == 0 {
		return p, errors.New("missing loopback")
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return p, err
	}
	n := 0
	for _, a := range addrs {
		ip, _, e := net.ParseCIDR(a.String())
		if e != nil {
			return p, e
		}
		if ip.To4() != nil {
			if a.String() != addr+"/30" {
				return p, errors.New("unexpected veth IPv4 address")
			}
			n++
		} else if !ip.IsLinkLocalUnicast() {
			return p, errors.New("unexpected routable veth IPv6 address")
		}
	}
	if n != 1 {
		return p, errors.New("fixture IPv4/30 missing")
	}
	for _, fam := range []string{"-4", "-6"} {
		b, e := systemRead(ctx, "ip", "-j", fam, "route", "show", "table", "all")
		var routes []struct {
			Dst string `json:"dst"`
		}
		if e != nil || json.Unmarshal(b, &routes) != nil {
			return p, errors.New("cannot attest absence of a default route")
		}
		for _, r := range routes {
			if r.Dst == "default" || r.Dst == "0.0.0.0/0" || r.Dst == "::/0" {
				return p, errors.New("default route in fixture namespace")
			}
		}
	}
	b, err := systemRead(ctx, "ip", "-d", "-j", "link", "show", "dev", dev)
	var links []struct {
		LinkInfo struct {
			Kind string `json:"info_kind"`
		} `json:"linkinfo"`
	}
	if err != nil || json.Unmarshal(b, &links) != nil || len(links) != 1 || links[0].LinkInfo.Kind != "veth" {
		return p, errors.New("not the dedicated veth")
	}
	peer, e := contents("/sys/class/net/" + dev + "/iflink")
	if e != nil {
		return p, e
	}
	p.Peer, err = strconv.Atoi(peer)
	if err != nil || p.Peer <= 0 {
		return p, errors.New("missing veth peer")
	}
	p.Index = iface.Index
	p.Dev = dev
	p.Boot, err = contents("/proc/sys/kernel/random/boot_id")
	if err != nil || len(p.Boot) != 36 {
		return p, errors.New("missing kernel boot identity")
	}
	p.NetNS, err = os.Readlink("/proc/self/ns/net")
	if err != nil {
		return p, err
	}
	p.TimeNS, err = os.Readlink("/proc/self/ns/time")
	if err != nil {
		return p, err
	}
	p.SHA, err = shaExe()
	return p, err
}

// Kernel counters only. Not a command-line IP/port sampler. The outer runner
// validates the actual applied directional qdisc profiles and joins raw evidence.
type netSample struct {
	Before int64             `json:"before_ns"`
	After  int64             `json:"after_ns"`
	Qdisc  json.RawMessage   `json:"qdisc,omitempty"`
	IPv4   map[string]uint64 `json:"ipv4,omitempty"`
	Error  string            `json:"error,omitempty"`
}
type samplesByPhase map[string]netSample

func ipMIB() map[string]uint64 {
	out := map[string]uint64{}
	for _, path := range []string{"/proc/net/snmp", "/proc/net/netstat"} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		s := bufio.NewScanner(f)
		for s.Scan() {
			header := strings.Fields(s.Text())
			if !s.Scan() {
				break
			}
			values := strings.Fields(s.Text())
			if len(header) != len(values) || len(header) < 2 || header[0] != values[0] {
				continue
			}
			for i := 1; i < len(header); i++ {
				key := strings.TrimSuffix(header[0], ":") + "." + header[i]
				switch key {
				case "Ip.InReceives", "Ip.OutRequests", "Ip.OutTransmits", "IpExt.InOctets", "IpExt.OutOctets", "Tcp.RetransSegs":
					if n, e := strconv.ParseUint(values[i], 10, 64); e == nil {
						out[key] = n
					}
				}
			}
		}
		f.Close()
	}
	return out
}
func sampleNet(ctx context.Context, client bool) netSample {
	d := "rdwn-host"
	if client {
		d = "rdwn-client"
	}
	s := netSample{Before: fns()}
	b, e := systemRead(ctx, "tc", "-s", "-j", "qdisc", "show", "dev", d)
	if e != nil || !json.Valid(b) {
		s.Error = "qdisc read failed"
	} else {
		s.Qdisc = b
	}
	s.IPv4 = ipMIB() // both roles: use each sender namespace OutOctets/OutTransmits.
	s.After = fns()
	return s
}
func netemRoot(s netSample) bool {
	var q []struct {
		Kind    string `json:"kind"`
		Root    bool   `json:"root"`
		Handle  string `json:"handle"`
		Options struct {
			Limit int
			Loss  struct{ Loss float64 } `json:"loss-random"`
			Delay struct{ Delay, Jitter float64 }
			Rate  struct{ Rate uint64 }
		} `json:"options"`
	}
	if json.Unmarshal(s.Qdisc, &q) != nil {
		return false
	}
	for _, r := range q {
		if r.Root && r.Kind == "netem" && r.Handle == "1:" && r.Options.Limit == 1000 && math.Abs(r.Options.Loss.Loss-0.05) < 1e-7 && math.Abs(r.Options.Delay.Delay-0.02) < 1e-7 && math.Abs(r.Options.Delay.Jitter-0.005) < 1e-7 && r.Options.Rate.Rate == 2500000 {
			return true
		}
	}
	return false
}

type roleHello struct {
	Proof   proof
	Pre     netSample
	Problem string
}
type seatReady struct {
	Generation uint64
	Armed      int64
	Failed     bool
}
type barrier struct {
	Seats       [fixtureN]seatReady
	ReadySample netSample
}
type schedule struct {
	Start    int64
	Deadline int64
	Tail     int64
}
type childResult struct {
	Rows     [fixtureN]cliSeat
	Net      samplesByPhase
	Teardown int64
	Done     int64
}
type pipe struct {
	net.Conn
	enc *json.Encoder
	dec *json.Decoder
}

func newPipe(f *os.File) (*pipe, error) {
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	if err = c.SetDeadline(time.Now().Add(165 * time.Second)); err != nil {
		c.Close()
		return nil, err
	}
	return &pipe{c, json.NewEncoder(c), json.NewDecoder(io.LimitReader(c, 96<<20))}, nil
}
func childPipe() (*pipe, error) {
	f := os.NewFile(3, "ls100-private")
	if f == nil {
		return nil, errors.New("no private parent socket")
	}
	defer f.Close()
	peer, err := unix.GetsockoptUcred(3, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil || peer.Pid != int32(os.Getppid()) || peer.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("not a socketpair from the live same-user parent")
	}
	dir := fmt.Sprintf("/proc/%d", peer.Pid)
	if !sameFile(dir+"/exe", "/proc/self/exe") || !sameFile(dir+"/ns/net", "/run/netns/"+serverNS) || !sameFile(dir+"/ns/time", "/proc/self/ns/time") {
		return nil, errors.New("not the owning test executable/time/server namespace")
	}
	return newPipe(f)
}
func TestLockstep100FixtureChild(t *testing.T) {
	if os.Getenv("ROOST_LOCKSTEP100_CHILD") != "private-control-v1" {
		t.Skip("private fixture child only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 155*time.Second)
	defer cancel()
	p, err := childPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	pr, err := inspectRole(ctx, true)
	hello := roleHello{Proof: pr}
	if err != nil {
		hello.Problem = err.Error()
	} else {
		hello.Pre = sampleNet(ctx, true)
		if !netemRoot(hello.Pre) {
			hello.Problem = "no dedicated uplink netem evidence"
		}
	}
	if err = p.enc.Encode(hello); err != nil || hello.Problem != "" {
		return
	}
	var boot bootMessage
	if err = p.dec.Decode(&boot); err != nil {
		t.Fatal("private bootstrap unavailable")
	}
	if (boot.Mode != "kcp" && boot.Mode != "quic") || boot.Port < 1 || boot.Port > 65535 {
		t.Fatal("invalid bounded fixture bootstrap")
	}
	seen := map[string]bool{}
	for _, key := range boot.Tickets {
		if len(key) != 64 || seen[key] {
			t.Fatal("invalid or duplicate one-use credential")
		}
		seen[key] = true
	}
	if err = childRun(ctx, p, &boot, hello.Pre); err != nil {
		t.Fatal(err)
	}
}
func childRun(ctx context.Context, p *pipe, b *bootMessage, pre netSample) error {
	var clients [fixtureN]playerRun
	samplePaths := func(which int) {
		for i := range clients {
			c := &clients[i]
			p := clientPath(c.conn)
			c.mu.Lock()
			c.r.pathCuts.set(which, p)
			c.mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	var ready barrier
	for i := range clients {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			c := &clients[i]
			err := c.open(ctx, b, i+1)
			if err != nil {
				c.r.SetupError = err.Error()
			}
			c.mu.Lock()
			ready.Seats[i] = seatReady{c.r.Generation, c.r.Armed, err != nil || c.r.ReaderEnd != 0}
			c.mu.Unlock()
		}(i)
	}
	wg.Wait()
	clear(b.Tickets[:])
	res := childResult{Net: samplesByPhase{"pre": pre}}
	ready.ReadySample = sampleNet(ctx, true)
	res.Net["ready"] = ready.ReadySample
	for i := range clients {
		c := &clients[i]
		c.mu.Lock()
		ready.Seats[i].Failed = ready.Seats[i].Failed || c.r.ReaderEnd != 0
		c.mu.Unlock()
	}
	var sc schedule
	if err := p.enc.Encode(ready); err != nil {
		return err
	}
	if err := p.dec.Decode(&sc); err != nil {
		return err
	}
	if sc.Start != 0 {
		if sc.Deadline-sc.Start != int64(16*time.Second) || sc.Tail-sc.Start != int64(18*time.Second) || sc.Start > fns() || fns()-sc.Start > int64(time.Second) {
			return errors.New("invalid launch epoch")
		}
		for i := range clients {
			if ready.Seats[i].Failed {
				return errors.New("attempt to open without all seats")
			}
			clients[i].inputs(ctx, sc.Start)
		}
		until(ctx, sc.Deadline-int64(50*time.Millisecond))
		samplePaths(0)
		until(ctx, sc.Deadline)
		samplePaths(1)
		res.Net["deadline"] = sampleNet(ctx, true)
		until(ctx, sc.Tail)
	}
	samplePaths(2)
	res.Net["tail"] = sampleNet(ctx, true)
	// No intentional socket close until BOTH roles have sampled the live tail.
	if err := p.enc.Encode("tail-sampled-v1"); err != nil {
		return err
	}
	var release string
	if err := p.dec.Decode(&release); err != nil || release != "teardown-v1" {
		return errors.New("private teardown barrier missing")
	}
	res.Teardown = fns()
	for i := range clients {
		wg.Add(1)
		go func(i int) { defer wg.Done(); c := &clients[i]; c.finish(); res.Rows[i] = c.r }(i)
	}
	wg.Wait()
	res.Done = fns()
	return p.enc.Encode(res)
}

// External raw file has no bootstrap, ticket, key, TLS session state or wire payload.
type seatMeter struct {
	Bytes    int64 `json:"bytes"`
	Messages int64 `json:"messages"`
}
type seatOutput struct {
	App                map[string]seatMeter `json:"app,omitempty"`
	Seat               int                  `json:"seat"`
	Match              string               `json:"match_id,omitempty"`
	Complete           bool                 `json:"complete"`
	Transport          string               `json:"transport,omitempty"`
	Negotiated         string               `json:"negotiated,omitempty"`
	Fallback           *bool                `json:"fallback"`
	FallbackAtDeadline *bool                `json:"fallback_by_deadline"`
	Applied            []frameSample        `json:"applied"`
	Snapshots          []snapshotSample     `json:"snapshots"`
	Errors             []issue              `json:"errors"`
	Closes             []closeEvent         `json:"closes"`
	Server             *srvSeat             `json:"server,omitempty"`
	Client             *cliSeat             `json:"client,omitempty"`
}
type runClock struct {
	ID         string `json:"id"`
	OS         string `json:"os"`
	Boot       string `json:"boot_id,omitempty"`
	Start      int64  `json:"start_ns,omitempty"`
	Ready      int64  `json:"ready_ns,omitempty"`
	Deadline   int64  `json:"deadline_ns,omitempty"`
	Tail       int64  `json:"tail_target_ns,omitempty"`
	End        int64  `json:"end_ns,omitempty"`
	ClientStop int64  `json:"client_teardown_start_ns,omitempty"`
	GateStop   int64  `json:"server_stop_start_ns,omitempty"`
}
type runReport struct {
	Schema            string                    `json:"schema"`
	RunID             string                    `json:"run_id"`
	Target            string                    `json:"target"`
	Build             map[string]string         `json:"build"`
	Scenario          map[string]any            `json:"scenario"`
	Match             map[string]any            `json:"match"`
	Clock             runClock                  `json:"clock"`
	Roles             map[string]proof          `json:"roles"`
	Network           map[string]samplesByPhase `json:"network_raw"`
	Traffic           map[string]any            `json:"traffic"`
	AuthorityComplete bool                      `json:"authority_complete"`
	Authority         []frameSample             `json:"authority"`
	Seats             [fixtureN]seatOutput      `json:"seats"`
	Errors            []issue                   `json:"errors"`
	SetupErrors       []issue                   `json:"setup_errors"`
}

func freshReport(mode string) (*runReport, error) {
	id, err := freshHex(12)
	if err != nil {
		return nil, err
	}
	r := &runReport{Schema: fixtureSchema, RunID: id, Target: mode, Build: map[string]string{}, Scenario: map[string]any{"fixture": traceSHA, "frames": 320, "tick_ns": 50000000, "first_tick_offset_ns": 25000000, "score_first": 41, "score_last": 200, "deadline_rule": "ready+16s inclusive; tail target ready+18s, teardown reported separately", "input_hz": 20, "inputs_per_seat": 200, "input_phase": "seat offset (seat-1)*500000 ns; first 40 warmup, last 160 scored", "login_loss_policy": "loss5 from before admission; no fixture retries", "max_parallel_joins": 8}, Match: map[string]any{}, Clock: runClock{ID: "CLOCK_MONOTONIC", OS: "linux"}, Roles: map[string]proof{}, Network: map[string]samplesByPhase{"down": {}, "up": {}}, Traffic: map[string]any{"app_boundary": "client successful writes and received game packets, payload bytes only, first application data through reader stop; no auth/control/headers; no IP estimates"}, Errors: []issue{}, SetupErrors: []issue{}}
	for i := range r.Seats {
		r.Seats[i].Seat = i + 1
	}
	return r, nil
}
func validSource(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == s
}
func TestLockstep100Fixture(t *testing.T) {
	mode := os.Getenv("ROOST_LOCKSTEP100_MODE")
	if mode == "" {
		t.Skip("requires dedicated fixed network fixture")
	}
	if mode != "kcp" && mode != "quic" {
		t.Fatal("mode must be kcp or quic")
	}
	out := os.Getenv("ROOST_LOCKSTEP100_OUT")
	if !filepath.IsAbs(out) {
		t.Fatal("raw output must be a fresh absolute path")
	}
	r, err := freshReport(mode)
	if err != nil {
		t.Fatal(err)
	}
	if s := os.Getenv("ROOST_LOCKSTEP100_SOURCE_SHA256"); s != "" {
		if !validSource(s) {
			t.Fatal("invalid runner source digest")
		}
		r.Build["source_sha256"] = s
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 170*time.Second)
	defer cancel()
	err = parentRun(ctx, r, t.TempDir())
	if err != nil {
		if r.Clock.Ready == 0 {
			r.SetupErrors = append(r.SetupErrors, issue{fns(), err.Error()})
		} else {
			r.Errors = append(r.Errors, issue{fns(), err.Error()})
		}
	}
	r.Clock.End = fns()
	if e := json.NewEncoder(f).Encode(r); e != nil {
		t.Fatal(e)
	}
	if e := f.Sync(); e != nil {
		t.Fatal(e)
	}
	if err != nil {
		t.Fatal(err)
	}
}
func verifyProof(s, c proof) bool {
	return s.Boot != "" && s.Boot == c.Boot && s.TimeNS != "" && s.TimeNS == c.TimeNS && s.NetNS != "" && c.NetNS != "" && s.NetNS != c.NetNS && s.Peer == c.Index && c.Peer == s.Index && s.SHA == c.SHA && validSource(s.SHA)
}
func parentRun(ctx context.Context, r *runReport, privateDir string) (ret error) {
	pr, err := inspectRole(ctx, false)
	if err != nil {
		return err
	}
	r.Roles["server"] = pr
	r.Scenario["role_gomaxprocs"] = runtime.GOMAXPROCS(0)
	r.Build["server_sha256"] = pr.SHA
	r.Clock.Boot = pr.Boot
	r.Clock.Start = fns() // pre-admission capture, not the simultaneous opening epoch.
	pre := sampleNet(ctx, false)
	r.Network["down"]["pre"] = pre
	if !netemRoot(pre) {
		return errors.New("no dedicated downlink netem evidence")
	}
	ip, err := fixedTool("ip")
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	our := os.NewFile(uintptr(pair[0]), "fixture-parent")
	theirs := os.NewFile(uintptr(pair[1]), "fixture-child")
	defer theirs.Close()
	p, err := newPipe(our)
	our.Close()
	if err != nil {
		return err
	}
	defer p.Close()
	childCtx, kill := context.WithCancel(ctx)
	defer kill()
	cmd := exec.CommandContext(childCtx, ip, "netns", "exec", clientNS, exe, "-test.run=^TestLockstep100FixtureChild$", "-test.count=1", "-test.timeout=3m")
	cmd.Env = []string{"ROOST_LOCKSTEP100_CHILD=private-control-v1", "GOMAXPROCS=" + strconv.Itoa(runtime.GOMAXPROCS(0)), "LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.ExtraFiles = []*os.File{theirs}
	if err = cmd.Start(); err != nil {
		return err
	}
	theirs.Close()
	waited := false
	defer func() {
		if !waited {
			p.Close()
			kill()
			_ = cmd.Wait()
		}
	}()
	var hello roleHello
	if err = p.dec.Decode(&hello); err != nil {
		return errors.New("private child preflight missing")
	}
	r.Roles["client"] = hello.Proof
	r.Network["up"]["pre"] = hello.Pre
	if hello.Problem != "" {
		return fmt.Errorf("child preflight: %s", hello.Problem)
	}
	if !verifyProof(pr, hello.Proof) || !netemRoot(hello.Pre) {
		return errors.New("client/server peer, boot, clock, build or qdisc differs")
	}
	r.Build["client_sha256"] = hello.Proof.SHA
	var g fixtureGate
	var b bootMessage
	var child *childResult
	defer func() {
		if g.server != nil {
			stop, done := context.WithTimeout(context.Background(), 10*time.Second)
			r.Clock.GateStop = fns()
			e := g.server.Stop(stop)
			done()
			if e != nil {
				ret = errors.Join(ret, e)
			}
		}
		if g.room != nil {
			r.Authority = g.room.authority()
			g.room.close()
		}
		mergeEvidence(r, &g, child)
	}()
	if err = g.start(r.Target, privateDir, &b); err != nil {
		return err
	}
	r.Match = map[string]any{"id": fixtureMatchID, "count": 1, "implementation": "framework/sync/lockstep.Match", "seat_count": fixtureN}
	if err = p.enc.Encode(b); err != nil {
		return errors.New("could not deliver private fixture bootstrap")
	}
	clear(b.Tickets[:])
	var ready barrier
	if err = p.dec.Decode(&ready); err != nil {
		return errors.New("missing per-seat barrier observations")
	}
	r.Network["up"]["ready"] = ready.ReadySample
	ok := netemRoot(ready.ReadySample)
	for _, seat := range ready.Seats {
		ok = ok && !seat.Failed && seat.Generation != 0 && seat.Armed > 0
	}
	if ok {
		select {
		case <-g.all:
		case <-time.After(6 * time.Second):
			ok = false
		case <-ctx.Done():
			ok = false
		}
	}
	r.Network["down"]["ready"] = sampleNet(ctx, false)
	ok = ok && netemRoot(r.Network["down"]["ready"]) && g.rt.SessionCount() == fixtureN
	g.mu.Lock()
	for i, h := range g.seats {
		ok = ok && h.Join != 0 && h.Closed == 0 && h.Generation == ready.Seats[i].Generation
	}
	g.mu.Unlock()
	var sc schedule
	if ok {
		sc.Start = fns()
		sc.Deadline = sc.Start + int64(16*time.Second)
		sc.Tail = sc.Start + int64(18*time.Second)
		r.Clock.Ready, r.Clock.Deadline, r.Clock.Tail = sc.Start, sc.Deadline, sc.Tail
	}
	if err = p.enc.Encode(sc); err != nil {
		return errors.New("could not release private barrier")
	}
	if ok {
		snap := make(chan netSample, 1)
		go func() {
			until(ctx, sc.Deadline-int64(50*time.Millisecond))
			g.samplePaths(0)
			until(ctx, sc.Deadline)
			g.samplePaths(1)
			snap <- sampleNet(ctx, false)
		}()
		for i := 0; i < 320; i++ {
			target := sc.Start + 25000000 + int64(i)*50000000
			if !until(ctx, target) || fns() >= sc.Tail {
				r.Errors = append(r.Errors, issue{fns(), "tick schedule interrupted before full trace"})
				break
			}
			if e := g.room.tickAt(ctx, target); e != nil {
				r.Errors = append(r.Errors, issue{fns(), fmt.Sprintf("authoritative Tick frame %d: %v", i+1, e)})
				var committed *committedTickError
				if errors.As(e, &committed) {
					continue
				} // the authority row exists; do NOT retry its slot
				break
			}
		}
		r.Network["down"]["deadline"] = <-snap
		until(ctx, sc.Tail)
	}
	g.samplePaths(2)
	r.Network["down"]["tail"] = sampleNet(ctx, false)
	var sampled string
	if err = p.dec.Decode(&sampled); err != nil || sampled != "tail-sampled-v1" {
		return errors.New("child tail observation missing")
	}
	if err = p.enc.Encode("teardown-v1"); err != nil {
		return errors.New("teardown barrier release failed")
	}
	var result childResult
	if err = p.dec.Decode(&result); err != nil {
		return errors.New("missing final child report")
	}
	child = &result
	r.Network["up"] = result.Net
	r.Clock.ClientStop = result.Teardown
	err = cmd.Wait()
	waited = true
	if err != nil {
		return errors.New("fixture child did not exit cleanly")
	}
	if !ok {
		return errors.New("no opening: not all 100 authenticated seat lifetimes and readers simultaneously ready")
	}
	return nil
}
func nonnil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
func mergeEvidence(r *runReport, g *fixtureGate, c *childResult) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var up, down appCount
	covered := 0
	for i := range r.Seats {
		out := &r.Seats[i]
		h := g.seats[i]
		h.Received = nonnil(h.Received)
		h.Accepted = nonnil(h.Accepted)
		h.Errors = nonnil(h.Errors)
		out.Server = &h
		out.Errors = []issue{}
		out.Closes = []closeEvent{}
		if h.Join > 0 {
			out.Match = fixtureMatchID
		}
		var clientStop int64
		if c != nil && c.Rows[i].Seat == i+1 {
			x := c.Rows[i]
			clientStop = x.Stop
			if x.Armed > 0 {
				out.Applied = nonnil(x.Applied)
				out.Snapshots = nonnil(x.Snapshots)
			}
			x.Applied = nil
			x.Snapshots = nil
			out.Client = &x
			if x.Close != nil {
				out.Closes = append(out.Closes, *x.Close)
			}
			if r.Clock.Ready != 0 {
				out.Errors = append(out.Errors, x.Errors...)
			}
			identity := x.Generation != 0 && x.Generation == h.Generation && h.Join != 0 && x.Auth != 0
			proto := x.Initial.protocol()
			if identity && proto != "" && proto == h.Initial.protocol() {
				out.Transport = proto
				if proto == "kcp" {
					out.Negotiated = "RD05"
				} else if x.ALPN != "" {
					out.Negotiated = x.ALPN
				}
				out.FallbackAtDeadline = deadlineFallback(r.Clock.Deadline, h.pathCuts, x.pathCuts, h.Initial, x.Initial)
				// Full-observation stratum through the last live tail snapshots, before
				// intentional teardown. Never infer fallback from standby socket bytes.
				f := tookTCP(x.Initial, x.Prior, x.Cut, x.Tail, h.Initial, h.Prior, h.Cut, h.Tail)
				if f || x.Tail != nil && h.Tail != nil {
					out.Fallback = &f
				}
			}
			out.Complete = r.Clock.Ready > 0 && identity && x.Armed > 0 && x.ReaderEnd >= r.Clock.Deadline && x.Stop >= r.Clock.Deadline
			for _, e := range x.Errors {
				if e.NS <= r.Clock.Deadline {
					out.Complete = false
				}
			}
			if x.Armed > 0 && x.Up != nil && x.Down != nil {
				out.App = map[string]seatMeter{"up": {x.Up.Bytes, x.Up.Messages}, "down": {x.Down.Bytes, x.Down.Messages}}
				covered++
				up.Bytes += x.Up.Bytes
				up.Messages += x.Up.Messages
				down.Bytes += x.Down.Bytes
				down.Messages += x.Down.Messages
			}
		}
		if r.Clock.Ready != 0 {
			out.Errors = append(out.Errors, h.Errors...)
		}
		if h.Closed != 0 {
			why := h.Cause
			if why == "" {
				why = "Gate closed its authenticated session"
			}
			expected := (clientStop > 0 && h.Closed >= clientStop) || (r.Clock.GateStop > 0 && h.Closed >= r.Clock.GateStop)
			out.Closes = append(out.Closes, closeEvent{h.Closed, why, expected, "server"})
		}
	}
	if covered == fixtureN {
		r.Traffic["up"] = up
		r.Traffic["down"] = down
	}
	r.Traffic["measured_client_count"] = covered
	r.AuthorityComplete = r.Clock.Ready != 0 && len(r.Authority) == 320
}
