package aibots

import (
	"context"
	"io"
	"net/http"
	"time"
)

// refreshHTTPTimeout bounds the optional remote list fetch. The embedded list is always the
// fallback, so a slow/unreachable source never stalls anything user-visible.
const refreshHTTPTimeout = 10 * time.Second

// refreshMaxBytes caps the remote list body we will read, so a hostile/garbage endpoint cannot
// balloon memory.
const refreshMaxBytes = 8 << 20 // 8 MiB

// applyList rebuilds the matcher from a parsed list under the instance selection and swaps it in
// atomically. It records the source + refresh time for the health heartbeat and dashboard. It
// NEVER empties a populated matcher: an empty/failed parse is handled by the caller (which keeps
// the previous matcher).
func (a *aiBots) applyList(bl *botList, source string) {
	if bl == nil || len(bl.records) == 0 {
		return
	}
	recs := a.selection.apply(bl)
	a.matcher.swap(buildMatcher(recs))
	if a.metrics != nil {
		a.metrics.ListSize.Set(float64(a.matcher.len()))
	}
	if a.stats != nil {
		a.stats.setGauge(statListSize, int64(a.matcher.len()))
		a.stats.setGauge(statRefreshTS, time.Now().UnixMilli())
	}
	a.refreshMu.Lock()
	a.lastRefreshMs = time.Now().UnixMilli()
	a.refreshSource = source
	a.refreshMu.Unlock()
}

// refreshLoop periodically refreshes the list from the remote source, falling back to the
// embedded copy on any error. It never empties a populated matcher on a transient failure.
func (a *aiBots) refreshLoop(ctx context.Context, interval time.Duration) {
	a.refreshOnce(ctx)
	if interval <= 0 {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.refreshOnce(ctx)
		}
	}
}

// refreshOnce fetches the remote list and applies it. On any fetch/parse error it records the
// error and keeps the current (embedded or last-good) matcher — fail-safe, never empty.
func (a *aiBots) refreshOnce(ctx context.Context) {
	if a.listURL == "" {
		return
	}
	data, err := a.fetchRemote(ctx)
	if err != nil {
		a.recordRefreshErr(err.Error())
		return
	}
	bl := parseRobotsJSON(data)
	if bl == nil || len(bl.records) == 0 {
		a.recordRefreshErr("remote list parsed empty; kept previous list")
		return
	}
	a.applyList(bl, "remote")
}

func (a *aiBots) recordRefreshErr(msg string) {
	a.refreshMu.Lock()
	a.lastRefreshErr = truncate(msg, 200)
	a.lastRefreshErrMs = time.Now().UnixMilli()
	a.refreshMu.Unlock()
}

// fetchRemote GETs the list URL with a bounded timeout and body size.
func (a *aiBots) fetchRemote(ctx context.Context) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, refreshHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, a.listURL, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: refreshHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{code: resp.StatusCode}
	}
	return io.ReadAll(io.LimitReader(resp.Body, refreshMaxBytes))
}

type httpStatusError struct{ code int }

func (e *httpStatusError) Error() string { return "remote list fetch: unexpected status " + itoa(e.code) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
