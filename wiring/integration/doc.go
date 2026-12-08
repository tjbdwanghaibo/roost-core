// Package integration holds the cross-service tests that run against real
// backends.
//
// It exists because of a claim this repository makes and could otherwise not
// support: that the ten service packages reuse versioned storage where applicable,
// because their state is `versionstore.Store` and roost-core already ships a
// production Redis implementation of that contract. Each package's own tests
// run against in-process doubles, so on their own they prove the logic and say
// nothing about whether the reuse is real.
//
// The tests here assemble every package on one live Redis and drive a path
// through each. What they are checking is narrow and deliberate:
//
//   - the thin per-package constructors produce stores that actually work,
//     not stores that merely typecheck;
//   - the key namespaces do not collide, which is the one thing those
//     constructors exist to own;
//   - the compare-and-set contract holds against a real backend under real
//     concurrency, which an in-process double cannot establish.
//
// They are not a second copy of the unit suites and should not grow into one.
// A behaviour that a package's own tests can pin belongs there, where it runs
// on every commit without a Redis.
//
// Run only against dedicated test instances. Account owner scenarios also need etcd and NATS;
// each test removes its own generated directory. For example, with three private loopback peers:
//
//	REDIS_ADDR=127.0.0.1:6379 ROOST_WIRING_IT_ETCD=http://127.0.0.1:2379 ROOST_WIRING_IT_NATS=nats://127.0.0.1:4222 go test -tags integration ./wiring/integration/
package integration
