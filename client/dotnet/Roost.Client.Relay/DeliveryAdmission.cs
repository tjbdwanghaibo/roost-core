using System;

namespace Roost.Client.Relay
{
    /// <summary>
    /// DL1 上行消息的准入规则，与 relay 逐条一致，也与 Go SDK 的 wire.DeliveryAdmissible 相同；跨语言样例在
    /// client/spec/relay-delivery-admission.json。只看消息本身，不看角色、任期和房间状态：SDK 在写出、入队之前
    /// 用它判一遍，不合规则的发布当场失败，不必等 relay 回 rejected。
    /// </summary>
    internal static class DeliveryAdmission
    {
        /// <summary>Request、Stream、Key、Group、Ref 各自的 UTF-8 字节数上限。</summary>
        internal const int MaxText = 128;
        /// <summary>Transient 的 TTL 上限，毫秒。</summary>
        internal const uint MaxTtl = 60000;
        /// <summary>一条消息里 Slots 的个数上限。</summary>
        internal const int MaxSlots = 1024;
        /// <summary>relay 保留的恢复流，业务发布和 Applied 不能用。</summary>
        internal const string AuthorityStream = "authority";

        // 元数据里由发送方填写的字段，一位一个。Epoch、Generation 由句柄填，Code 只出现在下行，都不在这里。
        private const int Request = 1, Stream = 1 << 1, Key = 1 << 2, Group = 1 << 3, Ref = 1 << 4, Msg = 1 << 5, Target = 1 << 6, From = 1 << 7,
            Slots = 1 << 8, Cursor = 1 << 9, Version = 1 << 10, Base = 1 << 11, After = 1 << 12, Ttl = 1 << 13;

        /// <summary>每类上行消息可以带的字段；返回 -1 的类型（Receipt、未知类型）只能由 relay 下发。</summary>
        private static int Allowed(DeliveryKind kind)
        {
            switch (kind)
            {
                case DeliveryKind.Intent: return Request | Msg;
                case DeliveryKind.Event: return Request | Stream | Group | Ref | Msg | Target | From;
                case DeliveryKind.Latest: return Key | Stream | Group | Msg | Target | After | Version;
                case DeliveryKind.Delta: return Key | Stream | Group | Msg | Target | After | Version | Base;
                case DeliveryKind.Transient: return Stream | Group | Msg | Target | After | Ttl;
                case DeliveryKind.Applied: case DeliveryKind.Resume: case DeliveryKind.Checkpoint: case DeliveryKind.Ready: return Cursor | Stream;
                case DeliveryKind.Group: return Group | Slots;
                case DeliveryKind.Query: return Request;
                case DeliveryKind.RejectIntent: return From | Ref;
                case DeliveryKind.NeedFull: return Stream | Group | Key | Version | Msg | Target | From;
                default: return -1;
            }
        }

        /// <summary>没给的字段按零值算：null、空串、0、空数组是同一回事。</summary>
        private static bool Has(string? s) => !string.IsNullOrEmpty(s);

        private static int Fields(DeliveryMeta m) =>
            (Has(m.Request) ? Request : 0) | (Has(m.Stream) ? Stream : 0) | (Has(m.Key) ? Key : 0) | (Has(m.Group) ? Group : 0) | (Has(m.Ref) ? Ref : 0) |
            (m.Msg != 0 ? Msg : 0) | (m.Target != 0 ? Target : 0) | (m.From != 0 ? From : 0) | (m.Slots != null && m.Slots.Length != 0 ? Slots : 0) |
            (m.Cursor != 0 ? Cursor : 0) | (m.Version != 0 ? Version : 0) | (m.Base != 0 ? Base : 0) | (m.After != 0 ? After : 0) | (m.TTL != 0 ? Ttl : 0);

        /// <summary>
        /// 名字类文本：编成 UTF-8 不超过 MaxText 字节（按字节数，不是 string.Length），没有控制字符（码点小于 0x20 或等于 0x7f；
        /// 0x80–0x9f 允许），没有孤立代理项（编不成 UTF-8，对应另两端拒绝非法 UTF-8）。
        /// </summary>
        private static bool Text(string? s)
        {
            if (s == null) return true;
            int bytes = 0;
            for (int i = 0; i < s.Length && bytes <= MaxText; i++)
            {
                char ch = s[i];
                if (ch < 0x20 || ch == 0x7f) return false;
                if (ch < 0x80) bytes++;
                else if (ch < 0x800) bytes += 2;
                else if (!char.IsSurrogate(ch)) bytes += 3;
                else if (char.IsHighSurrogate(ch) && i + 1 < s.Length && char.IsLowSurrogate(s[i + 1])) { bytes += 4; i++; }
                else return false;
            }
            return bytes <= MaxText;
        }

        /// <summary>
        /// relay 会不会受理这样一条上行消息：kind 是消息类型，m 是发送方填的元数据，bodyLength 是正文字节数。
        /// 规则分三层：所有类型共用的上限与文本要求；每类消息必填的字段和取值关系；每类消息之外的字段必须为零。
        /// Epoch、Generation 不参与判断。
        /// </summary>
        internal static bool Admissible(DeliveryKind kind, DeliveryMeta m, int bodyLength)
        {
            if (m == null) throw new ArgumentNullException(nameof(m));
            int allowed = Allowed(kind);
            if (allowed < 0 || bodyLength > DeliveryChunks.MaxAssembly || (m.Slots != null && m.Slots.Length > MaxSlots) || Has(m.Code)) return false;
            if (!Text(m.Request) || !Text(m.Stream) || !Text(m.Key) || !Text(m.Group) || !Text(m.Ref)) return false;
            // 单席和组是两种收件范围，不能同时给。
            if (m.Target != 0 && Has(m.Group)) return false;
            // 保留流只出现在检查点、Ready，以及候选对恢复流的 Resume。
            bool authority = m.Stream == AuthorityStream;
            if (authority && kind != DeliveryKind.Checkpoint && kind != DeliveryKind.Ready && kind != DeliveryKind.Resume) return false;
            // After 是某一个席位在该流上的序号，各席互不相同，只能配单席 Target 和具名流。
            if (m.After != 0 && (!Has(m.Stream) || m.Target == 0)) return false;
            // 正文只属于业务发布和检查点；检查点必须有正文。
            if (kind >= DeliveryKind.Applied && (kind == DeliveryKind.Checkpoint) != (bodyLength != 0)) return false;
            if ((Fields(m) & ~allowed) != 0) return false;
            switch (kind)
            {
                case DeliveryKind.Intent: return Has(m.Request) && m.Msg != 0;
                // Ref 与 From 一起给，表示这条事件了结哪个席位的哪条意图。
                case DeliveryKind.Event: return Has(m.Request) && Has(m.Stream) && m.Msg != 0 && (m.From == 0) == !Has(m.Ref);
                case DeliveryKind.Latest: return Has(m.Key) && m.Version != 0 && m.Msg != 0;
                case DeliveryKind.Delta: return Has(m.Key) && m.Version != 0 && m.Msg != 0 && m.Base != 0 && m.Base < m.Version;
                case DeliveryKind.Transient: return m.Msg != 0 && m.TTL != 0 && m.TTL <= MaxTtl;
                case DeliveryKind.Applied: return Has(m.Stream);
                // 不带流名的 Resume 是全局发现，不能带游标。
                case DeliveryKind.Resume: return Has(m.Stream) || m.Cursor == 0;
                case DeliveryKind.Group: return Has(m.Group);
                case DeliveryKind.Checkpoint: case DeliveryKind.Ready: return !Has(m.Stream) || authority;
                case DeliveryKind.Query: return Has(m.Request);
                case DeliveryKind.RejectIntent: return m.From != 0 && Has(m.Ref);
                case DeliveryKind.NeedFull: return Has(m.Key) && m.Msg != 0;
                default: return false;
            }
        }

        /// <summary>
        /// 发送与入队共用的入口：字段不合规则是调用方的错误，抛 ArgumentException。正文超过组装上限属于大小类失败，
        /// 由调用处的大小检查报 InvalidDataException，这里按上限截断后只判字段。
        /// </summary>
        internal static void Require(DeliveryKind kind, DeliveryMeta m, int bodyLength)
        {
            if (!Admissible(kind, m, Math.Min(bodyLength, DeliveryChunks.MaxAssembly))) throw new ArgumentException("Invalid DL1 " + kind + " fields.");
        }
    }
}
