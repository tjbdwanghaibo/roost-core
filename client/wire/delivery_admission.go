package wire

import (
	"strings"
	"unicode/utf8"
)

// DL1 上行准入用到的固定上限。relay 按这些值受理，三端 SDK 在本地按同样的值先判一遍。
const (
	DeliveryMaxText         = 128         // Request、Stream、Key、Group、Ref 各自的 UTF-8 字节数上限
	DeliveryMaxTTL          = 60000       // Transient 的 TTL 上限，毫秒
	DeliveryMaxSlots        = 1024        // 一条消息里 Slots 的个数上限
	DeliveryAuthorityStream = "authority" // relay 保留的恢复流，业务发布和 Applied 不能用
)

// 元数据里由发送方填写的字段，一位一个。Epoch、Generation 由 SDK 按句柄填，Code 只出现在下行，都不在这里。
const (
	fieldRequest = 1 << iota
	fieldStream
	fieldKey
	fieldGroup
	fieldRef
	fieldMsg
	fieldTarget
	fieldFrom
	fieldSlots
	fieldCursor
	fieldVersion
	fieldBase
	fieldAfter
	fieldTTL
)

// deliveryAllowed 是每类上行消息可以带的字段。表里没有的类型（如 Receipt）只能由 relay 下发。
var deliveryAllowed = map[uint8]int{
	DeliveryIntent:       fieldRequest | fieldMsg,
	DeliveryEvent:        fieldRequest | fieldStream | fieldGroup | fieldRef | fieldMsg | fieldTarget | fieldFrom,
	DeliveryLatest:       fieldKey | fieldStream | fieldGroup | fieldMsg | fieldTarget | fieldAfter | fieldVersion,
	DeliveryDelta:        fieldKey | fieldStream | fieldGroup | fieldMsg | fieldTarget | fieldAfter | fieldVersion | fieldBase,
	DeliveryTransient:    fieldStream | fieldGroup | fieldMsg | fieldTarget | fieldAfter | fieldTTL,
	DeliveryApplied:      fieldCursor | fieldStream,
	DeliveryResume:       fieldCursor | fieldStream,
	DeliveryGroup:        fieldGroup | fieldSlots,
	DeliveryCheckpoint:   fieldCursor | fieldStream,
	DeliveryReady:        fieldCursor | fieldStream,
	DeliveryQuery:        fieldRequest,
	DeliveryRejectIntent: fieldFrom | fieldRef,
	DeliveryNeedFull:     fieldStream | fieldGroup | fieldKey | fieldVersion | fieldMsg | fieldTarget | fieldFrom,
}

func deliveryFields(m DeliveryMeta) int {
	used := 0
	set := func(present bool, field int) {
		if present {
			used |= field
		}
	}
	set(m.Request != "", fieldRequest)
	set(m.Stream != "", fieldStream)
	set(m.Key != "", fieldKey)
	set(m.Group != "", fieldGroup)
	set(m.Ref != "", fieldRef)
	set(m.Msg != 0, fieldMsg)
	set(m.Target != 0, fieldTarget)
	set(m.From != 0, fieldFrom)
	set(len(m.Slots) != 0, fieldSlots)
	set(m.Cursor != 0, fieldCursor)
	set(m.Version != 0, fieldVersion)
	set(m.Base != 0, fieldBase)
	set(m.After != 0, fieldAfter)
	set(m.TTL != 0, fieldTTL)
	return used
}

func deliveryText(s string) bool {
	return len(s) <= DeliveryMaxText && utf8.ValidString(s) &&
		strings.IndexFunc(s, func(r rune) bool { return r < ' ' || r == 127 }) < 0
}

// DeliveryAdmissible 报告 relay 会不会受理这样一条上行 DL1 消息：kind 是消息类型，m 是发送方填的元数据，
// body 是正文字节数。它与 relay 的准入规则逐条一致，只看消息本身，不看角色、任期和房间状态；
// SDK 在写出之前调用它，不合规则的发布当场返回错误，不必等 relay 回 rejected。
//
// 规则分三层：所有类型共用的上限与文本要求；每类消息必填的字段和取值关系；每类消息之外的字段必须为零。
// Epoch、Generation 不参与判断。
func DeliveryAdmissible(kind uint8, m DeliveryMeta, body int) bool {
	allowed, uplink := deliveryAllowed[kind]
	if !uplink || body > DeliveryMaxAssembly || len(m.Slots) > DeliveryMaxSlots || m.Code != "" {
		return false
	}
	for _, s := range [...]string{m.Request, m.Stream, m.Key, m.Group, m.Ref} {
		if !deliveryText(s) {
			return false
		}
	}
	// 单席和组是两种收件范围，不能同时给。
	if m.Target != 0 && m.Group != "" {
		return false
	}
	// 保留流只出现在检查点、Ready，以及候选对恢复流的 Resume。
	if m.Stream == DeliveryAuthorityStream && kind != DeliveryCheckpoint && kind != DeliveryReady && kind != DeliveryResume {
		return false
	}
	// After 是某一个席位在该流上的序号，各席互不相同，只能配单席 Target 和具名流。
	if m.After != 0 && (m.Stream == "" || m.Target == 0) {
		return false
	}
	// 正文只属于业务发布和检查点；检查点必须有正文。
	if kind >= DeliveryApplied && (kind == DeliveryCheckpoint) != (body != 0) {
		return false
	}
	if deliveryFields(m)&^allowed != 0 {
		return false
	}
	switch kind {
	case DeliveryIntent:
		return m.Request != "" && m.Msg != 0
	case DeliveryEvent:
		// Ref 与 From 一起给，表示这条事件了结哪个席位的哪条意图。
		return m.Request != "" && m.Stream != "" && m.Msg != 0 && (m.From == 0) == (m.Ref == "")
	case DeliveryLatest:
		return m.Key != "" && m.Version != 0 && m.Msg != 0
	case DeliveryDelta:
		return m.Key != "" && m.Version != 0 && m.Msg != 0 && m.Base != 0 && m.Base < m.Version
	case DeliveryTransient:
		return m.Msg != 0 && m.TTL != 0 && m.TTL <= DeliveryMaxTTL
	case DeliveryApplied:
		return m.Stream != ""
	case DeliveryResume:
		// 不带流名的 Resume 是全局发现，不能带游标。
		return m.Stream != "" || m.Cursor == 0
	case DeliveryGroup:
		return m.Group != ""
	case DeliveryCheckpoint, DeliveryReady:
		return m.Stream == "" || m.Stream == DeliveryAuthorityStream
	case DeliveryQuery:
		return m.Request != ""
	case DeliveryRejectIntent:
		return m.From != 0 && m.Ref != ""
	case DeliveryNeedFull:
		return m.Key != "" && m.Msg != 0
	}
	return false
}
