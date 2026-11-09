// Package instanceinfo exposes a small, secret-free identity for the traefik process so the
// custom dashboard can show WHICH container/node/version served a given API response. It is used
// by the read-only dashboard handlers (/api/version, /api/waf, /api/boom, /api/aibots) and by the
// background heartbeats the WAF / AIBots middlewares publish, so every provenance string has a
// single source of truth.
//
// Resolution (all best-effort, never fatal, never a secret):
//   - container: os.Hostname() truncated to a short id (the docker container id under swarm).
//   - nodeName : env TRAEFIK_NODE_NAME, else WAF_NODE, else AIBOTS_NODE, else BOOM_NODE, else the
//                hostname. Under swarm these node envs are templated to {{.Node.Hostname}}
//                (mx01/mx02/mx03), so nodeName is the human node name when wired.
//   - tier     : env TRAEFIK_INSTANCE_TIER ("ext"|"int"), else derived from version.DashboardName.
//   - version  : version.Version (ldflags-injected at build).
package instanceinfo

import (
	"os"
	"strings"

	"github.com/traefik/traefik/v3/pkg/version"
)

// containerIDMaxLen bounds the container id we surface (a docker container id is 64 hex chars but
// the short form the daemon shows is 12).
const containerIDMaxLen = 12

// ServedBy is the JSON envelope added to every dashboard API response. It identifies the single
// container that answered THIS request. Every field is additive and secret-free.
type ServedBy struct {
	// Node is the resolved node id used to namespace this process state in valkey (same value as
	// NodeName; kept as a distinct field so a consumer can key per-node records off "node").
	Node string `json:"node"`
	// NodeName is the human node name (mx01/mx02/mx03) when a node env is wired, else the hostname.
	NodeName string `json:"nodeName"`
	// Tier is "ext" | "int" | "" (unknown).
	Tier string `json:"tier"`
	// Container is the short container id (os.Hostname under swarm).
	Container string `json:"container"`
	// Version is the traefik build version.
	Version string `json:"version"`
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

// Container returns the short container id (hostname truncated).
func Container() string {
	h := hostname()
	if len(h) > containerIDMaxLen {
		return h[:containerIDMaxLen]
	}
	return h
}

// NodeName resolves the human node name from the node envs, falling back to the hostname.
func NodeName() string {
	for _, env := range []string{"TRAEFIK_NODE_NAME", "WAF_NODE", "AIBOTS_NODE", "BOOM_NODE"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
	}
	return hostname()
}

// Tier resolves the instance tier: explicit env wins, else a best-effort guess from the dashboard
// name (e.g. "ext"/"external" or "int"/"internal"). Returns "" when unknown.
func Tier() string {
	if v := strings.TrimSpace(os.Getenv("TRAEFIK_INSTANCE_TIER")); v != "" {
		return strings.ToLower(v)
	}
	dn := strings.ToLower(version.DashboardName)
	switch {
	case strings.Contains(dn, "ext"):
		return "ext"
	case strings.Contains(dn, "int"):
		return "int"
	default:
		return ""
	}
}

// Version returns the traefik build version.
func Version() string {
	if version.Build != "" {
		return version.Version + "-tt-" + version.Build
	}
	return version.Version
}

// Get returns the full identity of this process.
func Get() ServedBy {
	nn := NodeName()
	return ServedBy{
		Node:      nn,
		NodeName:  nn,
		Tier:      Tier(),
		Container: Container(),
		Version:   Version(),
	}
}
