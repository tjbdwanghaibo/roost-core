package delivery

import "testing"

func TestPolicyDigestBindsSemanticsNotMapIteration(t *testing.T) {
	const expected = "cc93696161b7b150aaf2a7c4aefb3c8e3c9cc523616a3afcad0e504356a3cf51"
	m := map[uint32]uint32{202: 4, 101: 2}
	if got := PolicyDigest(m); got != expected {
		t.Fatalf("unexpected policy identity: %s", got)
	}
	m[202] = 8
	if PolicyDigest(m) == expected {
		t.Fatal("policy with different message semantics has same identity")
	}
}
