using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.Globalization;
using System.IO;
using System.Linq;
using System.Text;

namespace Roost.Client.Relay
{
    public enum DeliveryKind : byte
    {
        Intent = 1, Event, Latest, Delta, Transient, Applied, Resume, Group, Checkpoint, Ready, Query, Receipt, RejectIntent, NeedFull
    }

    public sealed class DeliveryMeta
    {
        public string Request { get; set; } = "";
        public string Stream { get; set; } = "";
        public string Key { get; set; } = "";
        public string Group { get; set; } = "";
        public string Code { get; set; } = "";
        public string Ref { get; set; } = "";
        public uint Msg { get; set; }
        public uint Target { get; set; }
        public uint From { get; set; }
        public uint[] Slots { get; set; } = Array.Empty<uint>();
        public ulong Epoch { get; set; }
        public ulong Cursor { get; set; }
        public ulong Version { get; set; }
        public ulong Base { get; set; }
        public ulong After { get; set; }
        public ulong Generation { get; set; }
        public uint TTL { get; set; }
    }

    public sealed class DeliveryMessage
    {
        public DeliveryKind Kind { get; }
        public DeliveryMeta Meta { get; }
        public ReadOnlyMemory<byte> Body { get; }
        public DeliveryMessage(DeliveryKind kind, DeliveryMeta meta, ReadOnlyMemory<byte> body = default)
        { Kind = kind; Meta = meta ?? throw new ArgumentNullException(nameof(meta)); Body = body; }
    }

    /// <summary>DL1 正文编解码，不含 RS 帧头。SDK 运行时也适用于 Unity 的 netstandard2.1。</summary>
    public static class DeliveryCodec
    {
        public const int MaxMetaBytes = 4096;
        private static readonly Encoding Utf8 = new UTF8Encoding(false, true);
        private static readonly CultureInfo Inv = CultureInfo.InvariantCulture;

        private static void CheckKind(DeliveryKind kind)
        {
            if (kind < DeliveryKind.Intent || kind > DeliveryKind.NeedFull) throw new InvalidDataException("Invalid DL1 kind.");
        }

        private static void CheckTarget(DeliveryMeta m)
        {
            if (m.Target != 0 && !string.IsNullOrEmpty(m.Group)) throw new InvalidDataException("DL1 target and group are mutually exclusive.");
        }

        private static string? S(string s) => string.IsNullOrEmpty(s) ? null : s.Length <= MaxMetaBytes ? s : throw new InvalidDataException("DL1 string too long.");
        private static string? U64(ulong n) => n == 0 ? null : n.ToString(Inv);
        private static object? U32(uint n) => n == 0 ? (object?)null : (long)n;

        public static byte[] Encode(DeliveryMessage message)
        {
            CheckKind(message.Kind);
            var m = message.Meta;
            CheckTarget(m);
            if ((m.Slots?.Length ?? 0) > MaxMetaBytes / 2) throw new InvalidDataException("DL1 slots too long.");
            var json = MiniJson.WriteObject(new Dictionary<string, object?>
            {
                ["request"] = S(m.Request), ["stream"] = S(m.Stream), ["key"] = S(m.Key), ["group"] = S(m.Group), ["code"] = S(m.Code), ["ref"] = S(m.Ref),
                ["msg"] = U32(m.Msg), ["target"] = U32(m.Target), ["from"] = U32(m.From),
                ["slots"] = m.Slots == null || m.Slots.Length == 0 ? null : new RawJson("[" + string.Join(",", m.Slots.Select(n => n.ToString(Inv))) + "]"),
                ["epoch"] = U64(m.Epoch), ["cursor"] = U64(m.Cursor), ["version"] = U64(m.Version), ["base"] = U64(m.Base), ["after"] = U64(m.After),
                ["generation"] = U64(m.Generation), ["ttl"] = U32(m.TTL),
            });
            byte[] meta;
            try { meta = Utf8.GetBytes(json); }
            catch (EncoderFallbackException error) { throw new InvalidDataException("Invalid DL1 Unicode string.", error); }
            if (meta.Length > MaxMetaBytes) throw new InvalidDataException("DL1 metadata too long.");
            var data = new byte[checked(4 + meta.Length + message.Body.Length)];
            data[0] = 1; data[1] = (byte)message.Kind;
            BinaryPrimitives.WriteUInt16BigEndian(data.AsSpan(2), (ushort)meta.Length);
            meta.CopyTo(data, 4); message.Body.Span.CopyTo(data.AsSpan(4 + meta.Length));
            return data;
        }

        private static string Text(object? v)
        {
            if (!(v is string s)) throw new InvalidDataException("DL1 expected a JSON string.");
            try { Utf8.GetByteCount(s); } // Also reject unpaired surrogate escapes.
            catch (EncoderFallbackException e) { throw new InvalidDataException("Invalid DL1 Unicode string.", e); }
            return s;
        }

        internal static ulong Decimal64(object? v)
        {
            if (!(v is string s) || !ulong.TryParse(s, NumberStyles.None, Inv, out var n) || s != n.ToString(Inv))
                throw new InvalidDataException("DL1 expected a canonical decimal uint64 string.");
            return n;
        }

        private static uint Number(object? v)
        {
            if (!(v is JsonNumber number) || !uint.TryParse(number.Text, NumberStyles.None, Inv, out var n))
                throw new InvalidDataException("DL1 expected a uint32 number.");
            return n;
        }

        public static DeliveryMessage Decode(ReadOnlySpan<byte> data)
        {
            if (data.Length < 4 || data[0] != 1) throw new InvalidDataException("Invalid DL1 header.");
            var kind = (DeliveryKind)data[1]; CheckKind(kind);
            int n = BinaryPrimitives.ReadUInt16BigEndian(data.Slice(2));
            if (n > MaxMetaBytes || n > data.Length - 4) throw new InvalidDataException("Invalid DL1 metadata length.");
            string json;
            try { json = Utf8.GetString(data.Slice(4, n)); }
            catch (DecoderFallbackException error) { throw new InvalidDataException("Invalid DL1 UTF-8.", error); }
            var fields = MiniJson.Parse(json) as JsonObject ?? throw new InvalidDataException("DL1 metadata must be an object.");
            var m = new DeliveryMeta();
            foreach (var f in fields.Values)
            {
                switch (f.Key)
                {
                    case "request": m.Request = Text(f.Value); break;
                    case "stream": m.Stream = Text(f.Value); break;
                    case "key": m.Key = Text(f.Value); break;
                    case "group": m.Group = Text(f.Value); break;
                    case "code": m.Code = Text(f.Value); break;
                    case "ref": m.Ref = Text(f.Value); break;
                    case "msg": m.Msg = Number(f.Value); break;
                    case "target": m.Target = Number(f.Value); break;
                    case "from": m.From = Number(f.Value); break;
                    case "ttl": m.TTL = Number(f.Value); break;
                    case "slots": m.Slots = (f.Value as List<object?> ?? throw new InvalidDataException("DL1 slots must be an array.")).Select(Number).ToArray(); break;
                    case "epoch": m.Epoch = Decimal64(f.Value); break;
                    case "cursor": m.Cursor = Decimal64(f.Value); break;
                    case "version": m.Version = Decimal64(f.Value); break;
                    case "base": m.Base = Decimal64(f.Value); break;
                    case "after": m.After = Decimal64(f.Value); break;
                    case "generation": m.Generation = Decimal64(f.Value); break;
                    default: throw new InvalidDataException("Unknown DL1 field: " + f.Key);
                }
            }
            CheckTarget(m);
            return new DeliveryMessage(kind, m, data.Slice(4 + n).ToArray());
        }
    }
}
