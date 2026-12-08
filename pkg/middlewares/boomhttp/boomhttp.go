// Package boomhttp implements the BOOM response-compression middleware (fork-only), a native
// port of integrations/proxies/traefik/boom.go from the boom-format repo.
//
// When a client advertises `Accept-Encoding: boom`, the middleware buffers the downstream
// response and, if the body is an eligible Content-Type and at least MinLength bytes, re-encodes
// it with the pure-Go boom-format codec and sets Content-Encoding/Vary/X-Boom-* headers per
// docs/BOOM-HTTP-COMPRESSION-PIPELINE.md. Everything else passes through byte-for-byte. It never
// blocks, delays meaningfully, or errors the request: on any encode failure or size expansion it
// writes the original body.
//
// Pure Go / CGO_ENABLED=0: the reference plugin used the library's native (cgo) encoders
// (BinaryEncodeNative / TextEncode*Native / QuantumEncodeBinaryNative), which are excluded at
// CGO_ENABLED=0. This port uses only the pure-Go paths — boom.Encode for JSON bodies and
// boom.TextEncode for other text — so it compiles and runs under CGO_ENABLED=0.
//
// Savings accounting: each compressed response feeds its original-vs-compressed byte delta into
// pkg/boomcodec, and a background goroutine publishes this node's cumulative boomcodec.Savings()
// to valkey (boom:savings:<node>, 30s TTL) every 5s so the /api/boom dashboard aggregates
// swarm-wide. All valkey I/O is off the request hot path and fail-soft.
package boomhttp

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	boom "github.com/t0mtaylor/boom-format-go"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/instanceinfo"
)

const (
	// savingsPublishInterval is how often this node's cumulative savings are published to valkey.
	savingsPublishInterval = 5 * time.Second
	// savingsTTL is a few publish intervals of headroom, so a stopped node goes stale and drops
	// out of the dashboard aggregate.
	savingsTTL = 30 * time.Second
	// jsonThreshold mirrors the reference plugin split between object-encode (small) and the
	// text path; here it only selects the encode strategy, both pure Go.
	jsonSmallThreshold = 10240
)

// boomHTTP is the BOOM compression middleware.
type boomHTTP struct {
	next      http.Handler
	name      string
	quality   int
	minLength int
	// accountBackendBoom also accounts (and correctly delivers) a BOOM body a backend already
	// emitted, even when the client did not advertise Accept-Encoding: boom. See dynamic.BoomHTTP.
	accountBackendBoom bool
	// injectUpstreamBoom asks the backend for BOOM on the server-side hop (see dynamic.BoomHTTP),
	// so the internal transport is BOOM for ALL traffic; only active in a native-decode build.
	injectUpstreamBoom bool
	types              []string

	st       store
	node     string
	savinKey string
	ifaceKey string
}

// New builds a BoomHTTP middleware. It applies defaults for zero-value fields and, when a valkey
// address/sentinels are configured, starts the background savings publisher tied to ctx.
func New(ctx context.Context, next http.Handler, config dynamic.BoomHTTP, name string) (http.Handler, error) {
	if config.Quality < 1 || config.Quality > 11 {
		config.Quality = dynamic.BoomHTTPDefaultQuality
	}
	if config.MinLength <= 0 {
		config.MinLength = dynamic.BoomHTTPDefaultMinLength
	}
	if len(config.Types) == 0 {
		config.Types = append([]string(nil), dynamic.BoomHTTPDefaultTypes...)
	}
	prefix := config.SavingsPrefix
	if prefix == "" {
		prefix = dynamic.BoomHTTPDefaultSavingsPrefix
	}

	m := &boomHTTP{
		next:               next,
		name:               name,
		quality:            config.Quality,
		minLength:          config.MinLength,
		accountBackendBoom: config.AccountBackendBoom,
		injectUpstreamBoom: config.InjectUpstreamBoom,
		types:              config.Types,
		node:               resolveNode(config.Node),
	}
	// Both the node-totals key AND the per-interface key are TIER-SCOPED (boom:savings:<tier>:<node>
	// and boom:iface:<tier>:<node>) so the ext and int tiers never collide on a shared key. Before
	// tier-scoping the node key, ext + int both wrote the bare hostname key boom:savings:<node>
	// (last-writer-wins), so the int dashboard's "Per node" rows flickered between the two tiers'
	// values/versions. Fall back to the container id when the tier is unknown, so the key is always
	// unique per publishing task.
	tierSeg := instanceinfo.Tier()
	if tierSeg == "" {
		tierSeg = instanceinfo.Container()
	}
	m.savinKey = dynamic.BoomSavingsTierPrefix(prefix, tierSeg) + m.node
	m.ifaceKey = dynamic.BoomIfacePrefix(prefix) + tierSeg + ":" + m.node

	if config.ValkeyAddr != "" || len(config.ValkeySentinels) > 0 {
		m.st = newValkeyStore(config.ValkeyAddr, config.ValkeySentinels, config.ValkeyMaster, config.ValkeyPassword, config.ValkeyDB)
		go m.savingsLoop(ctx)
	}

	// Start the (single, process-wide) rolling-window history recorder: it snapshots this node's
	// cumulative savings on a background ticker into valkey (hot, via m.st when present) AND a
	// durable per-node file on the shared mount, powering the /api/boom 10m/1h/1d/1w/1month windows.
	// Off the hot path, bounded, fail-soft. historyDir="" (config) disables the durable file.
	historyDir := config.HistoryDir
	if historyDir == "" {
		historyDir = dynamic.BoomHTTPDefaultHistoryDir
	}
	startHistory(config.ValkeyAddr, config.ValkeySentinels, config.ValkeyMaster, config.ValkeyPassword, config.ValkeyDB, prefix, m.node, tierSeg, historyDir)

	return m, nil
}

// resolveNode picks the node id: explicit config wins, else the shared resolver
// (TRAEFIK_NODE_NAME -> WAF_NODE -> AIBOTS_NODE -> BOOM_NODE -> hostname), so BOOM per-node keys
// line up with mx01/mx02/mx03 alongside WAF/AIBots once the node env is wired.
func resolveNode(configured string) string {
	if configured != "" {
		return configured
	}
	if n := instanceinfo.NodeName(); n != "" {
		return n
	}
	return "unknown"
}

// ServeHTTP implements http.Handler. It buffers and inspects the response when the client
// advertises boom support, or when accountBackendBoom is set (to also catch a BOOM body a backend
// emitted); otherwise it is a transparent pass-through.
func (m *boomHTTP) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	accepts := acceptsBoom(req)
	// Upstream BOOM injection: when enabled, this build can decode native BOOM, and the CLIENT did
	// not itself advertise boom, request BOOM from the backend on the server-side hop. finish() then
	// decodes the BOOM body to the original bytes, so the internal leg is BOOM while the browser
	// still gets a safe encoding. Gated on boom.NativeAvailable() so a pure-Go (CGO-off) build never
	// injects a body it cannot decode.
	inject := m.injectUpstreamBoom && !accepts && boom.NativeAvailable()
	if !accepts && !m.accountBackendBoom && !inject {
		m.next.ServeHTTP(rw, req)
		return
	}
	var savedAE string
	if inject {
		savedAE = req.Header.Get("Accept-Encoding")
		req.Header.Set("Accept-Encoding", "boom")
	}
	wrapper := &responseWriter{
		ResponseWriter:    rw,
		m:                 m,
		buf:               &bytes.Buffer{},
		clientAcceptsBoom: accepts,
		iface:             ifaceHost(req),
	}
	m.next.ServeHTTP(wrapper, req)
	if inject {
		// Restore the client's real Accept-Encoding BEFORE finish() unwinds the decoded body up to
		// the OUTER compress middleware, so compress re-encodes with the client's gzip/br (not the
		// "boom" we injected for the backend). For a buffered response nothing is written to the
		// chain until finish(), so this restore is observed by compress at write time.
		req.Header.Set("Accept-Encoding", savedAE)
	}
	wrapper.finish()
}

// ifaceHost returns the normalised request Host (lower-cased, port stripped) used as the
// per-interface accounting key on the /api/boom dashboard, so savings break down per site
// (gamegearstation, ppr, betaradio, …).
func ifaceHost(req *http.Request) string {
	h := req.Host
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.ToLower(strings.TrimSpace(h))
}

// isBoomResponse reports whether an upstream response is already BOOM-encoded, by its standard
// HTTP markers (Content-Encoding: boom, or Content-Type: application/boom). BOOM responses MUST
// carry Content-Encoding: boom (the HTTP contract), so this is a reliable pre-buffer signal.
func isBoomResponse(contentEncoding, contentType string) bool {
	if strings.Contains(strings.ToLower(contentEncoding), "boom") {
		return true
	}
	return strings.Contains(strings.ToLower(contentType), "application/boom")
}

// statHeaderInt reads a non-negative integer from an X-Boom-* / Content-Length header, 0 if absent
// or unparseable.
func statHeaderInt(h http.Header, key string) int {
	v := h.Get(key)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// acceptsBoom reports whether the request advertises BOOM via Accept-Encoding ("boom" or
// "boom;q=...").
func acceptsBoom(req *http.Request) bool {
	ae := req.Header.Get("Accept-Encoding")
	if ae == "" {
		return false
	}
	for _, part := range strings.Split(ae, ",") {
		token := strings.TrimSpace(strings.ToLower(part))
		if token == "boom" || strings.HasPrefix(token, "boom;") {
			return true
		}
	}
	return false
}

// savingsLoop publishes this node's cumulative savings to valkey every interval, off the request
// path. Best-effort: a failed SET is logged at debug and retried next tick. Stops with ctx.
func (m *boomHTTP) savingsLoop(ctx context.Context) {
	ticker := time.NewTicker(savingsPublishInterval)
	defer ticker.Stop()
	m.publishSavings(ctx)
	m.publishInterfaces(ctx)
	for {
		select {
		case <-ctx.Done():
			_ = m.st.Close()
			return
		case <-ticker.C:
			m.publishSavings(ctx)
			m.publishInterfaces(ctx)
		}
	}
}

// savingsWire is the per-node JSON published to boom:savings:<node> and read by /api/boom.
type savingsWire struct {
	JSONBytes uint64 `json:"jsonBytes"`
	BoomBytes uint64 `json:"boomBytes"`
	Payloads  uint64 `json:"payloads"`
	// Provenance of the container that published this node's savings.
	NodeName  string `json:"nodeName,omitempty"`
	Container string `json:"container,omitempty"`
	Version   string `json:"version,omitempty"`
}

func (m *boomHTTP) publishSavings(ctx context.Context) {
	jb, bb, pp := boomcodec.Savings()
	id := instanceinfo.Get()
	b, err := json.Marshal(savingsWire{
		JSONBytes: jb, BoomBytes: bb, Payloads: pp,
		NodeName: id.NodeName, Container: id.Container, Version: id.Version,
	})
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, valkeyWriteTimeout)
	defer cancel()
	if err := m.st.SetSavings(cctx, m.savinKey, string(b), savingsTTL); err != nil {
		log.Ctx(ctx).Debug().Err(err).Str("key", m.savinKey).Msg("boomhttp: savings publish failed (fail-soft)")
	}
}

// ifaceWire is one interface's (per request Host) cumulative savings, published inside the
// boom:iface:<tier>:<node> map and read by /api/boom.
type ifaceWire struct {
	JSONBytes   uint64 `json:"jsonBytes"`
	BoomBytes   uint64 `json:"boomBytes"`
	Payloads    uint64 `json:"payloads"`
	Intercepted uint64 `json:"intercepted"`
	Encoded     uint64 `json:"encoded"`
	// ByType breaks this interface down per content-type (json|html|css|js|other); sum == aggregate.
	ByType map[string]typeWire `json:"byType,omitempty"`
}

// typeWire is one content-type bucket's savings inside an ifaceWire.
type typeWire struct {
	JSONBytes uint64 `json:"jsonBytes"`
	BoomBytes uint64 `json:"boomBytes"`
	Payloads  uint64 `json:"payloads"`
}

// ifacePublishWire is the JSON published to boom:iface:<tier>:<node>: this instance's
// per-interface savings map plus the provenance of the publishing container.
type ifacePublishWire struct {
	Interfaces map[string]ifaceWire `json:"interfaces"`
	NodeName   string               `json:"nodeName,omitempty"`
	Tier       string               `json:"tier,omitempty"`
	Container  string               `json:"container,omitempty"`
	Version    string               `json:"version,omitempty"`
}

// publishInterfaces publishes this instance's per-interface savings snapshot to its
// tier-scoped valkey key, off the request path and fail-soft (mirrors publishSavings).
func (m *boomHTTP) publishInterfaces(ctx context.Context) {
	stats := boomcodec.InterfaceSavings()
	if len(stats) == 0 {
		return
	}
	id := instanceinfo.Get()
	ifaces := make(map[string]ifaceWire, len(stats))
	for name, s := range stats {
		var bt map[string]typeWire
		if len(s.ByType) > 0 {
			bt = make(map[string]typeWire, len(s.ByType))
			for k, ts := range s.ByType {
				bt[k] = typeWire{JSONBytes: ts.JSONBytes, BoomBytes: ts.BoomBytes, Payloads: ts.Payloads}
			}
		}
		ifaces[name] = ifaceWire{
			JSONBytes:   s.JSONBytes,
			BoomBytes:   s.BoomBytes,
			Payloads:    s.Payloads,
			Intercepted: s.Intercepted,
			Encoded:     s.Encoded,
			ByType:      bt,
		}
	}
	b, err := json.Marshal(ifacePublishWire{
		Interfaces: ifaces,
		NodeName:   id.NodeName,
		Tier:       id.Tier,
		Container:  id.Container,
		Version:    id.Version,
	})
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, valkeyWriteTimeout)
	defer cancel()
	if err := m.st.SetSavings(cctx, m.ifaceKey, string(b), savingsTTL); err != nil {
		log.Ctx(ctx).Debug().Err(err).Str("key", m.ifaceKey).Msg("boomhttp: iface savings publish failed (fail-soft)")
	}
}

// responseWriter buffers the upstream body so it can be BOOM-encoded before being flushed — but
// ONLY when buffering is actually needed (see WriteHeader). For an already-BOOM backend response
// bound for a boom-capable client, and for a plain response bound for a non-boom client, it
// streams straight through without buffering, so attaching this middleware to a content/media
// router never buffers large HTML/image/stream responses in memory.
type responseWriter struct {
	http.ResponseWriter

	m                 *boomHTTP
	buf               *bytes.Buffer
	statusCode        int
	contentType       string
	contentEncoding   string
	wroteHeader       bool
	clientAcceptsBoom bool
	iface             string
	stream            bool // true => body written straight to the underlying writer, not buffered
	accounted         bool // per-interface savings already recorded for this response
}

func (w *responseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.statusCode = statusCode
	h := w.Header()
	w.contentType = h.Get("Content-Type")
	w.contentEncoding = h.Get("Content-Encoding")

	// Decide buffer-vs-stream BEFORE any body byte is seen.
	if isBoomResponse(w.contentEncoding, w.contentType) {
		if w.clientAcceptsBoom {
			// Common case (e.g. gamegearstation / ppr / betaradio SSR when a client opted into
			// BOOM): the backend already produced a BOOM body and the client can read it. Account
			// the savings from the backend's own X-Boom-* size headers — no decode, so this works
			// even when this pure-Go (CGO-off) build cannot decode a natively-encoded body — and
			// stream the body through byte-for-byte.
			w.accountFromHeaders(h)
			w.stream = true
			w.ResponseWriter.WriteHeader(statusCode)
			return
		}
		// Rare: a BOOM body bound for a client that did NOT advertise BOOM. Buffer it so finish()
		// can decode it to the original bytes before delivery. (In this fleet wa strips upstream
		// Accept-Encoding, and a backend only emits BOOM when the client advertised it, so this
		// branch is effectively unreachable — kept for correctness.)
		return
	}
	if !w.clientAcceptsBoom {
		// Plain response, non-boom client: nothing for BOOM to do — stream straight through.
		w.stream = true
		w.ResponseWriter.WriteHeader(statusCode)
		return
	}
	// Plain response, boom-capable client: buffer so finish() can BOOM-encode it. Header is
	// written in finish() once the encode decision is made.
}

func (w *responseWriter) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.stream {
		return w.ResponseWriter.Write(data)
	}
	return w.buf.Write(data)
}

// accountFromHeaders records the per-interface savings of a backend-emitted BOOM response using
// the backend's own X-Boom-Original-Size / X-Boom-Compressed-Size (or Content-Length) headers.
// Best-effort and idempotent: without an original-size header it records nothing.
func (w *responseWriter) accountFromHeaders(h http.Header) {
	if w.accounted {
		return
	}
	orig := statHeaderInt(h, "X-Boom-Original-Size")
	if orig <= 0 {
		return
	}
	comp := statHeaderInt(h, "X-Boom-Compressed-Size")
	if comp <= 0 {
		comp = statHeaderInt(h, "Content-Length")
	}
	if comp <= 0 {
		return
	}
	// Original (pre-BOOM) content type for the per-type split: the backend's own
	// X-Boom-Original-Content-Type when present (ppr/nginx-filter sets it), else the response's
	// Content-Type (ggs keeps text/html on the BOOM response), else whatever we captured.
	ct := h.Get("X-Boom-Original-Content-Type")
	if ct == "" {
		ct = h.Get("X-Boom-Original-Type")
	}
	if ct == "" {
		ct = w.contentType
	}
	boomcodec.AddHTTPSavingsFor(w.iface, orig, comp, true, ct)
	w.accounted = true
}

// finish writes the final response for the BUFFERED paths. Streamed responses (the common
// backend-BOOM-to-boom-client case and the plain-to-non-boom-client case) were already written
// through in Write, so finish is a no-op for them.
func (w *responseWriter) finish() {
	if w.stream {
		return
	}
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}
	body := w.buf.Bytes()
	origSize := len(body)

	// Buffered BOOM body bound for a non-boom client (rare — see WriteHeader): account from the
	// backend's size headers, then DECODE to the original bytes via the library's faithful
	// format-dispatching decoder (text stays text, a JSON object becomes JSON) so the client gets
	// readable content. If this pure-Go build cannot decode the body (native codec), forward the
	// BOOM body unchanged as a last resort.
	if isBoomResponse(w.contentEncoding, w.contentType) || boom.IsValidBoom(body) {
		w.accountFromHeaders(w.Header())
		if decoded, ct, ok := decodeBoomBody(w.Header(), body); ok {
			if !w.accounted {
				// No size headers to account from — use the decoded size as the counterfactual.
				dct := ct
				if dct == "" {
					dct = w.contentType
				}
				boomcodec.AddHTTPSavingsFor(w.iface, len(decoded), origSize, true, dct)
				w.accounted = true
			}
			h := w.Header()
			h.Del("Content-Encoding")
			stripBoomStatHeaders(h)
			if ct != "" {
				h.Set("Content-Type", ct)
			}
			h.Set("Content-Length", strconv.Itoa(len(decoded)))
			w.ResponseWriter.WriteHeader(w.statusCode)
			_, _ = w.ResponseWriter.Write(decoded)
			return
		}
		// Cannot decode — forward the BOOM body as-is (best effort).
		w.passthrough(body)
		return
	}

	// Body is NOT BOOM and the client accepts BOOM: try to BOOM-encode it (the only reason we
	// buffered). Not eligible — pass through byte-for-byte.
	if origSize < w.m.minLength || !w.isCompressibleType() {
		w.passthrough(body)
		return
	}

	encoded, err := w.encode(body)
	if err != nil || len(encoded) == 0 || len(encoded) >= origSize {
		// Encode failed or did not help — pass through.
		w.passthrough(body)
		return
	}

	// Fold the real byte delta into the shared savings counters, attributed to this interface and
	// its content type (w.contentType is the original plain body type we just BOOM-encoded).
	boomcodec.AddHTTPSavingsFor(w.iface, origSize, len(encoded), false, w.contentType)

	// Required BOOM response headers (docs/BOOM-HTTP-COMPRESSION-PIPELINE.md).
	h := w.Header()
	h.Set("Content-Encoding", "boom")
	h.Set("Vary", "Accept-Encoding")
	h.Set("X-Boom-Source", "traefik-boomhttp")
	h.Set("X-Boom-Original-Content-Type", w.contentType)
	h.Set("X-Boom-Quality", strconv.Itoa(w.m.quality))
	h.Set("X-Boom-Original-Size", strconv.Itoa(origSize))
	h.Set("X-Boom-Compressed-Size", strconv.Itoa(len(encoded)))
	h.Set("Content-Length", strconv.Itoa(len(encoded)))

	w.ResponseWriter.WriteHeader(w.statusCode)
	_, _ = w.ResponseWriter.Write(encoded)
}

// passthrough writes the original body unmodified.
func (w *responseWriter) passthrough(body []byte) {
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.ResponseWriter.WriteHeader(w.statusCode)
	_, _ = w.ResponseWriter.Write(body)
}

// decodeBoomBody faithfully decodes a BOOM response body back to its original bytes via the
// library's format-dispatching decoder: a text/CSS/micro body yields its original bytes, a BOOM
// object body yields its JSON. ok=false when this build cannot decode the body (e.g. a
// natively-encoded body under CGO_ENABLED=0). contentType comes from the backend's
// X-Boom-Original-Content-Type / X-Boom-Original-Type header (application/json for an object).
func decodeBoomBody(h http.Header, body []byte) (out []byte, contentType string, ok bool) {
	db, err := boom.DecodeBody(body)
	if err != nil {
		return nil, "", false
	}
	ct := h.Get("X-Boom-Original-Content-Type")
	if ct == "" {
		ct = h.Get("X-Boom-Original-Type")
	}
	if db.IsValue {
		jb, jerr := json.Marshal(db.Value)
		if jerr != nil {
			return nil, "", false
		}
		if ct == "" {
			ct = "application/json"
		}
		return jb, ct, true
	}
	return db.Bytes, ct, true
}

// stripBoomStatHeaders removes the X-Boom-* stats headers from a response whose BOOM body we have
// decoded back to plain, so the delivered response carries no stale BOOM metadata.
func stripBoomStatHeaders(h http.Header) {
	for _, k := range []string{
		"X-Boom-Source", "X-Boom-Mode", "X-Boom-Quality",
		"X-Boom-Original-Size", "X-Boom-Compressed-Size",
		"X-Boom-Original-Content-Type", "X-Boom-Original-Type",
	} {
		h.Del(k)
	}
}

// encode BOOM-encodes an eligible body using only pure-Go paths: a JSON body is parsed and
// object-encoded (boom.Encode), any other text is rANS text-encoded (boom.TextEncode).
func (w *responseWriter) encode(body []byte) ([]byte, error) {
	ct := strings.ToLower(w.contentType)
	if strings.Contains(ct, "json") {
		var parsed any
		if json.Unmarshal(body, &parsed) == nil {
			return boom.Encode(parsed)
		}
		// Malformed JSON — fall through to the text path.
	}
	return boom.TextEncode(string(body), w.m.quality)
}

func (w *responseWriter) isCompressibleType() bool {
	ct := strings.ToLower(w.contentType)
	for _, t := range w.m.types {
		if strings.Contains(ct, strings.ToLower(t)) {
			return true
		}
	}
	return false
}

// Flush implements http.Flusher so the chain can flush through to the real writer.
func (w *responseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap returns the underlying ResponseWriter for the traefik response-writer chain.
func (w *responseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
