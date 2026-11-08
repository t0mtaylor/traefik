package ttdfblock

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// capturedReq records exactly what the client sent so the tests can assert the verified TTDF
// contract (action/version query, headers, raw JSON body) byte-for-byte.
type capturedReq struct {
	mu     sync.Mutex
	action string
	ver    string
	apiKey string
	verHdr string
	ctype  string
	body   map[string]any
}

func fakeTTDFServer(t *testing.T, cap *capturedReq, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap.mu.Lock()
		defer cap.mu.Unlock()
		cap.action = r.URL.Query().Get("action")
		cap.ver = r.URL.Query().Get("v")
		cap.apiKey = r.Header.Get("X-API-Key")
		cap.verHdr = r.Header.Get("X-TTDF-Version")
		cap.ctype = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &cap.body)
		w.WriteHeader(status)
	}))
}

func newTestClient(endpoint string) *ttdfClient {
	return newTTDFClient(endpoint, "SECRET_API_KEY", "7", "mx01", "traefik", "permanent", "traefik-ttdfblock", 0)
}

// MONITOR path: action=webhook, body {ip, jail, action:"ban", server_name, api_key}. It must
// NEVER use add_long_term_block.
func TestClient_Monitor_ExactContract(t *testing.T) {
	cap := &capturedReq{}
	srv := fakeTTDFServer(t, cap, http.StatusOK)
	defer srv.Close()

	c := newTestClient(srv.URL)
	if err := c.SubmitMonitor(context.Background(), "198.51.100.5"); err != nil {
		t.Fatalf("SubmitMonitor: %v", err)
	}

	cap.mu.Lock()
	defer cap.mu.Unlock()
	if cap.action != "webhook" {
		t.Fatalf("monitor action=%q want webhook (MUST NEVER be add_long_term_block)", cap.action)
	}
	if cap.ver != "7" || cap.verHdr != "7" {
		t.Fatalf("version query/header = %q/%q want 7", cap.ver, cap.verHdr)
	}
	if cap.apiKey != "SECRET_API_KEY" || cap.ctype != "application/json" {
		t.Fatalf("headers wrong: key=%q ctype=%q", cap.apiKey, cap.ctype)
	}
	if cap.body["ip"] != "198.51.100.5" || cap.body["jail"] != "traefik" || cap.body["action"] != "ban" {
		t.Fatalf("monitor body wrong: %#v", cap.body)
	}
	if cap.body["server_name"] != "mx01" || cap.body["api_key"] != "SECRET_API_KEY" {
		t.Fatalf("monitor body missing server_name/api_key: %#v", cap.body)
	}
	if _, bad := cap.body["ip_address"]; bad {
		t.Fatalf("monitor body must NOT carry an enforce field: %#v", cap.body)
	}
}

// ENFORCE path: action=add_long_term_block, body {ip_address, block_type:"permanent",
// duration_days:0, reason}.
func TestClient_Enforce_ExactContract(t *testing.T) {
	cap := &capturedReq{}
	srv := fakeTTDFServer(t, cap, http.StatusOK)
	defer srv.Close()

	c := newTestClient(srv.URL)
	if err := c.SubmitEnforce(context.Background(), "198.51.100.6", "abuse"); err != nil {
		t.Fatalf("SubmitEnforce: %v", err)
	}

	cap.mu.Lock()
	defer cap.mu.Unlock()
	if cap.action != "add_long_term_block" {
		t.Fatalf("enforce action=%q want add_long_term_block", cap.action)
	}
	if cap.body["ip_address"] != "198.51.100.6" || cap.body["block_type"] != "permanent" {
		t.Fatalf("enforce body wrong: %#v", cap.body)
	}
	// duration_days 0 round-trips as a JSON number.
	if dd, ok := cap.body["duration_days"].(float64); !ok || dd != 0 {
		t.Fatalf("enforce duration_days wrong: %#v", cap.body["duration_days"])
	}
	if cap.body["reason"] != "abuse" {
		t.Fatalf("enforce reason wrong: %#v", cap.body["reason"])
	}
}

// A non-2xx TTDF response is an error, with the API key redacted from the message.
func TestClient_ErrorRedactsAPIKey(t *testing.T) {
	cap := &capturedReq{}
	srv := fakeTTDFServer(t, cap, http.StatusForbidden)
	defer srv.Close()

	c := newTestClient(srv.URL)
	err := c.SubmitMonitor(context.Background(), "198.51.100.5")
	if err == nil {
		t.Fatal("expected an error on a 403 response")
	}
	if containsAny(err.Error(), "SECRET_API_KEY") {
		t.Fatalf("error leaked the API key: %v", err)
	}
}
