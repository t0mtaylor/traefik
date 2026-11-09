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
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	boom "github.com/t0mtaylor/boom-format-go"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/instanceinfo"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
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
	types              []string

	st       store
	node     string
	savinKey string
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
		types:              config.Types,
		node:               resolveNode(config.Node),
	}
	m.savinKey = prefix + m.node

	if config.ValkeyAddr != "" || len(config.ValkeySentinels) > 0 {
		m.st = newValkeyStore(config.ValkeyAddr, config.ValkeySentinels, config.ValkeyMaster, config.ValkeyPassword, config.ValkeyDB)
		go m.savingsLoop(ctx)
	}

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
	if !accepts && !m.accountBackendBoom {
		m.next.ServeHTTP(rw, req)
		return
	}
	wrapper := &responseWriter{
		ResponseWriter:    rw,
		m:                 m,
		buf:               &bytes.Buffer{},
		clientAcceptsBoom: accepts,
	}
	m.next.ServeHTTP(wrapper, req)
	wrapper.finish()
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
	for {
		select {
		case <-ctx.Done():
			_ = m.st.Close()
			return
		case <-ticker.C:
			m.publishSavings(ctx)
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

// responseWriter buffers the upstream body so it can be BOOM-encoded before being flushed.
type responseWriter struct {
	http.ResponseWriter

	m                 *boomHTTP
	buf               *bytes.Buffer
	statusCode        int
	contentType       string
	wroteHeader       bool
	clientAcceptsBoom bool
}

func (w *responseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.statusCode = statusCode
	w.contentType = w.Header().Get("Content-Type")
}

func (w *responseWriter) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.buf.Write(data)
}

// finish decides whether to compress the buffered body and writes the final response.
func (w *responseWriter) finish() {
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}
	body := w.buf.Bytes()
	origSize := len(body)

	// Backend-emitted BOOM accounting: if the backend already produced a BOOM body (magic bytes),
	// account its savings here (JSON counterfactual vs actual BOOM) EXACTLY ONCE and never
	// re-encode it. This branch returns before the encode+AddHTTPSavings path below, so a given
	// response is counted at most once.
	if boom.IsValidBoom(body) {
		if v, derr := boom.Decode(body); derr == nil {
			if jsonOut, jerr := json.Marshal(v); jerr == nil {
				boomcodec.AddHTTPSavings(len(jsonOut), origSize) // JSON counterfactual vs actual BOOM — count ONCE
				if !w.clientAcceptsBoom {
					// client can't read BOOM -> deliver the decoded JSON
					h := w.Header()
					h.Del("Content-Encoding")
					h.Set("Content-Type", "application/json")
					h.Set("Content-Length", strconv.Itoa(len(jsonOut)))
					w.ResponseWriter.WriteHeader(w.statusCode)
					_, _ = w.ResponseWriter.Write(jsonOut)
					return
				}
			}
		}
		// client accepts BOOM (or decode/marshal failed) -> forward the BOOM body as-is
		h := w.Header()
		h.Set("Content-Encoding", "boom")
		h.Set("Vary", "Accept-Encoding")
		w.passthrough(body)
		return
	}

	// Body is NOT already BOOM. If we only buffered to inspect for a backend BOOM body (the client
	// did not ask for BOOM), pass the ORIGINAL through unchanged — never hand a non-boom client a
	// re-encoded BOOM body.
	if !w.clientAcceptsBoom {
		w.passthrough(body)
		return
	}

	// Not eligible — pass through byte-for-byte.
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

	// Fold the real byte delta into the shared savings counters.
	boomcodec.AddHTTPSavings(origSize, len(encoded))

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
