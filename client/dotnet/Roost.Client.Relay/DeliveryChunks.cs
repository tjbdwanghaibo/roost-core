using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.IO;
using System.Security.Cryptography;

namespace Roost.Client.Relay
{
    // Bodies of op 87/72, NOT RS frames. One logical baseline per connection and direction.
    internal static class DeliveryChunks
    {
        internal const int Header = 42, MaxAssembly = 384 * 1024;
        internal const long Lifetime = 5 * TimeSpan.TicksPerSecond;
        internal static bool Allowed(DeliveryKind k) => k == DeliveryKind.Latest || k == DeliveryKind.Checkpoint;

        internal static IEnumerable<byte[]> Split(byte[] envelope, int frameBytes, int limit)
        {
            if (frameBytes <= Header || envelope.Length < 4 || envelope.Length > Math.Min(MaxAssembly, limit) || envelope[0] != 1 || !Allowed((DeliveryKind)envelope[1]))
                throw new InvalidDataException("DL1 baseline cannot be fragmented within these limits.");
            byte[] digest; using (var sha = SHA256.Create()) digest = sha.ComputeHash(envelope);
            // Lazy enumeration keeps memory bounded even for a very small configured frame size.
            for (int offset = 0; offset < envelope.Length;)
            {
                int n = Math.Min(frameBytes - Header, envelope.Length - offset);
                var part = new byte[Header + n]; part[0] = 1; part[1] = envelope[1];
                BinaryPrimitives.WriteUInt32BigEndian(part.AsSpan(2), (uint)envelope.Length);
                BinaryPrimitives.WriteUInt32BigEndian(part.AsSpan(6), (uint)offset);
                digest.CopyTo(part, 10); Array.Copy(envelope, offset, part, Header, n);
                offset += n; yield return part;
            }
        }

        internal sealed class Reader
        {
            private byte[]? data, digest;
            private DeliveryKind kind;
            private int offset;
            private long first;
            internal bool Pending { get { lock (this) return data != null; } }
            internal void ResetIfExpired(long now) { lock (this) { if (data != null && now - first >= Lifetime) Reset(); } }
            internal void Reset() { lock (this) { data = null; digest = null; offset = 0; } }
            internal byte[]? Push(ReadOnlySpan<byte> chunk, long now, int limit)
            {
                lock (this)
                {
                    try
                    {
                        ResetIfExpired(now);
                        if (chunk.Length <= Header || chunk[0] != 1 || !Allowed((DeliveryKind)chunk[1])) throw Invalid();
                        uint total = BinaryPrimitives.ReadUInt32BigEndian(chunk.Slice(2)), start = BinaryPrimitives.ReadUInt32BigEndian(chunk.Slice(6));
                        int n = chunk.Length - Header;
                        if (total < 4 || total > Math.Min(MaxAssembly, limit) || start != offset || (ulong)start + (uint)n > total) throw Invalid();
                        if (data == null)
                        {
                            data = new byte[(int)total]; digest = chunk.Slice(10, 32).ToArray(); kind = (DeliveryKind)chunk[1]; first = now;
                        }
                        else if (data.Length != total || (byte)kind != chunk[1] || !chunk.Slice(10, 32).SequenceEqual(digest)) throw Invalid();
                        chunk.Slice(Header).CopyTo(data.AsSpan(offset)); offset += n;
                        if (offset != data.Length) return null;
                        using var sha = SHA256.Create();
                        if (data[0] != 1 || data[1] != (byte)kind || !sha.ComputeHash(data).AsSpan().SequenceEqual(digest)) throw Invalid();
                        var completed = data; Reset(); return completed;
                    }
                    catch { Reset(); throw; }
                }
            }
            private static InvalidDataException Invalid() => new InvalidDataException("Invalid or expired DL1 baseline fragments.");
        }
    }
}
