package api

import (
	"sort"
	"strings"
)

// This file computes, from the runtime configuration, WHERE each middleware is applied — i.e.
// which routers (and services) reference it — so the custom dashboard's Middlewares panels can
// show "Applied to …" and distinguish HTTP (http vs https entry point) from TCP.
//
// It is purely config-derived, so it is identical across swarm nodes; it is computed once per
// request on the serving instance (never per node). It mirrors the qualification rules used by
// runtime.PopulateUsedBy (a middleware reference on a router is resolved to its fully-qualified
// "<name>@<provider>" form before matching the middleware map key).

// MiddlewareUsage is one place a middleware is applied: the router referencing it, the protocol
// (http|tcp), the router's entry points, whether TLS is enabled, the routing rule, the service it
// routes to, and the router status. Additive dashboard-only shape.
type MiddlewareUsage struct {
	Router      string   `json:"router"`
	Protocol    string   `json:"protocol"` // "http" | "tcp"
	EntryPoints []string `json:"entryPoints,omitempty"`
	TLS         bool     `json:"tls"`
	Rule        string   `json:"rule,omitempty"`
	Service     string   `json:"service,omitempty"`
	Status      string   `json:"status,omitempty"` // enabled | disabled | warning
}

// usageProviderName returns the provider segment of a fully-qualified element name
// ("router@file" -> "file"). Mirrors runtime.getProviderName.
func usageProviderName(elementName string) string {
	if i := strings.LastIndex(elementName, "@"); i >= 0 {
		return elementName[i+1:]
	}
	return ""
}

// usageQualifiedName appends "@<provider>" only when the element name is not already qualified.
// Mirrors runtime.getQualifiedName.
func usageQualifiedName(provider, elementName string) string {
	if strings.Contains(elementName, "@") {
		return elementName
	}
	return elementName + "@" + provider
}

// middlewareUsage builds, from the runtime configuration, the list of routers that reference each
// middleware, keyed by the fully-qualified middleware name. HTTP routers yield protocol "http"
// (with tls + entry points), TCP routers yield protocol "tcp". The lists are sorted by router.
func (h *Handler) middlewareUsage() map[string][]MiddlewareUsage {
	usage := map[string][]MiddlewareUsage{}
	if h.runtimeConfiguration == nil {
		return usage
	}

	for routerName, ri := range h.runtimeConfiguration.Routers {
		if ri == nil || ri.Router == nil {
			continue
		}
		prov := usageProviderName(routerName)
		if prov == "" {
			continue
		}
		e := MiddlewareUsage{
			Router:      routerName,
			Protocol:    "http",
			EntryPoints: ri.Router.EntryPoints,
			TLS:         ri.Router.TLS != nil,
			Rule:        ri.Router.Rule,
			Service:     ri.Router.Service,
			Status:      ri.Status,
		}
		for _, mid := range ri.Router.Middlewares {
			full := usageQualifiedName(prov, mid)
			usage[full] = append(usage[full], e)
		}
	}

	for routerName, ri := range h.runtimeConfiguration.TCPRouters {
		if ri == nil || ri.TCPRouter == nil {
			continue
		}
		prov := usageProviderName(routerName)
		if prov == "" {
			continue
		}
		e := MiddlewareUsage{
			Router:      routerName,
			Protocol:    "tcp",
			EntryPoints: ri.TCPRouter.EntryPoints,
			TLS:         ri.TCPRouter.TLS != nil,
			Rule:        ri.TCPRouter.Rule,
			Service:     ri.TCPRouter.Service,
			Status:      ri.Status,
		}
		for _, mid := range ri.TCPRouter.Middlewares {
			full := usageQualifiedName(prov, mid)
			usage[full] = append(usage[full], e)
		}
	}

	for k := range usage {
		list := usage[k]
		sort.Slice(list, func(i, j int) bool { return list[i].Router < list[j].Router })
		usage[k] = list
	}
	return usage
}

// selectUsage returns a usage map restricted to the given middleware names, always including an
// (empty) entry for a configured middleware with no referencing router — so the dashboard can say
// "Not attached to any router".
func selectUsage(all map[string][]MiddlewareUsage, names []string) map[string][]MiddlewareUsage {
	out := make(map[string][]MiddlewareUsage, len(names))
	for _, n := range names {
		if u := all[n]; u != nil {
			out[n] = u
		} else {
			out[n] = []MiddlewareUsage{}
		}
	}
	return out
}
