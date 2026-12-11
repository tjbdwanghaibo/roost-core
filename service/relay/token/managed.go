package token

import (
	"encoding/hex"
	"strconv"
	"strings"
)

// ManagedPrefix reserves a namespace distinct from the public allocator's random hex IDs.
// A managed rt1 ticket signs the entire wire ID, including its absolute service deadline.
const ManagedPrefix = "m1-"

// ManagedRoom parses the canonical wire ID into a private directory key and a deadline.
// The key is the hash of the trusted plan ID, not a password or an admission credential.
func ManagedRoom(id string) (key string, until int64, ok bool) {
	const n = len(ManagedPrefix) + 64
	if len(id) <= n+1 || !strings.HasPrefix(id, ManagedPrefix) || id[n] != '-' {
		return "", 0, false
	}
	hash, tail := id[len(ManagedPrefix):n], id[n+1:]
	if _, err := hex.DecodeString(hash); err != nil || hash != strings.ToLower(hash) {
		return "", 0, false
	}
	u, err := strconv.ParseInt(tail, 10, 64)
	if err != nil || u <= 0 || strconv.FormatInt(u, 10) != tail {
		return "", 0, false
	}
	return id[:n], u, true
}
