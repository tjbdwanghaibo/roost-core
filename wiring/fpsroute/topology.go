// Package fpsroute connects the authenticated Game, Gate and managed FPS owner processes.
// It adds no client-facing listener. NATS credentials MUST enforce the literal subject lists
// returned by Permissions; a subject name alone does not authenticate its publisher.
package fpsroute

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

type Role string

const (
	Game Role = "game"
	Gate Role = "gate"
	FPS  Role = "fps"
)

type Peer struct {
	Role    Role
	Process gateway.ProcessIdentity
}
type Config struct {
	Namespace string
	Local     Peer
	Peers     []Peer
	// Absolute remote deadlines may be shortened, never extended by transit or queuing.
	Timeout time.Duration
	// DataTimeout bounds the wait on a Gate reader / owner sender independently of cold RPCs.
	// Zero defaults to min(250 ms, Timeout); it may not exceed one second.
	DataTimeout time.Duration
	// Catalog is the same already frozen FPS manifest used by the Gate and the owner.
	Catalog *sessroute.Catalog
	// Capacity 是此进程代次专用的传输预算。nil 保留旧行为，不推定任何部署预算。
	Capacity *CapacityProfile
	// LegacyPushACK selects the isolated fpsr1 protocol on every edge, including its
	// per-frame Gate RPC. All peers and their literal broker ACLs must select the same mode.
	LegacyPushACK bool
}

var (
	ErrConfig = errors.New("fpsroute: invalid topology, handlers or broker payload budget")
	ErrDenied = errors.New("fpsroute: operation or identity not authorized")
	ErrClosed = errors.New("fpsroute: endpoint not running")
	ErrBusy   = errors.New("fpsroute: request capacity exhausted")
	ErrWire   = errors.New("fpsroute: invalid internal packet")
	ErrRemote = errors.New("fpsroute: remote operation failed")
)

const (
	lanes         = 4
	maxPeers      = 64
	maxCtl        = 32
	maxIO         = 64
	maxFrame      = 1 << 20
	metaAllowance = 8 << 10
	maxCold       = 1 << 20
)

func validPeer(p Peer) bool {
	return (p.Role == Game || p.Role == Gate || p.Role == FPS) && p.Process.Validate() == nil
}
func (c Config) validate() error {
	if gateway.ValidateNamespace(c.Namespace) != nil || !validPeer(c.Local) || len(c.Peers) == 0 || len(c.Peers) > maxPeers || c.Timeout < 0 || c.Timeout > time.Minute || c.DataTimeout < 0 || c.DataTimeout > time.Second {
		return ErrConfig
	}
	games := 0
	seen := map[Peer]bool{}
	ownerInstances := map[string]bool{}
	for _, p := range c.Peers {
		if !validPeer(p) || seen[p] || p.Role == c.Local.Role {
			return ErrConfig
		}
		seen[p] = true
		if p.Role == Game {
			games++
		}
		if p.Role == FPS {
			if ownerInstances[p.Process.Incarnation] {
				return ErrConfig
			}
			ownerInstances[p.Process.Incarnation] = true
		}
	}
	// Open / End address a run, not a Binding. Never accept another Game as a co-controller of that namespace.
	if c.Local.Role == FPS && games != 1 {
		return ErrConfig
	}
	return nil
}
func token(p Peer) string {
	return fmt.Sprintf("%s.%d.%s", p.Role, p.Process.ServerID, p.Process.Incarnation)
}
func (c Config) subject(src, dst Peer, ch string) string {
	version := ".fpsr2."
	if c.LegacyPushACK {
		version = ".fpsr1."
	}
	return c.Namespace + version + token(dst) + ".from." + token(src) + "." + ch
}

type permission struct {
	src, dst Peer
	ch       string
	reply    bool
}

func links(src, dst Peer, legacy bool) []permission {
	var out []permission
	if src.Role == Game {
		out = append(out, permission{src, dst, "control", false}, permission{dst, src, "ackc", true})
	}
	if (src.Role == FPS && dst.Role == Gate) || (src.Role == Gate && dst.Role == FPS) {
		for i := 0; i < lanes; i++ {
			out = append(out, permission{src, dst, fmt.Sprintf("io%d", i), false})
		}
		if src.Role == Gate || legacy { // Ready/Input still require an FPS -> Gate ACK.
			out = append(out, permission{dst, src, "acki", true})
		}
	}
	return out
}
func linksFor(c Config) []permission {
	var l []permission
	for _, p := range c.Peers {
		l = append(l, links(c.Local, p, c.LegacyPushACK)...)
		l = append(l, links(p, c.Local, c.LegacyPushACK)...)
	}
	return l
}

// Permissions returns exact publish/subscribe allow lists for the broker account attached to Local.
// Do not add wildcards, _INBOX access, allow_responses, default anonymous users, or queue subscriptions.
func Permissions(c Config) (publish, subscribe []string, err error) {
	if err = c.validate(); err != nil {
		return
	}
	for _, l := range linksFor(c) {
		s := c.subject(l.src, l.dst, l.ch)
		if l.src == c.Local {
			publish = append(publish, s)
		} else {
			subscribe = append(subscribe, s)
		}
	}
	sort.Strings(publish)
	sort.Strings(subscribe)
	return
}
