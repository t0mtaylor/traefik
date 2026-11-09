package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/config/runtime"
)

// TestMiddlewareUsage verifies the config-derived middleware→routers mapping: a router that
// references a middleware appears under it; HTTP vs TCP protocol; tls + entryPoints; qualified vs
// unqualified references; and selectUsage emitting an empty list for a configured-but-unused mw.
func TestMiddlewareUsage(t *testing.T) {
	rt := &runtime.Configuration{
		Routers: map[string]*runtime.RouterInfo{
			// unqualified "ai-bots" ref on a swarm router -> resolves to ai-bots@swarm; https + tls.
			"hzmx-https@swarm": {
				Router: &dynamic.Router{
					EntryPoints: []string{"https"},
					Middlewares: []string{"ai-bots"},
					Service:     "hzmx-web-http",
					Rule:        "Host(`hub.tootz.uk`)",
					TLS:         &dynamic.RouterTLSConfig{},
				},
				Status: runtime.StatusEnabled,
			},
			// already-qualified ref; plain http, no tls.
			"plain-http@file": {
				Router: &dynamic.Router{
					EntryPoints: []string{"http"},
					Middlewares: []string{"waf-queue@file"},
					Service:     "whoami",
					Rule:        "Host(`x.example`)",
				},
				Status: runtime.StatusEnabled,
			},
		},
		TCPRouters: map[string]*runtime.TCPRouterInfo{
			"tcp-rtr@file": {
				TCPRouter: &dynamic.TCPRouter{
					EntryPoints: []string{"smtp"},
					Middlewares: []string{"tcp-mw@file"},
					Service:     "mail",
					Rule:        "HostSNI(`*`)",
					TLS:         &dynamic.RouterTCPTLSConfig{},
				},
				Status: runtime.StatusEnabled,
			},
		},
	}
	h := &Handler{runtimeConfiguration: rt}
	usage := h.middlewareUsage()

	require.Contains(t, usage, "ai-bots@swarm")
	require.Len(t, usage["ai-bots@swarm"], 1)
	u := usage["ai-bots@swarm"][0]
	assert.Equal(t, "http", u.Protocol)
	assert.True(t, u.TLS)
	assert.Equal(t, []string{"https"}, u.EntryPoints)
	assert.Equal(t, "hzmx-web-http", u.Service)
	assert.Equal(t, "Host(`hub.tootz.uk`)", u.Rule)
	assert.Equal(t, "hzmx-https@swarm", u.Router)
	assert.Equal(t, "enabled", u.Status)

	require.Contains(t, usage, "waf-queue@file")
	require.Len(t, usage["waf-queue@file"], 1)
	assert.Equal(t, "http", usage["waf-queue@file"][0].Protocol)
	assert.False(t, usage["waf-queue@file"][0].TLS)
	assert.Equal(t, []string{"http"}, usage["waf-queue@file"][0].EntryPoints)

	require.Contains(t, usage, "tcp-mw@file")
	require.Len(t, usage["tcp-mw@file"], 1)
	assert.Equal(t, "tcp", usage["tcp-mw@file"][0].Protocol)
	assert.True(t, usage["tcp-mw@file"][0].TLS)

	// selectUsage: configured-but-unused middleware -> present with an empty list.
	sel := selectUsage(usage, []string{"ai-bots@swarm", "orphan@file"})
	require.Contains(t, sel, "orphan@file")
	assert.Empty(t, sel["orphan@file"])
	assert.Len(t, sel["ai-bots@swarm"], 1)
}
