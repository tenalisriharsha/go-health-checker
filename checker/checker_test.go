package checker

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseConfigValid(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{
		"timeout_ms": 1500,
		"endpoints": [
			{"name": "a", "url": "http://localhost:8080/health"},
			{"name": "b", "url": "https://example.com"}
		]
	}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Endpoints) != 2 {
		t.Fatalf("expected 2 endpoints, got %d", len(cfg.Endpoints))
	}
	if got := cfg.Timeout(); got != 1500*time.Millisecond {
		t.Errorf("expected timeout 1.5s, got %v", got)
	}
}

func TestParseConfigDefaultTimeout(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"endpoints": [{"name": "a", "url": "http://x.test"}]}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cfg.Timeout(); got != DefaultTimeout {
		t.Errorf("expected default timeout %v, got %v", DefaultTimeout, got)
	}
}

func TestParseConfigErrors(t *testing.T) {
	cases := map[string]string{
		"invalid json": `{not json`,
		"no endpoints": `{"endpoints": []}`,
		"missing name": `{"endpoints": [{"url": "http://x.test"}]}`,
		"missing url":  `{"endpoints": [{"name": "a"}]}`,
		"bad scheme":   `{"endpoints": [{"name": "a", "url": "ftp://x.test"}]}`,
		"relative url": `{"endpoints": [{"name": "a", "url": "/health"}]}`,
		"unknown key":  `{"timeout": 100, "endpoints": [{"name": "a", "url": "http://x.test"}]}`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(input)); err == nil {
				t.Errorf("expected error for %s, got nil", name)
			}
		})
	}
}

// TestParseConfigTypoInTimeoutKey guards against issue #3: a typo like
// "timeout" instead of "timeout_ms" must not silently fall back to the
// default timeout with no indication anything was wrong.
func TestParseConfigTypoInTimeoutKey(t *testing.T) {
	if _, err := ParseConfig([]byte(`{
		"timeout": 100,
		"endpoints": [{"name": "a", "url": "http://x.test"}]
	}`)); err == nil {
		t.Fatalf("expected error for unknown config key \"timeout\", got nil")
	}
}

// TestParseConfigCaseVariantKeyRejected guards against issue #14: a key that
// differs only in case from a documented field name (e.g. "Timeout_Ms"
// instead of "timeout_ms", or "NAME"/"URL" instead of "name"/"url") must be
// rejected the same way a differently-named typo already is, instead of
// being silently matched to the real field by encoding/json's
// case-insensitive field lookup.
func TestParseConfigCaseVariantKeyRejected(t *testing.T) {
	cases := map[string]string{
		"case variant top-level key": `{
			"Timeout_Ms": 1,
			"endpoints": [{"name": "a", "url": "http://x.test"}]
		}`,
		"case variant endpoint keys": `{
			"timeout_ms": 5000,
			"endpoints": [{"NAME": "a", "URL": "http://x.test"}]
		}`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(input)); err == nil {
				t.Errorf("expected error for %s, got nil", name)
			}
		})
	}
}

// TestParseConfigRejectsDuplicateEndpointNames guards against issue #5:
// two endpoints sharing the same name must be rejected, since downstream
// reporting identifies endpoints by name and silently accepting duplicates
// makes results ambiguous.
func TestParseConfigRejectsDuplicateEndpointNames(t *testing.T) {
	_, err := ParseConfig([]byte(`{
		"endpoints": [
			{"name": "a", "url": "http://x.test"},
			{"name": "a", "url": "http://y.test"}
		]
	}`))
	if err == nil {
		t.Fatal("expected error for duplicate endpoint name \"a\", got nil")
	}
}

// TestParseConfigRejectsEmptyHost guards against issue #5: a URL like
// "http://:80" parses successfully with an empty hostname, which net/url
// does not reject, but it is not a usable endpoint and must fail validation.
func TestParseConfigRejectsEmptyHost(t *testing.T) {
	_, err := ParseConfig([]byte(`{
		"endpoints": [{"name": "a", "url": "http://:80"}]
	}`))
	if err == nil {
		t.Fatal("expected error for url with empty host \"http://:80\", got nil")
	}
}

// TestParseConfigRejectsOutOfRangeTimeout guards against issue #5: a
// timeout_ms value large enough that timeout_ms * time.Millisecond
// overflows int64 silently turns into a negative time.Duration from
// Config.Timeout(), rather than falling back to the default or being
// rejected outright. Such out-of-range values must be rejected at parse
// time.
func TestParseConfigRejectsOutOfRangeTimeout(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{
		"timeout_ms": 9223372036854775807,
		"endpoints": [{"name": "a", "url": "http://x.test"}]
	}`))
	if err == nil {
		if got := cfg.Timeout(); got <= 0 {
			t.Fatalf("expected an error for out-of-range timeout_ms, got no error and a non-positive Timeout() of %v", got)
		}
		t.Fatal("expected error for out-of-range timeout_ms, got nil")
	}
}

// TestParseConfigRejectsNegativeTimeout guards against issue #19: a
// negative timeout_ms (e.g. from a typo or bad arithmetic in a generated
// config) must be rejected outright, not silently treated as "unset" and
// replaced with DefaultTimeout. This mirrors the existing rejection of a
// negative -timeout CLI flag.
func TestParseConfigRejectsNegativeTimeout(t *testing.T) {
	_, err := ParseConfig([]byte(`{
		"timeout_ms": -100,
		"endpoints": [{"name": "a", "url": "http://x.test"}]
	}`))
	if err == nil {
		t.Fatal("expected error for negative timeout_ms, got nil")
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "nope.json")); err == nil {
		t.Error("expected error for missing file, got nil")
	}
}

func TestLoadConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	want := `{"endpoints": [{"name": "a", "url": "http://x.test"}]}`
	if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Endpoints[0].Name != "a" {
		t.Errorf("expected endpoint name %q, got %q", "a", cfg.Endpoints[0].Name)
	}
}

// TestExampleConfigDoesNotProbeThirdPartyHosts guards against issue #5: the
// documented quick-start config.example.json probed third-party sites
// (httpbin.org was the source of a timeout reported in an earlier
// screenshot), making the "run the example" quick-start flaky depending on
// the health of hosts nobody in this project controls. The example config
// must only reference stable/local endpoints.
func TestExampleConfigDoesNotProbeThirdPartyHosts(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "config.example.json"))
	if err != nil {
		t.Fatalf("read config.example.json: %v", err)
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		t.Fatalf("parse config.example.json: %v", err)
	}
	for _, ep := range cfg.Endpoints {
		u, err := url.Parse(ep.URL)
		if err != nil {
			t.Fatalf("endpoint %q: parse url %q: %v", ep.Name, ep.URL, err)
		}
		if u.Hostname() == "httpbin.org" {
			t.Errorf("endpoint %q uses third-party host %q, which is a known source of flaky timeouts; point the example at a local test server or a stable endpoint instead", ep.Name, u.Hostname())
		}
	}
}

func TestCheckHealthyEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	res := New(time.Second).check(Endpoint{Name: "ok", URL: srv.URL})
	if !res.Healthy {
		t.Errorf("expected healthy, got error %q", res.Error)
	}
	if res.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", res.StatusCode)
	}
}

func TestCheckRedirectCountsHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	res := New(time.Second).check(Endpoint{Name: "redirect", URL: srv.URL})
	if !res.Healthy {
		t.Errorf("expected redirect chain to be healthy, got %q", res.Error)
	}
}

func TestCheckServerErrorUnhealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	res := New(time.Second).check(Endpoint{Name: "bad", URL: srv.URL})
	if res.Healthy {
		t.Error("expected unhealthy for status 500")
	}
	if res.StatusCode != http.StatusInternalServerError {
		t.Errorf("expected status 500, got %d", res.StatusCode)
	}
	if res.Error == "" {
		t.Error("expected error message for unhealthy endpoint")
	}
}

func TestCheckConnectionRefused(t *testing.T) {
	// Grab a free port and close it so nothing is listening.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	res := New(time.Second).check(Endpoint{Name: "down", URL: "http://" + addr})
	if res.Healthy {
		t.Error("expected unhealthy for refused connection")
	}
	if res.Error == "" {
		t.Error("expected error message for refused connection")
	}
}

func TestCheckTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	start := time.Now()
	res := New(50 * time.Millisecond).check(Endpoint{Name: "slow", URL: srv.URL})
	if res.Healthy {
		t.Error("expected unhealthy on timeout")
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Errorf("check took %v, expected it to abort near the 50ms timeout", elapsed)
	}
}

// TestCheckSlowBodyUnhealthyOnTimeout guards against issue #9: a server that
// sends 200 OK quickly but then stalls while streaming the body past the
// configured timeout must be reported unhealthy, with LatencyMs reflecting
// the full stalled request rather than just the time-to-headers.
func TestCheckSlowBodyUnhealthyOnTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte("too-late-body"))
	}))
	defer srv.Close()

	res := New(50 * time.Millisecond).check(Endpoint{Name: "slow-body", URL: srv.URL})
	if res.Healthy {
		t.Errorf("expected unhealthy when the body stalls past the timeout, got healthy result: %+v", res)
	}
	if res.Error == "" {
		t.Error("expected an error describing the stalled body read, got none")
	}
	if res.LatencyMs < 50 {
		t.Errorf("expected LatencyMs to reflect the full stalled request (>=50ms), got %d", res.LatencyMs)
	}
}

// TestCheckTruncatedBodyReportsStatusCode guards against issue #18: a server
// that sends a valid status line and a Content-Length larger than the bytes
// it actually writes before closing the connection must still report the
// status code it sent, even though draining the (truncated) body fails.
func TestCheckTruncatedBodyReportsStatusCode(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// Discard the request line/headers; we don't need to parse them for this test.
		buf := make([]byte, 4096)
		_, _ = conn.Read(buf)
		// Promise 100 body bytes via Content-Length but only send 5, then close.
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nshort"))
	}()

	res := New(time.Second).check(Endpoint{Name: "truncated", URL: "http://" + l.Addr().String() + "/"})
	if res.Healthy {
		t.Errorf("expected unhealthy for a truncated body, got healthy result: %+v", res)
	}
	if res.Error == "" {
		t.Error("expected an error describing the truncated body read, got none")
	}
	if res.StatusCode != http.StatusOK {
		t.Errorf("expected StatusCode to be 200 (the status line the server actually sent) even though the body drain failed, got %d", res.StatusCode)
	}
}

func TestCheckAllPreservesOrderAndSummarizes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	endpoints := []Endpoint{
		{Name: "first-ok", URL: srv.URL + "/ok"},
		{Name: "second-bad", URL: srv.URL + "/bad"},
		{Name: "third-ok", URL: srv.URL + "/ok"},
	}
	report := New(2 * time.Second).CheckAll(endpoints)

	if report.Summary.Total != 3 || report.Summary.Healthy != 2 || report.Summary.Unhealthy != 1 {
		t.Errorf("unexpected summary: %+v", report.Summary)
	}
	for i, ep := range endpoints {
		if report.Results[i].Name != ep.Name {
			t.Errorf("result %d: expected name %q, got %q", i, ep.Name, report.Results[i].Name)
		}
	}
	if report.CheckedAt == "" {
		t.Error("expected CheckedAt to be set")
	}
}

func TestCheckAllConcurrency(t *testing.T) {
	const delay = 100 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	endpoints := make([]Endpoint, 5)
	for i := range endpoints {
		endpoints[i] = Endpoint{Name: fmt.Sprintf("ep-%d", i), URL: srv.URL}
	}

	start := time.Now()
	report := New(2 * time.Second).CheckAll(endpoints)
	elapsed := time.Since(start)

	if report.Summary.Healthy != 5 {
		t.Errorf("expected 5 healthy, got %d", report.Summary.Healthy)
	}
	// Sequential would take >= 500ms; concurrent should finish well under.
	if elapsed > 400*time.Millisecond {
		t.Errorf("checks appear sequential: took %v for 5x%v", elapsed, delay)
	}
}
