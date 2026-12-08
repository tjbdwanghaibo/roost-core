using System;
using System.IO;
using System.Threading;
using System.Threading.Tasks;

namespace Roost.Client.Relay
{
    internal static class ShortHeader
    {
        internal const int MaxPayload = 65536;
        internal const byte Version = 1;
        internal static bool IsData(byte flags) => (flags >= 0x08 && flags <= 0x0d) || (flags >= 0x10 && flags <= 0x15);

        internal static byte[] Encode(byte flags, uint id, uint slot, ReadOnlySpan<byte> body)
        {
            Span<byte> header = stackalloc byte[14];
            int i = 0;
            header[i++] = flags;
            Put(header, ref i, id);
            Put(header, ref i, slot);
            Put(header, ref i, (uint)body.Length);
            var data = new byte[i + body.Length];
            header.Slice(0, i).CopyTo(data);
            body.CopyTo(data.AsSpan(i));
            return data;
        }

        private static void Put(Span<byte> buf, ref int i, uint n)
        {
            while (n >= 128) { buf[i++] = (byte)((n & 127) | 128); n >>= 7; }
            buf[i++] = (byte)n;
        }

        // Only a missing byte is incomplete. An invalid terminal/continuation byte must fail
        // immediately, even on an open TCP connection that sends no more bytes.
        private static bool TryUInt(ReadOnlySpan<byte> header, ref int i, uint limit, out uint value)
        {
            value = 0;
            for (int shift = 0; ; shift += 7)
            {
                if (i == header.Length) return false;
                byte b = header[i++];
                ulong n = value | ((ulong)(b & 127) << shift);
                // A canonical continuation requires at least one nonzero higher group.
                // This bounds id/slot to 5 B and size to 3 B without overflowing uint.
                if (n > limit || (b >= 128 && n + (1UL << (shift + 7)) > limit))
                    throw new InvalidDataException("SH1 integer exceeds its limit.");
                value = (uint)n;
                if (b < 128)
                {
                    if (shift != 0 && b == 0) throw new InvalidDataException("Non-canonical SH1 integer.");
                    return true;
                }
            }
        }

        internal static bool TryHeader(ReadOnlySpan<byte> header, int limit, out uint id, out uint slot, out int size, out int used)
        {
            used = 1; slot = 0; size = 0;
            if (!TryUInt(header, ref used, uint.MaxValue, out id) || !TryUInt(header, ref used, uint.MaxValue, out slot)) return false;
            if (slot == 0) throw new InvalidDataException("SH1 requires a nonzero slot.");
            if (!TryUInt(header, ref used, (uint)Math.Min(limit, MaxPayload), out var n)) return false;
            size = (int)n;
            return true;
        }
    }

    /// <summary>One byte stream, one reader. Buffered bytes after Accept belong to the same
    /// connection; their encoding is decided at the *next* frame boundary, not when read.</summary>
    internal sealed class RelayFrameReader
    {
        private readonly Func<byte[], int, int, CancellationToken, Task<int>> read;
        private readonly bool context, readAhead;
        private readonly byte[] buffer;
        private int start, end;

        internal RelayFrameReader(Func<byte[], int, int, CancellationToken, Task<int>> read, bool context, bool readAhead = true)
        {
            this.read = read; this.context = context; this.readAhead = readAhead;
            // The public, stateless RS reader must leave bytes past this frame in its source.
            buffer = new byte[readAhead ? 4096 : RelayCodec.HeaderSize];
        }

        private async Task Need(int count, CancellationToken cancellation)
        {
            if (start != 0) { Buffer.BlockCopy(buffer, start, buffer, 0, end - start); end -= start; start = 0; }
            while (end < count)
            {
                int n = await read(buffer, end, (readAhead ? buffer.Length : count) - end, cancellation).ConfigureAwait(context);
                if (n == 0) throw new EndOfStreamException();
                end += n;
            }
        }

        internal async Task<RelayFrame> ReadAsync(int rsLimit, int shortLimit, CancellationToken cancellation)
        {
            // Abort (including an overfull Pump queue) stops dispatch even if we already
            // buffered more complete frames from this socket in a single read.
            cancellation.ThrowIfCancellationRequested();
            if (start == end) await Need(1, cancellation).ConfigureAwait(context);
            byte flags = buffer[start];
            uint id, slot;
            int size, used;
            if (flags == 'R')
            {
                used = RelayCodec.HeaderSize;
                if (end - start < used) await Need(used, cancellation).ConfigureAwait(context);
                size = RelayCodec.ParseHeader(buffer.AsSpan(start, used), rsLimit, out flags, out id, out slot);
            }
            else
            {
                if (shortLimit <= 0 || !ShortHeader.IsData(flags)) throw new InvalidDataException("Unexpected relay frame prefix.");
                while (!ShortHeader.TryHeader(buffer.AsSpan(start, end - start), shortLimit, out id, out slot, out size, out used))
                    await Need(end - start + 1, cancellation).ConfigureAwait(context);
            }
            start += used;
            int buffered = end - start;
            if (size <= buffered)
            {
                var frame = RelayCodec.FromFields(flags, id, slot, buffer.AsMemory(start, size)); // owns a copy
                start += size;
                return frame;
            }
            var payload = new byte[size]; // both header and length already validated
            Buffer.BlockCopy(buffer, start, payload, 0, buffered);
            start = end;
            while (buffered < size)
            {
                int n = await read(payload, buffered, size - buffered, cancellation).ConfigureAwait(context);
                if (n == 0) throw new EndOfStreamException();
                buffered += n;
            }
            return RelayCodec.FromFields(flags, id, slot, payload);
        }
    }
}
