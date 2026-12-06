package roost

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/internal/configschema"
)

func TestPlayerDualConfigDeclaration(t *testing.T) {
	for _, m := range []Manifest{gateManifestNamed("gate", "game"), webSocketManifest(false)} {
		schema := playerGateSchemaFor(m)
		for _, section := range []struct {
			schema         configschema.Schema
			prefix, listen string
		}{
			{schema, "player_access.gate.quic.", "always"},
			{playerTCPSchemaFor(m), "player_access.tcp.quic.", "player_access.tcp.enabled"},
		} {
			addr, ok := section.schema.Lookup(section.prefix + "addr")
			if !ok || addr.Starter || addr.Listen != section.listen {
				t.Fatalf("QUIC opt-in listener: %+v", addr)
			}
			for _, key := range []string{"tls_cert_file", "tls_key_file", "failover_timeout", "resident_bytes"} {
				if _, ok := section.schema.Lookup(section.prefix + key); !ok {
					t.Fatalf("missing %s%s", section.prefix, key)
				}
			}
			for _, key := range []string{"private_key", "kcp_tuning.disable_repair", "kcp_tuning.max_repair_copies", "kcp_tuning.kcp_ack_batch", "kcp_tuning.dual_ack_every", "kcp_tuning.dual_ack_max_delay"} {
				if _, ok := section.schema.Lookup(section.prefix + key); ok {
					t.Fatalf("KCP-only key %s unexpectedly exposed in QUIC settings", key)
				}
			}
		}
		private, ok := schema.Lookup("player_access.gate.dual.private_key")
		if !ok || !private.Secret || !private.SecretOptional || private.Starter || private.Default != "" {
			t.Fatalf("private key must be secret, optional when disabled, and never generated: %+v", private)
		}
		addr, ok := schema.Lookup("player_access.gate.dual.addr")
		if !ok || addr.Listen != "always" || addr.Starter || addr.Default != "" {
			t.Fatalf("dual listener must be opt-in and participate in collision checks: %+v", addr)
		}
		game, err := serviceConfigSchema(m, "game")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := game.Lookup(addr.Name); ok {
			t.Fatal("Game Ingress unexpectedly reads the Gate dual listener")
		}
		if err := schema.Check(configschema.NewMapSource(map[string]any{}), true); err != nil {
			t.Fatalf("disabled dual changed production configuration requirements: %v", err)
		}
		problems := listenAddrProblems([]serviceConfigDocument{listenDocument(t, m, "gate", map[string]any{
			"player_access": map[string]any{"gate": map[string]any{"addr": ":7000", "dual": map[string]any{"addr": ":7000"}}},
		})}, allFrameworkConfigSchema())
		if len(problems) != 1 || !strings.Contains(problems[0], "player_access.gate.dual.addr") {
			t.Fatalf("same-port collision = %v", problems)
		}
		server := renderPlayerTCPServer(m)
		for _, rendered := range []string{server, renderPlayerTCPGuide(), playerGateConfigSection(m)} {
			for _, old := range []string{"kcp_tuning", "KCPTuning", "disable_repair", "max_repair_copies", "kcp_ack_batch", "dual_ack_every", "dual_ack_max_delay"} {
				if strings.Contains(rendered, old) {
					t.Errorf("generated source, instructions or starter config still advertises %s", old)
				}
			}
		}
		for _, want := range []string{"mod.inner=gatewiring.NewGateMod(gateOptionsFromConfig(settings))", "options.TCP.Dual=" + renderPlayerDualConfig("settings.Gate.Dual"), "func (mod *GateMod) DualAddr() string"} {
			if !strings.Contains(server, want) {
				t.Fatalf("generated Gate does not use its dual settings: missing %q", want)
			}
		}
	}
}

// 同一工程在 add gate 前后各编译一次：普通模板并不声明 gateConfig，不能拿 Gate 模板替它做验收。
func TestGeneratedPlayerRejectsUnknownTransportKeys(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles embedded TCP and standalone Gate packages")
	}
	root, roost, _ := moduleProject(t, "transportkeys")
	roost("module", "add", "login")
	for _, section := range []string{"tcp", "gate"} {
		t.Run(section, func(t *testing.T) {
			if section == "gate" {
				roost("add", "gate")
			}
			test := strings.ReplaceAll(generatedPlayerUnknownKeysTest, "@@SECTION@@", section)
			writeProjectFile(t, root, "internal/access/player/tcp/unknown_keys_test.go", test)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "go", "test", "-mod=mod", "-count=1", "-run", "^TestRejectUnknownTransportKeys$", "./internal/access/player/tcp")
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "GOWORK=off")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("generated %s config: %v\n%s", section, err, out)
			}
		})
	}
}

const generatedPlayerUnknownKeysTest = `package tcp

import (
 "strings"
 "testing"
 "github.com/spf13/viper"
 "github.com/tjbdwanghaibo/roost-core/framework/app"
)

func TestRejectUnknownTransportKeys(t *testing.T) {
 const section="@@SECTION@@"
 load:=func(v *viper.Viper) error { var settings @@SECTION@@Config; return app.LoadConfig(v,&settings) }
  for _,transport:=range []string{"dual","quic"} {
   // Disabled listeners and enabled parent TCP must run the same schema check.
   for _,enabled:=range []bool{false,true} {
    v:=viper.New(); v.SetConfigType("yaml")
    if enabled && section=="tcp" {v.Set("player_access.tcp.enabled",true)}
    if enabled && section=="gate" {
     v.Set("player_access.gate.dual.addr",":7400"); v.Set("player_access.gate.dual.private_key",strings.Repeat("01",32))
    }
    if err:=load(v);err!=nil {t.Fatalf("omitted tuning on %s.%s: %v",section,transport,err)}
    for _,tc:=range []struct{key,value string}{
     {"disable_repair","true"}, {"max_repair_copies","0"}, {"kcp_ack_batch","1"}, {"dual_ack_every","1"}, {"dual_ack_max_delay","1ms"}, {"unknown_option","false"},
    } {
     yaml:="player_access:\n  "+section+":\n    "+transport+":\n      kcp_tuning:\n        "+tc.key+": "+tc.value+"\n"
     if err:=v.ReadConfig(strings.NewReader(yaml));err!=nil {t.Fatal(err)}
     want:="player_access."+section+"."+transport+".kcp_tuning."+tc.key
     if err:=load(v);err==nil || !strings.Contains(err.Error(),want+" is not a known key") {t.Errorf("enabled=%t: %s: %v",enabled,want,err)}
    }
   }
  }
}
`

// 真实生成工程：编译完整服务、执行 --check-config，再运行生成配置到 TCPServer 的 socket 路径。
// NATS/etcd 不在此替身鉴权回归内；这里守住生成器的配置透传与启动前拒绝规则。
func TestGeneratedPlayerDualConfiguration(t *testing.T) {
	if testing.Short() {
		t.Skip("generates and compiles a Gate project and opens loopback sockets")
	}
	root, roost, _ := moduleProject(t, "dualgate")
	roost("module", "add", "login", "enter", "portal")
	roost("add", "gate")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	plain, cleanup := newProjectProcess(ctx, root)
	defer cleanup()
	const configPath = "configs/service/config.gate.yaml"
	if err := plain.checkConfig("gate", configPath); err != nil {
		t.Fatalf("plain Gate with dual disabled: %v", err)
	}
	// WebSocket 与 Dual 同时声明时，两段 ValidateConfig 都必须生效。
	roost("add", "transport", "websocket")
	process, cleanupWS := newProjectProcess(ctx, root)
	defer cleanupWS()
	original := readProjectFile(t, root, configPath)
	setDual := func(body string) {
		t.Helper()
		const anchor = "  gate:\n"
		if strings.Count(original, anchor) != 1 {
			t.Fatal("missing Gate configuration anchor")
		}
		writeProjectFile(t, root, configPath, strings.Replace(original, anchor, anchor+body, 1))
	}
	const key = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	addrLine := regexp.MustCompile(`(?m)^  gate:\n(?:    .*\n)*?    addr: (\S+)`).FindStringSubmatch(original)
	if addrLine == nil {
		t.Fatal("missing player_access.gate.addr in the generated configuration")
	}
	gateAddr := addrLine[1]
	certFile, keyFile := generatedGateTestCertificate(t)
	quicSettings := "    quic:\n      addr: 127.0.0.1:7401\n      tls_cert_file: " + certFile + "\n      tls_key_file: " + keyFile + "\n"
	for _, tc := range []struct{ name, body, want string }{
		{"disabled", "", ""},
		{"valid QUIC certificate", quicSettings, ""},
		{"missing QUIC certificate", "    quic:\n      addr: 127.0.0.1:7401\n", "tls_cert_file"},
		{"Dual and QUIC collision", quicSettings + "    dual:\n      addr: 127.0.0.1:7401\n      private_key: " + key + "\n", "player_access.gate.quic.addr"},
		{"missing key", "    dual:\n      addr: 127.0.0.1:7400\n", "player_access.gate.dual"},
		{"bad key", "    dual:\n      addr: 127.0.0.1:7400\n      private_key: broken\n", "private key"},
		{"bad address", "    dual:\n      addr: malformed\n      private_key: " + key + "\n", "host:port"},
		{"bad budget", "    dual:\n      addr: 127.0.0.1:7400\n      private_key: " + key + "\n      max_buffered_bytes: 1\n", "capacity"},
		{"bad timeout", "    dual:\n      addr: 127.0.0.1:7400\n      private_key: " + key + "\n      session_timeout: 100ms\n", "timeout"},
		{"valid", "    dual:\n      addr: 127.0.0.1:7400\n      private_key: " + key + "\n", ""},
		// 以下两条规则（与原 TCP 同端口、bulk 通道放不下最大帧）由 gateway.ValidateTCPConfig 检查，启动前也必须拒绝。
		{"same port as tcp", "    dual:\n      addr: " + gateAddr + "\n      private_key: " + key + "\n", "player_access.gate.dual.addr"},
		// 525360 = Gate 最大帧（512KiB + 16B 头）加 33 个分块头：放得下帧本身，但 bulk 通道还要给实时通道留一块。
		{"bulk lane too small", "    dual:\n      addr: 127.0.0.1:7400\n      private_key: " + key + "\n      max_buffered_bytes: 525360\n", "player_access.gate.dual.max_buffered_bytes"},
		{"valid dual bad websocket", "    dual:\n      addr: 127.0.0.1:7400\n      private_key: " + key + "\n    websocket:\n      trusted_proxies: 0.0.0.0/0\n", "player_access.gate.websocket.trusted_proxies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setDual(tc.body)
			err := process.checkConfig("gate", configPath)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("--check-config = %v, want %q", err, tc.want)
			}
		})
	}
	writeProjectFile(t, root, "internal/access/player/tcp/dual_generated_test.go", generatedPlayerDualTest)
	writeProjectFile(t, root, "internal/access/player/tcp/quic_generated_test.go", generatedPlayerQUICTest)
	cmd := exec.CommandContext(ctx, "go", "test", "-mod=mod", "-race", "-count=1", "-timeout=45s", "-v", "-run", "^TestGenerated(Dual|QUIC)ConfigSocket$", "./internal/access/player/tcp")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off", "ROOST_TEST_TLS_CERT="+certFile, "ROOST_TEST_TLS_KEY="+keyFile)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generated dual socket test: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "--- PASS: TestGeneratedDualConfigSocket") || !strings.Contains(string(output), "--- PASS: TestGeneratedQUICConfigSocket") || strings.Contains(string(output), "--- SKIP") {
		t.Fatalf("generated test did not run:\n%s", output)
	}
	t.Log(string(output))
	// 检查命令覆盖主进程编译；额外编译所有工程包，避免只测接入包漏掉生成调用方。
	cmd = exec.CommandContext(ctx, "go", "build", "-mod=readonly", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated project build: %v\n%s", err, output)
	}
	t.Logf("generated project verified at %s", filepath.Base(root))
}

const generatedPlayerDualTest = `package tcp

import (
 "context"
 "net"
 "reflect"
 "testing"
 "time"
 "github.com/spf13/viper"
 "github.com/tjbdwanghaibo/roost-core/client/wire"
 "github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
 "github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
 "github.com/tjbdwanghaibo/roost-core/robot/transport"
 "github.com/tjbdwanghaibo/roost-core/framework/app"
)

func TestGeneratedDualConfigSocket(t *testing.T) {
 private,public,err:=dualconn.GenerateKey();if err!=nil {t.Fatal(err)}
 expected:=gateway.DualConfig{Addr:"127.0.0.1:0",PrivateKey:private,MaxSessions:16,MaxSessionsPerIP:4,MaxBufferedBytes:1<<20,ResidentBytes:8<<20,HandshakeTimeout:2*time.Second,FailoverTimeout:200*time.Millisecond,SessionTimeout:4*time.Second}
 cfg:=viper.New()
 cfg.Set("player_access.gate.addr","127.0.0.1:0")
 cfg.Set("player_access.gate.advertise_addr","127.0.0.1:7000")
 for key,value:=range map[string]any{"addr":expected.Addr,"private_key":private,"max_sessions":16,"max_sessions_per_ip":4,"max_buffered_bytes":1<<20,"resident_bytes":8<<20,"handshake_timeout":"2s","failover_timeout":"200ms","session_timeout":"4s"} {cfg.Set("player_access.gate.dual."+key,value)}
 var settings gateConfig
 if err:=app.LoadConfig(cfg,&settings);err!=nil {t.Fatal(err)}
 options:=gateOptionsFromConfig(settings)
 if !reflect.DeepEqual(options.TCP.Dual,expected) {t.Fatalf("dual fields lost during configuration: got %+v",options.TCP.Dual)}
 server,err:=gateway.NewTCPServer(options.TCP,func(_ context.Context,_ gateway.Session,id,seq uint32,_ wire.PayloadKind,body []byte)(any,error){return &gateway.TCPResponse{MessageID:id+1,Sequence:seq,Payload:body},nil},gateway.AuthenticatorFunc(func(context.Context,string,net.Addr)(gateway.Principal,error){return gateway.Principal{PlayerID:1,SessionID:"generated-dual",ServerID:1},nil}))
 if err!=nil {t.Fatal(err)}
 if err:=server.Start();err!=nil {t.Fatal(err)}
 defer func(){ctx,cancel:=context.WithTimeout(context.Background(),time.Second);defer cancel();if err:=server.Stop(ctx);err!=nil {t.Error(err)}}()
 conn,err:=transport.Dial(context.Background(),transport.Config{Type:transport.PlayerDualType,Endpoint:server.DualAddr().String(),Dual:transport.PlayerDualConfig{ServerPublicKey:public}})
 if err!=nil {t.Fatal(err)}
 defer conn.Close()
 timeout:=time.AfterFunc(5*time.Second,func(){_ = conn.Close()});defer timeout.Stop()
 if err:=conn.WritePackets([]*transport.Packet{transport.AuthPacket("ticket")});err!=nil {t.Fatal(err)}
 ack,err:=conn.ReadPacket();if err!=nil || ack.MsgID!=0 {t.Fatalf("ack=%+v err=%v",ack,err)}
 if err:=conn.WritePackets([]*transport.Packet{{MsgID:100,Seq:77,Payload:[]byte("generated-dual")}});err!=nil {t.Fatal(err)}
 response,err:=conn.ReadPacket();if err!=nil || response.MsgID!=101 || response.Seq!=77 || string(response.Payload)!="generated-dual" {t.Fatalf("response=%+v err=%v",response,err)}
}
`

func generatedGateTestCertificate(t *testing.T) (string, string) {
	t.Helper()
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	certificate := server.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(certificate.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

const generatedPlayerQUICTest = `package tcp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/robot"
	"github.com/tjbdwanghaibo/roost-core/robot/transport"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"net"
	"os"
	"testing"
	"time"
)

func TestGeneratedQUICConfigSocket(t *testing.T) {
	certPath, keyPath := os.Getenv("ROOST_TEST_TLS_CERT"), os.Getenv("ROOST_TEST_TLS_KEY")
	pem, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("invalid fixture certificate")
	}
	for _, section := range []string{"player_access.gate.", "player_access.tcp."} {
		t.Run(section, func(t *testing.T) {
			cfg := viper.New()
			cfg.Set(section+"addr", "127.0.0.1:0")
			cfg.Set(section+"quic.addr", "127.0.0.1:0")
			cfg.Set(section+"quic.tls_cert_file", certPath)
			cfg.Set(section+"quic.tls_key_file", keyPath)
			cfg.Set(section+"quic.max_sessions", 16)
			cfg.Set(section+"quic.max_sessions_per_ip", 8)
			var config gateway.TCPConfig
			if section == "player_access.gate." {
				// Keep both dedicated ports enabled on the same Gate instance.
				private, _, err := dualconn.GenerateKey()
				if err != nil {
					t.Fatal(err)
				}
				cfg.Set(section+"dual.addr", "127.0.0.1:0")
				cfg.Set(section+"dual.private_key", private)
				var settings gateConfig
				if err := app.LoadConfig(cfg, &settings); err != nil {
					t.Fatal(err)
				}
				config = gateOptionsFromConfig(settings).TCP
			} else {
				cfg.Set(section+"enabled", true)
				var err error
				config, err = configFromViper(cfg)
				if err != nil {
					t.Fatal(err)
				}
			}
			if config.QUIC.MaxSessions != 16 || config.QUIC.MaxSessionsPerIP != 8 || config.QUIC.TLSCertFile != certPath || config.QUIC.TLSKeyFile != keyPath {
				t.Fatal("QUIC config did not reach Gate")
			}
			server, err := gateway.NewTCPServer(config, func(_ context.Context, _ gateway.Session, id, seq uint32, kind wire.PayloadKind, body []byte) (any, error) {
				return &gateway.TCPResponse{MessageID: id + 1, Sequence: seq, Payload: body}, nil
			}, gateway.AuthenticatorFunc(func(context.Context, string, net.Addr) (gateway.Principal, error) {
				return gateway.Principal{PlayerID: 1, SessionID: "generated-quic", ServerID: 1}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if err = server.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := server.Stop(ctx); err != nil {
					t.Error(err)
				}
			}()
			if section == "player_access.gate." && (server.DualAddr() == nil || server.DualAddr().String() == server.QUICAddr().String()) {
				t.Fatal("KCP and QUIC listeners must coexist on separate ports")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			clientConfig := transport.Config{Type: transport.PlayerQUICType, Endpoint: server.QUICAddr().String(), TLSConfig: &tls.Config{RootCAs: roots, ServerName: "wrong.example.test"}}
			if raw, err := transport.Dial(ctx, clientConfig); err == nil {
				_ = raw.Close()
				t.Fatal("incorrect TLS hostname accepted")
			}
			clientConfig.TLSConfig.ServerName = "" // use the endpoint's verified IP SAN
			if section == "player_access.gate." {
				// Scene aliases carry the deployment TLS trust and mode; the embedded case exercises the built-in type.
				const alias = "generated-gate-player-quic"
				if err := robot.RegisterPlayerQUICDialer(alias, transport.PlayerDualConfig{Mode: dualconn.Hybrid}, clientConfig.TLSConfig); err != nil {
					t.Fatal(err)
				}
				clientConfig = transport.Config{Type: alias, Endpoint: clientConfig.Endpoint}
			}
			raw, err := transport.Dial(ctx, clientConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
			defer stop()
			if err = raw.WritePackets([]*transport.Packet{transport.AuthPacket("ticket")}); err != nil {
				t.Fatal(err)
			}
			ack, err := raw.ReadPacket()
			if err != nil || ack.MsgID != 0 || ack.Seq != 0 {
				t.Fatalf("auth ACK=%+v err=%v", ack, err)
			}
			player := raw.(*transport.PlayerConn)
			stats, ok := player.DualStats()
			if !ok || !stats.QUIC || stats.Active != dualconn.UDP {
				t.Fatalf("QUIC primary unavailable: %+v", stats)
			}
			if err = player.MigrateQUIC(ctx, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}); err != nil {
				t.Fatal(err)
			}
			for _, value := range []string{"request", string(bytes.Repeat([]byte("data"), 8192))} {
				body, err := proto.Marshal(wrapperspb.String(value))
				if err != nil {
					t.Fatal(err)
				}
				if err = raw.WritePackets([]*transport.Packet{{MsgID: 100, Seq: 77, Payload: body}}); err != nil {
					t.Fatal(err)
				}
				response, err := raw.ReadPacket()
				if err != nil || response.MsgID != 101 || response.Seq != 77 {
					t.Fatalf("response=%+v err=%v", response, err)
				}
				var decoded wrapperspb.StringValue
				if err = proto.Unmarshal(response.Payload, &decoded); err != nil || decoded.Value != value {
					t.Fatal("corrupt protobuf response", err)
				}
			}
		})
	}
}
`
