# Pinned native transport dependencies

- KCP: skywind3000/kcp, upstream commit [b1a7a2101dcbb96017681a500d6b82bbe5a88766](https://github.com/skywind3000/kcp/tree/b1a7a2101dcbb96017681a500d6b82bbe5a88766), MIT. Sources `ikcp.c`, `ikcp.h` and LICENSE copied without modifications. This revision belongs to KCP, not the Roost repository.
- Monocypher: release `4.0.2`, BSD-2-Clause / CC0 dual license, retained in LICENCE.md. Sources copied without modifications from https://github.com/LoupVaillant/Monocypher/tree/4.0.2/src .

The transport uses X25519, BLAKE2b and XChaCha20-Poly1305. Random bytes come from the OS. Go uses crypto/ecdh and golang.org/x/crypto. Wire conformance and real Gate tests run through `scripts/test-gate-dual.sh`. No FEC, kcp-go-specific encryption prefix or OOB wire extension is enabled.

Do not edit vendored algorithms. Update pinned upstream versions together with cross-language tests and license checks.
