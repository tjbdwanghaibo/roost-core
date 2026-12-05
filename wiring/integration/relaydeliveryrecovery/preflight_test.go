//go:build integration

package relaydeliveryrecovery

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// Optional dependency preflight; it is deliberately not the room recovery test.
func TestIsolatedDependencyPreflight(t *testing.T) {
	c := newCluster(t)
	_ = newDirectoryDB(t)
	const name = "PRIVATE_PREFLIGHT"
	_, err := c.js.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{"preflight"}, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.js.Publish("preflight", []byte("three fresh processes")); err != nil {
		t.Fatal(err)
	}
	c.requireFileR3(t, name)
}
