package ttdfblock

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// TTDF API contract (verified against the fleet scripts — /opt/ttdf/ttdf-common.sh,
// /root/ttdf_deploy/api/public/webhook.php). This submitter reuses it exactly:
//
//	POST <endpoint>?action=<a>&v=<ver>
//	headers: X-API-Key: <key>, X-TTDF-Version: <ver>, Content-Type: application/json
//	raw JSON body; connect-timeout 5s, bounded total ~8s.
//
//	MONITOR (evidence only, non-destructive): action=webhook
//	  body {ip, jail, action:"ban", server_name, api_key}
//	ENFORCE (fast firewall-tier block, ≤5–10 min propagation): action=add_long_term_block
//	  body {ip_address, block_type:"permanent", duration_days:0, reason}
const (
	ttdfActionMonitor = "webhook"
	ttdfActionEnforce = "add_long_term_block"

	ttdfConnectTimeout = 5 * time.Second
	ttdfTotalTimeout   = 8 * time.Second
)

// submitter is the TTDF submission surface. An interface so the hot-path/worker tests can inject
// a fake and assert the exact action/headers/body without a live TTDF server.
type submitter interface {
	// SubmitMonitor sends the non-destructive ban event (evidence only). It MUST NEVER cause a
	// firewall-tier block.
	SubmitMonitor(ctx context.Context, ip string) error
	// SubmitEnforce sends the firewall-tier add_long_term_block.
	SubmitEnforce(ctx context.Context, ip, reason string) error
}

// ttdfClient is the HTTP-backed submitter.
type ttdfClient struct {
	endpoint   string
	apiKey     string
	apiVersion string
	serverName string
	jail       string
	blockType  string
	sourceTag  string
	durationD  int // enforce duration_days (0 ⇒ permanent)
	hc         *http.Client
}

// newTTDFClient builds a client with a 5s connect timeout and an ~8s overall bound.
func newTTDFClient(endpoint, apiKey, apiVersion, serverName, jail, blockType, sourceTag string, durationDays int) *ttdfClient {
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: ttdfConnectTimeout}).DialContext,
		TLSHandshakeTimeout:   ttdfConnectTimeout,
		ResponseHeaderTimeout: ttdfTotalTimeout,
		ExpectContinueTimeout: time.Second,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
	}
	return &ttdfClient{
		endpoint:   endpoint,
		apiKey:     apiKey,
		apiVersion: apiVersion,
		serverName: serverName,
		jail:       jail,
		blockType:  blockType,
		sourceTag:  sourceTag,
		durationD:  durationDays,
		hc:         &http.Client{Timeout: ttdfTotalTimeout, Transport: tr},
	}
}

// SubmitMonitor implements submitter: the non-destructive ban event. action=webhook.
func (c *ttdfClient) SubmitMonitor(ctx context.Context, ip string) error {
	body := map[string]any{
		"ip":          ip,
		"jail":        c.jail,
		"action":      "ban",
		"server_name": c.serverName,
		"api_key":     c.apiKey,
	}
	if c.sourceTag != "" {
		body["source"] = c.sourceTag
	}
	return c.post(ctx, ttdfActionMonitor, body)
}

// SubmitEnforce implements submitter: the firewall-tier block. action=add_long_term_block.
func (c *ttdfClient) SubmitEnforce(ctx context.Context, ip, reason string) error {
	blockType := c.blockType
	if blockType == "" {
		blockType = "permanent"
	}
	body := map[string]any{
		"ip_address":    ip,
		"block_type":    blockType,
		"duration_days": c.durationD,
		"reason":        reason,
	}
	return c.post(ctx, ttdfActionEnforce, body)
}

// post marshals body to raw JSON and POSTs it to <endpoint>?action=<a>&v=<ver> with the TTDF
// headers. A non-2xx response or any transport error is returned (with the API key redacted).
func (c *ttdfClient) post(ctx context.Context, action string, body map[string]any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return c.redact(err)
	}

	u, err := url.Parse(c.endpoint)
	if err != nil {
		return c.redact(err)
	}
	q := u.Query()
	q.Set("action", action)
	q.Set("v", c.apiVersion)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(raw))
	if err != nil {
		return c.redact(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", c.apiKey)
	req.Header.Set("X-TTDF-Version", c.apiVersion)

	resp, err := c.hc.Do(req)
	if err != nil {
		return c.redact(err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return c.redact(fmt.Errorf("ttdf api %s: status %d", action, resp.StatusCode))
	}
	return nil
}

// redact strips the API key from an error string so it never leaks into logs/dashboard.
func (c *ttdfClient) redact(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	if c.apiKey != "" {
		s = strings.ReplaceAll(s, c.apiKey, "***")
	}
	return fmt.Errorf("%s", truncate(s, 200))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
