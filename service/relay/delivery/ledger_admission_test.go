package delivery

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// SDK 在本地用 wire.DeliveryAdmissible 预判 relay 的准入。这里守住两边不走样：同一条上行消息，
// SDK 说能发的 relay 一定受理，SDK 说不能发的 relay 一定拒绝。

func TestSDKAdmissionLimitsMatchTheLedger(t *testing.T) {
	if wire.DeliveryMaxText != maxName || wire.DeliveryMaxTTL != maxTTL || wire.DeliveryMaxSlots != maxSeats ||
		wire.DeliveryAuthorityStream != authorityStream {
		t.Fatal("client/wire admission limits drifted from the ledger's")
	}
}

// 跨语言样例是 TS、C# 两端校验的唯一依据，每一行的结论都要与 relay 的准入一致。
func TestSharedAdmissionVectorsMatchTheLedger(t *testing.T) {
	data, err := os.ReadFile("../../../client/spec/relay-delivery-admission.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name string            `json:"name"`
		Kind uint8             `json:"kind"`
		Meta wire.DeliveryMeta `json:"meta"`
		Body int               `json:"body"`
		OK   bool              `json:"ok"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no shared admission vectors")
	}
	body := make([]byte, wire.DeliveryMaxAssembly+1)
	for _, row := range rows {
		if got := validateMeta(wire.DeliveryMessage{Kind: row.Kind, Meta: row.Meta, Body: body[:row.Body]}); got != row.OK {
			t.Errorf("%s: ledger admits=%v, shared vector says %v", row.Name, got, row.OK)
		}
	}
}

// 样例只列得出有限的行。这里把每个字段的几种取值按类型全部组合一遍，逐条对照两边的结论。
func TestSDKAdmissionAgreesWithTheLedgerOnEveryFieldCombination(t *testing.T) {
	long := strings.Repeat("a", maxName+1)
	texts := []string{"", "x", authorityStream, long, "a\tb"}
	plain := []string{"", "x"}
	slots := [][]uint32{nil, {1}, make([]uint32, maxSeats+1)}
	body := make([]byte, wire.DeliveryMaxAssembly+1)
	bodies := []int{0, 1, len(body)}
	type pair struct{ version, base uint64 }
	versions := []pair{{0, 0}, {7, 0}, {7, 6}, {7, 7}, {7, 8}, {0, 1}}
	checked, accepted := 0, 0
	for kind := uint8(0); kind <= wire.DeliveryNeedFull+1; kind++ {
		for _, request := range plain {
			for _, stream := range texts {
				for _, key := range plain {
					for _, group := range plain {
						for _, ref := range plain {
							for flags := 0; flags < 1<<6; flags++ {
								bit := func(i int) uint32 { return uint32(flags >> i & 1) }
								for _, ttl := range []uint32{0, 1, maxTTL, maxTTL + 1} {
									for _, v := range versions {
										for _, slot := range slots {
											for _, n := range bodies {
												m := wire.DeliveryMeta{
													Request: request, Stream: stream, Key: key, Group: group, Ref: ref,
													Msg: bit(0), Target: bit(1), From: bit(2),
													Cursor: uint64(bit(3)), After: uint64(bit(4)), Epoch: uint64(bit(5)),
													Version: v.version, Base: v.base, TTL: ttl, Slots: slot,
												}
												ledger := validateMeta(wire.DeliveryMessage{Kind: kind, Meta: m, Body: body[:n]})
												if sdk := wire.DeliveryAdmissible(kind, m, n); sdk != ledger {
													m.Slots = m.Slots[:min(len(m.Slots), 2)]
													t.Fatalf("kind %d body %d slots %d meta %+v: SDK admits=%v, ledger admits=%v", kind, n, len(slot), m, sdk, ledger)
												}
												checked++
												if ledger {
													accepted++
												}
											}
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	// 其余文本字段的上限与控制字符、Code、Generation 各自单独翻一次，不再与上面相乘。
	for kind := uint8(0); kind <= wire.DeliveryNeedFull+1; kind++ {
		for _, text := range []string{long, "a\tb", "a\x7fb", "a\xffb", strings.Repeat("球", 43), authorityStream} {
			for field := 0; field < 6; field++ {
				m := wire.DeliveryMeta{Request: "r", Stream: "s", Key: "k", Ref: "f", Msg: 1, From: 1, Version: 7, Base: 6, TTL: 1}
				*[]*string{&m.Request, &m.Stream, &m.Key, &m.Group, &m.Ref, &m.Code}[field] = text
				m.Generation = uint64(field)
				for _, n := range bodies[:2] {
					ledger := validateMeta(wire.DeliveryMessage{Kind: kind, Meta: m, Body: body[:n]})
					if sdk := wire.DeliveryAdmissible(kind, m, n); sdk != ledger {
						t.Fatalf("kind %d body %d meta %+v: SDK admits=%v, ledger admits=%v", kind, n, m, sdk, ledger)
					}
					checked++
				}
			}
		}
	}
	if accepted < 200 {
		t.Fatalf("only %d of %d combinations were admitted; the sweep no longer reaches the accepting side", accepted, checked)
	}
	t.Logf("%d combinations, %d admitted", checked, accepted)
}
