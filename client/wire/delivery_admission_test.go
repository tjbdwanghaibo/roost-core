package wire_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// admissionRow 是 client/spec/relay-delivery-admission.json 的一行：一条上行消息和 relay 是否受理。
// meta 用 DL1 元数据自己的 JSON 写法（64 位整数是十进制字符串），body 是正文字节数。
type admissionRow struct {
	Name string            `json:"name"`
	Kind uint8             `json:"kind"`
	Meta wire.DeliveryMeta `json:"meta"`
	Body int               `json:"body"`
	OK   bool              `json:"ok"`
}

// admissionRows 给每类上行消息一条合规的基准，再逐个字段翻转（有值的清零、没值的填上），
// 最后补上限、文本和取值关系的边界。三端 SDK 的本地校验都对这一份结果。
func admissionRows() []admissionRow {
	type base struct {
		name string
		kind uint8
		meta wire.DeliveryMeta
		body int
	}
	bases := []base{
		{"intent", wire.DeliveryIntent, wire.DeliveryMeta{Request: "i-1", Msg: 101}, 3},
		{"event", wire.DeliveryEvent, wire.DeliveryMeta{Request: "e-1", Stream: "play", Msg: 201}, 3},
		{"latest", wire.DeliveryLatest, wire.DeliveryMeta{Key: "ball/pose", Msg: 202, Version: 7}, 3},
		{"delta", wire.DeliveryDelta, wire.DeliveryMeta{Key: "ball/pose", Msg: 203, Version: 7, Base: 6}, 3},
		{"transient", wire.DeliveryTransient, wire.DeliveryMeta{Msg: 204, TTL: 500}, 3},
		{"applied", wire.DeliveryApplied, wire.DeliveryMeta{Stream: "play", Cursor: 42}, 0},
		{"resume", wire.DeliveryResume, wire.DeliveryMeta{Stream: "play", Cursor: 42}, 0},
		{"group", wire.DeliveryGroup, wire.DeliveryMeta{Group: "blue", Slots: []uint32{1, 3}}, 0},
		{"checkpoint", wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 42}, 3},
		{"ready", wire.DeliveryReady, wire.DeliveryMeta{Cursor: 42}, 0},
		{"query", wire.DeliveryQuery, wire.DeliveryMeta{Request: "e-1"}, 0},
		{"receipt", wire.DeliveryReceipt, wire.DeliveryMeta{Request: "e-1"}, 0},
		{"reject_intent", wire.DeliveryRejectIntent, wire.DeliveryMeta{Ref: "i-2", From: 3}, 0},
		{"need_full", wire.DeliveryNeedFull, wire.DeliveryMeta{Key: "ball/pose", Msg: 203}, 0},
	}
	// 每个字段的翻转：有值就清零，没值就填一个普通值。
	flips := []struct {
		name string
		flip func(*wire.DeliveryMeta, *int)
	}{
		{"request", func(m *wire.DeliveryMeta, _ *int) { m.Request = toggle(m.Request, "r-9") }},
		{"stream", func(m *wire.DeliveryMeta, _ *int) { m.Stream = toggle(m.Stream, "side") }},
		{"key", func(m *wire.DeliveryMeta, _ *int) { m.Key = toggle(m.Key, "k") }},
		{"group", func(m *wire.DeliveryMeta, _ *int) { m.Group = toggle(m.Group, "red") }},
		{"code", func(m *wire.DeliveryMeta, _ *int) { m.Code = toggle(m.Code, "committed") }},
		{"ref", func(m *wire.DeliveryMeta, _ *int) { m.Ref = toggle(m.Ref, "i-9") }},
		{"msg", func(m *wire.DeliveryMeta, _ *int) { m.Msg = toggle(m.Msg, 9) }},
		{"target", func(m *wire.DeliveryMeta, _ *int) { m.Target = toggle(m.Target, 2) }},
		{"from", func(m *wire.DeliveryMeta, _ *int) { m.From = toggle(m.From, 4) }},
		{"slots", func(m *wire.DeliveryMeta, _ *int) {
			if len(m.Slots) != 0 {
				m.Slots = nil
			} else {
				m.Slots = []uint32{2}
			}
		}},
		{"epoch", func(m *wire.DeliveryMeta, _ *int) { m.Epoch = toggle(m.Epoch, 9) }},
		{"cursor", func(m *wire.DeliveryMeta, _ *int) { m.Cursor = toggle(m.Cursor, 5) }},
		{"version", func(m *wire.DeliveryMeta, _ *int) { m.Version = toggle(m.Version, 8) }},
		{"base", func(m *wire.DeliveryMeta, _ *int) { m.Base = toggle(m.Base, 1) }},
		{"after", func(m *wire.DeliveryMeta, _ *int) { m.After = toggle(m.After, 4) }},
		{"generation", func(m *wire.DeliveryMeta, _ *int) { m.Generation = toggle(m.Generation, 2) }},
		{"ttl", func(m *wire.DeliveryMeta, _ *int) { m.TTL = toggle(m.TTL, 250) }},
		{"body", func(_ *wire.DeliveryMeta, body *int) { *body = toggle(*body, 3) }},
	}
	var rows []admissionRow
	add := func(name string, kind uint8, meta wire.DeliveryMeta, body int) {
		rows = append(rows, admissionRow{Name: name, Kind: kind, Meta: meta, Body: body})
	}
	for _, b := range bases {
		add(b.name, b.kind, b.meta, b.body)
		for _, f := range flips {
			meta, body := b.meta, b.body
			meta.Slots = append([]uint32(nil), b.meta.Slots...)
			f.flip(&meta, &body)
			add(b.name+"/flip_"+f.name, b.kind, meta, body)
		}
	}
	add("unknown_kind_0", 0, wire.DeliveryMeta{Request: "i-1", Msg: 101}, 0)
	add("unknown_kind_15", 15, wire.DeliveryMeta{Request: "i-1", Msg: 101}, 0)

	// 收件范围与 After。
	event := wire.DeliveryMeta{Request: "e-1", Stream: "play", Msg: 201}
	latest := wire.DeliveryMeta{Key: "ball/pose", Msg: 202, Version: 7}
	add("event/target", wire.DeliveryEvent, with(event, func(m *wire.DeliveryMeta) { m.Target = 2 }), 3)
	add("event/group_only", wire.DeliveryEvent, with(event, func(m *wire.DeliveryMeta) { m.Group = "blue" }), 3)
	add("event/target_and_group", wire.DeliveryEvent, with(event, func(m *wire.DeliveryMeta) { m.Target, m.Group = 2, "blue" }), 3)
	add("event/resolves_intent", wire.DeliveryEvent, with(event, func(m *wire.DeliveryMeta) { m.From, m.Ref = 3, "i-2" }), 3)
	add("latest/after_stream_target", wire.DeliveryLatest, with(latest, func(m *wire.DeliveryMeta) { m.After, m.Stream, m.Target = 4, "play", 2 }), 3)
	add("latest/after_stream_only", wire.DeliveryLatest, with(latest, func(m *wire.DeliveryMeta) { m.After, m.Stream = 4, "play" }), 3)
	add("latest/after_target_only", wire.DeliveryLatest, with(latest, func(m *wire.DeliveryMeta) { m.After, m.Target = 4, 2 }), 3)
	add("latest/after_stream_group", wire.DeliveryLatest, with(latest, func(m *wire.DeliveryMeta) { m.After, m.Stream, m.Group = 4, "play", "blue" }), 3)
	add("transient/after_stream_target", wire.DeliveryTransient, wire.DeliveryMeta{Msg: 204, TTL: 500, After: 4, Stream: "play", Target: 2}, 3)

	// 版本与 TTL 的取值关系。
	delta := wire.DeliveryMeta{Key: "ball/pose", Msg: 203, Version: 7, Base: 6}
	add("delta/base_equals_version", wire.DeliveryDelta, with(delta, func(m *wire.DeliveryMeta) { m.Base = 7 }), 3)
	add("delta/base_above_version", wire.DeliveryDelta, with(delta, func(m *wire.DeliveryMeta) { m.Base = 8 }), 3)
	add("delta/base_first", wire.DeliveryDelta, with(delta, func(m *wire.DeliveryMeta) { m.Base = 1 }), 3)
	add("transient/ttl_max", wire.DeliveryTransient, wire.DeliveryMeta{Msg: 204, TTL: wire.DeliveryMaxTTL}, 3)
	add("transient/ttl_over_max", wire.DeliveryTransient, wire.DeliveryMeta{Msg: 204, TTL: wire.DeliveryMaxTTL + 1}, 3)

	// 保留流。
	const authority = wire.DeliveryAuthorityStream
	add("event/authority_stream", wire.DeliveryEvent, with(event, func(m *wire.DeliveryMeta) { m.Stream = authority }), 3)
	add("latest/authority_stream", wire.DeliveryLatest, with(latest, func(m *wire.DeliveryMeta) { m.Stream = authority }), 3)
	add("transient/authority_stream", wire.DeliveryTransient, wire.DeliveryMeta{Msg: 204, TTL: 500, Stream: authority}, 3)
	add("need_full/authority_stream", wire.DeliveryNeedFull, wire.DeliveryMeta{Key: "ball/pose", Msg: 203, Stream: authority}, 0)
	add("applied/authority_stream", wire.DeliveryApplied, wire.DeliveryMeta{Stream: authority, Cursor: 42}, 0)
	add("resume/authority_stream", wire.DeliveryResume, wire.DeliveryMeta{Stream: authority, Cursor: 42}, 0)
	add("checkpoint/authority_stream", wire.DeliveryCheckpoint, wire.DeliveryMeta{Stream: authority, Cursor: 42}, 3)
	add("ready/authority_stream", wire.DeliveryReady, wire.DeliveryMeta{Stream: authority, Cursor: 42}, 0)
	add("checkpoint/other_stream", wire.DeliveryCheckpoint, wire.DeliveryMeta{Stream: "play", Cursor: 42}, 3)
	add("ready/other_stream", wire.DeliveryReady, wire.DeliveryMeta{Stream: "play", Cursor: 42}, 0)
	add("resume/discovery", wire.DeliveryResume, wire.DeliveryMeta{}, 0)
	add("resume/discovery_with_cursor", wire.DeliveryResume, wire.DeliveryMeta{Cursor: 42}, 0)
	add("applied/first", wire.DeliveryApplied, wire.DeliveryMeta{Stream: "play"}, 0)

	// 文本：上限按 UTF-8 字节数算，不是字符数；不许控制字符。
	texts := []struct{ name, text string }{
		{"ascii_128_bytes", strings.Repeat("a", 128)},
		{"ascii_129_bytes", strings.Repeat("a", 129)},
		{"cjk_126_bytes", strings.Repeat("球", 42)},
		{"cjk_128_bytes", strings.Repeat("球", 42) + "ab"},
		{"cjk_129_bytes", strings.Repeat("球", 43)},
		{"emoji_128_bytes", strings.Repeat("🎲", 32)},
		{"emoji_129_bytes", strings.Repeat("🎲", 32) + "a"},
		{"space", "a b"},
		{"tab", "a\tb"},
		{"newline", "a\nb"},
		{"nul", "a\x00b"},
		{"unit_separator", "a\x1fb"},
		{"delete", "a\x7fb"},
		{"c1_control", "a\u0080b"},
	}
	for _, tc := range texts {
		add("text/request/"+tc.name, wire.DeliveryIntent, wire.DeliveryMeta{Request: tc.text, Msg: 101}, 3)
		add("text/stream/"+tc.name, wire.DeliveryEvent, with(event, func(m *wire.DeliveryMeta) { m.Stream = tc.text }), 3)
		add("text/key/"+tc.name, wire.DeliveryLatest, with(latest, func(m *wire.DeliveryMeta) { m.Key = tc.text }), 3)
		add("text/group/"+tc.name, wire.DeliveryGroup, wire.DeliveryMeta{Group: tc.text, Slots: []uint32{1}}, 0)
		add("text/ref/"+tc.name, wire.DeliveryRejectIntent, wire.DeliveryMeta{Ref: tc.text, From: 3}, 0)
	}

	// 正文与席位数的上限。
	slots := func(n int) []uint32 {
		out := make([]uint32, n)
		for i := range out {
			out[i] = uint32(i + 1)
		}
		return out
	}
	add("group/no_slots", wire.DeliveryGroup, wire.DeliveryMeta{Group: "blue"}, 0)
	add("group/slots_max", wire.DeliveryGroup, wire.DeliveryMeta{Group: "blue", Slots: slots(wire.DeliveryMaxSlots)}, 0)
	add("group/slots_over_max", wire.DeliveryGroup, wire.DeliveryMeta{Group: "blue", Slots: slots(wire.DeliveryMaxSlots + 1)}, 0)
	add("intent/empty_body", wire.DeliveryIntent, wire.DeliveryMeta{Request: "i-1", Msg: 101}, 0)
	add("latest/body_max", wire.DeliveryLatest, latest, wire.DeliveryMaxAssembly)
	add("latest/body_over_max", wire.DeliveryLatest, latest, wire.DeliveryMaxAssembly+1)
	add("checkpoint/body_max", wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 42}, wire.DeliveryMaxAssembly)
	add("checkpoint/body_over_max", wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 42}, wire.DeliveryMaxAssembly+1)

	for i := range rows {
		rows[i].OK = wire.DeliveryAdmissible(rows[i].Kind, rows[i].Meta, rows[i].Body)
	}
	return rows
}

func toggle[T comparable](current, value T) T {
	var zero T
	if current != zero {
		return zero
	}
	return value
}

func with(m wire.DeliveryMeta, change func(*wire.DeliveryMeta)) wire.DeliveryMeta {
	change(&m)
	return m
}

func TestDeliveryAdmissionGolden(t *testing.T) {
	rows := admissionRows()
	var want bytes.Buffer
	want.WriteString("[\n")
	names := map[string]bool{}
	for i, row := range rows {
		if names[row.Name] {
			t.Fatalf("duplicate row name %q", row.Name)
		}
		names[row.Name] = true
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		sep := ","
		if i == len(rows)-1 {
			sep = ""
		}
		fmt.Fprintf(&want, "  %s%s\n", line, sep)
	}
	want.WriteString("]\n")
	const path = "../spec/relay-delivery-admission.json"
	if *updateGolden {
		if err := os.WriteFile(path, want.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("%s is out of date; run go test ./client/wire -run TestDeliveryAdmissionGolden -update", path)
	}
	// 文件要能原样读回同一批用例，另外两端的测试就是这样用它的。
	var back []admissionRow
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatal(err)
	}
	accepted := 0
	for i, row := range back {
		if ok := wire.DeliveryAdmissible(row.Kind, row.Meta, row.Body); ok != row.OK || row.Name != rows[i].Name {
			t.Fatalf("row %q read back: admissible=%v, file says %v", row.Name, ok, row.OK)
		}
		if row.OK {
			accepted++
		}
	}
	if accepted < 30 || len(back)-accepted < 100 {
		t.Fatalf("golden covers %d accepted and %d rejected rows; both sides must stay represented", accepted, len(back)-accepted)
	}
}

// 文本必须是合法的 UTF-8：写不进 JSON 样例，这里单独守。
func TestDeliveryAdmissionRejectsIllFormedText(t *testing.T) {
	if wire.DeliveryAdmissible(wire.DeliveryIntent, wire.DeliveryMeta{Request: "a\xffb", Msg: 1}, 0) {
		t.Fatal("ill-formed request text was admitted")
	}
	if !wire.DeliveryAdmissible(wire.DeliveryIntent, wire.DeliveryMeta{Request: "a�b", Msg: 1}, 0) {
		t.Fatal("a well-formed replacement character was refused")
	}
}
