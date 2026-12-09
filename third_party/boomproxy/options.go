package boomproxy

// WebTextOptions + ProcessWebText: the web-text settings for the Go modules whose operator config
// is JSON (Envoy plugin_config, Caddy's JSON / Caddyfile, Traefik's plugin config), and the ONE
// WebText per process they share. The flag-configured transports (HAProxy SPOE, Squid ICAP) use
// RegisterWebTextFlags instead; both end in the same resolved WebTextConfig.
//
// ONE PER PROCESS, because each encode lane holds ~734 MiB once warmed: a server that provisions
// a handler per site, per route or per config reload must not start a lane set each time. The
// first configuration that enables web text sizes the lanes and the cache; a later one with
// different process-wide numbers gets the first set, and ProcessWebText reports the mismatch so
// the module can log it. Disabled, CacheScope and DebugHeaders stay per configuration.

import (
	"sync"
	"time"
)

// WebTextOptions are the operator settings in JSON. 0 / absent = the routing table's default;
// every value is clamped to its bounds.
type WebTextOptions struct {
	Disabled     bool   `json:"disabled,omitempty"`
	EncodeSlots  int    `json:"encode_slots,omitempty"`
	BusyWaitMs   int64  `json:"busy_wait_ms,omitempty"`
	InlineMax    int64  `json:"inline_max,omitempty"`
	SyncMax      int64  `json:"sync_max,omitempty"`
	CollectMax   int64  `json:"collect_max,omitempty"`
	NoCache      bool   `json:"no_cache,omitempty"`
	CacheSize    int64  `json:"cache_size,omitempty"`
	ReleaseSize  int64  `json:"release_size,omitempty"`
	PpmdMax      int64  `json:"ppmd_max,omitempty"`
	CacheScope   string `json:"cache_scope,omitempty"`
	DebugHeaders bool   `json:"debug_headers,omitempty"`
}

// Policy resolves the options onto the table's defaults and bounds.
func (o WebTextOptions) Policy() WebTextConfig {
	c := DefaultWebTextConfig()
	c.Enabled, c.CacheEnabled, c.DebugHeaders = !o.Disabled, !o.NoCache, o.DebugHeaders
	set := func(dst *int64, v int64) {
		if v != 0 {
			*dst = v
		}
	}
	set(&c.InlineMax, o.InlineMax)
	set(&c.SyncMax, o.SyncMax)
	set(&c.CollectMax, o.CollectMax)
	set(&c.CacheSize, o.CacheSize)
	set(&c.ReleaseSize, o.ReleaseSize)
	set(&c.PpmdMax, o.PpmdMax)
	if o.EncodeSlots != 0 {
		c.EncodeSlots = o.EncodeSlots
	}
	if o.BusyWaitMs != 0 {
		c.BusyWait = time.Duration(o.BusyWaitMs) * time.Millisecond
	}
	return c.Resolve()
}

var (
	procOnce sync.Once
	procWeb  *WebText
	procCfg  WebTextConfig
	procErr  error
)

// ProcessWebText returns this process's WebText, building it on the first call from cfg.
// differs reports that cfg's process-wide numbers differ from the ones in effect; err is the
// first build's 0x28 setup error (0x28 off; web text then takes 0x1B / the counted fallback).
func ProcessWebText(cfg WebTextConfig, strategy Config) (w *WebText, differs bool, err error) {
	procOnce.Do(func() {
		procWeb, procErr = NewWebText(cfg, strategy)
		procCfg = procWeb.Config()
	})
	a, b := cfg.Resolve(), procCfg
	a.DebugHeaders, b.DebugHeaders = false, false // per configuration (Server.Debug)
	return procWeb, a != b, procErr
}

// ServerFor is the per-configuration Server over the process WebText: the module's strategy,
// its cache scope and debug setting, and the shared lanes + cache (nil when o.Disabled).
func ServerFor(o WebTextOptions, strategy Config) (s *Server, differs bool, err error) {
	s = &Server{Strategy: strategy, Scope: o.CacheScope, Debug: o.DebugHeaders}
	if o.Disabled {
		return s, false, nil
	}
	s.Web, differs, err = ProcessWebText(o.Policy(), strategy)
	return s, differs, err
}
