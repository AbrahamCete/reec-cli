package reec

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/reec-cli/internal/jsonstrict"
)

const (
	defaultHTTPTimeout           = 45 * time.Second
	defaultStudyTimeout          = 90 * time.Second
	defaultResponseHeaderTimeout = 20 * time.Second
	defaultRetryDelay            = 500 * time.Millisecond
	maxBodyBytes                 = 16 << 20 // 16 MiB HTTP response body cap
	maxRetryAfterSecs            = 5
	maxRetryAfterDelay           = time.Duration(maxRetryAfterSecs) * time.Second
	userAgent                    = "reec-cli/0.1 (+https://github.com/AbrahamCete/reec-cli)"
)

type nonRetryableError struct {
	err error
}

func (e *nonRetryableError) Error() string { return e.err.Error() }
func (e *nonRetryableError) Unwrap() error { return e.err }

var errStudyNotFoundRedirect = errors.New("study not found redirect")

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithBaseURL overrides the upstream origin. Loopback origins disable proxies and
// enforce a loopback-only DialContext.
func WithBaseURL(raw string) ClientOption {
	return func(c *Client) {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if canonical, err := ValidateLoopbackBaseURL(trimmed); err == nil {
			c.baseURL = canonical
			c.loopbackOnly = true
			return
		}
		c.baseURL = trimmed
	}
}

// WithHTTPClient injects a custom *http.Client (primarily for unit tests).
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithRetryDelay overrides the transient retry backoff delay (0 disables sleep in tests).
func WithRetryDelay(d time.Duration) ClientOption {
	return func(c *Client) {
		if d >= 0 {
			c.retryDelay = d
		}
	}
}

// WithNowFunc overrides the clock for deterministic Retry-After and retrieved_at tests.
func WithNowFunc(fn func() time.Time) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.nowFunc = fn
		}
	}
}

// WithSleepFunc overrides context-aware sleeping for deterministic retry tests.
func WithSleepFunc(fn func(context.Context, time.Duration) error) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.sleepFunc = fn
		}
	}
}

func defaultSleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func withDefaultTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, hasDL := ctx.Deadline(); hasDL {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func isAllowedLoopbackHost(host string) bool {
	if equalFoldASCII(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	if addr.Zone() != "" || addr.Is4In6() {
		return false
	}
	return addr == netip.MustParseAddr("127.0.0.1") || addr == netip.MustParseAddr("::1")
}

// ValidateLoopbackBaseURL strictly validates and canonicalizes a REEC_BASE_URL
// override for local testing only. Allows ONLY ASCII localhost, 127.0.0.1, or [::1], with
// http or https scheme, optional port, and no path (other than optional "/"), userinfo,
// query, fragment, or IPv6 zone ID. Canonicalizes scheme and host to lowercase.
func ValidateLoopbackBaseURL(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &ValidationError{Message: "REEC_BASE_URL must be valid UTF-8"}
	}
	if HasControlChars(raw) {
		return "", &ValidationError{Message: "REEC_BASE_URL must not contain control characters"}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: "REEC_BASE_URL must not be empty"}
	}
	if strings.Contains(trimmed, "#") {
		return "", &ValidationError{Message: "REEC_BASE_URL must not contain a fragment"}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &ValidationError{Message: "REEC_BASE_URL is not a valid URL"}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", &ValidationError{Message: "REEC_BASE_URL must use http or https"}
	}
	if u.User != nil {
		return "", &ValidationError{Message: "REEC_BASE_URL must not include credentials"}
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", &ValidationError{Message: "REEC_BASE_URL must not include query parameters"}
	}
	if u.Fragment != "" {
		return "", &ValidationError{Message: "REEC_BASE_URL must not include a fragment"}
	}
	if u.RawPath != "" || (u.Path != "" && u.Path != "/") {
		return "", &ValidationError{Message: "REEC_BASE_URL must be an origin without a path"}
	}
	if u.Host == "" {
		return "", &ValidationError{Message: "REEC_BASE_URL must include a loopback host"}
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", &ValidationError{Message: "REEC_BASE_URL must not contain an empty port"}
	}
	if strings.Count(u.Host, ":") > 1 && !strings.HasPrefix(u.Host, "[") {
		return "", &ValidationError{Message: "REEC_BASE_URL IPv6 addresses must be enclosed in brackets"}
	}
	host := u.Hostname()
	port := u.Port()
	if port != "" {
		p, err := ParseStrictBase10Int(port)
		if err != nil || p < 1 || p > 65535 {
			return "", &ValidationError{Message: "REEC_BASE_URL has an invalid port"}
		}
	}
	if !isAllowedLoopbackHost(host) {
		return "", &ValidationError{Message: "REEC_BASE_URL is restricted to loopback hosts (localhost, 127.0.0.1, ::1)"}
	}
	u.Scheme = scheme
	u.Path = ""
	u.RawPath = ""
	canonHost := strings.ToLower(host)
	if port != "" {
		u.Host = net.JoinHostPort(canonHost, port)
	} else if strings.Contains(canonHost, ":") {
		u.Host = "[" + canonHost + "]"
	} else {
		u.Host = canonHost
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Client is a strictly read-only HTTP client for Spain's official REec clinical trials registry.
type Client struct {
	baseURL      string
	loopbackOnly bool
	httpClient   *http.Client
	retryDelay   time.Duration
	nowFunc      func() time.Time
	sleepFunc    func(context.Context, time.Duration) error
}

// IsLoopbackOverride reports whether this client is targeting a local loopback override.
func (c *Client) IsLoopbackOverride() bool {
	return c != nil && c.loopbackOnly
}

// BaseURL returns the configured upstream origin.
func (c *Client) BaseURL() string {
	if c == nil {
		return DefaultBaseURL
	}
	return c.baseURL
}

func (c *Client) nowRFC3339() string {
	return c.nowFunc().UTC().Format(time.RFC3339)
}

func hardenTransport(tr *http.Transport, loopbackOnly bool) *http.Transport {
	trCopy := tr.Clone()
	trCopy.DisableKeepAlives = true
	if trCopy.ResponseHeaderTimeout == 0 {
		trCopy.ResponseHeaderTimeout = defaultResponseHeaderTimeout
	}
	if loopbackOnly {
		trCopy.Proxy = nil
		trCopy.DialContext = makeLoopbackDialContext()
	}
	return trCopy
}

// NewClient constructs a hardened read-only REec client.
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		baseURL:    DefaultBaseURL,
		retryDelay: defaultRetryDelay,
		nowFunc:    time.Now,
		sleepFunc:  defaultSleepCtx,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	rejectRedirects := makeRejectRedirectChecker()

	if c.httpClient == nil {
		tr := hardenTransport(http.DefaultTransport.(*http.Transport), c.loopbackOnly)
		c.httpClient = &http.Client{
			Transport:     tr,
			CheckRedirect: rejectRedirects,
		}
	} else {
		cloned := *c.httpClient
		cloned.CheckRedirect = rejectRedirects
		switch tr := cloned.Transport.(type) {
		case nil:
			cloned.Transport = hardenTransport(http.DefaultTransport.(*http.Transport), c.loopbackOnly)
		case *http.Transport:
			cloned.Transport = hardenTransport(tr, c.loopbackOnly)
		}
		c.httpClient = &cloned
	}
	return c
}

func makeLoopbackDialContext() func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback override blocked invalid dial address"}}
		}
		if !isAllowedLoopbackHost(host) {
			return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback override blocked non-loopback dial target"}}
		}
		if parsed, err := netip.ParseAddr(host); err == nil {
			if !parsed.IsLoopback() || parsed.Zone() != "" || parsed.Is4In6() {
				return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback override blocked non-loopback IP"}}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(parsed.String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, &UpstreamError{Message: "failed to resolve loopback host"}
		}
		var firstErr error
		for _, ipAddr := range ips {
			parsed, ok := netip.AddrFromSlice(ipAddr.IP)
			if !ok {
				return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback host resolved to invalid IP"}}
			}
			parsed = parsed.Unmap()
			if !parsed.IsLoopback() {
				return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback host resolved to non-loopback IP (blocked)"}}
			}
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(parsed.String(), port))
			if derr == nil {
				return conn, nil
			}
			if firstErr == nil {
				firstErr = derr
			}
		}
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, &nonRetryableError{err: &UpstreamError{Message: "no loopback address available"}}
	}
}

func canonicalPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if equalFoldASCII(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// makeRejectRedirectChecker rejects every upstream redirect (used for all endpoints
// other than the allowlisted study bootstrap flow).
func makeRejectRedirectChecker() func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted unexpected redirect (blocked)"}}
	}
}

// makeStudyRedirectChecker allows ONLY the same-origin redirect from
// GET /reec/estudio/<euct> to /reec/public/detail.html. Same-origin redirects to
// /reec/public/web.html from that bootstrap request are reported as study-not-found;
// every other redirect target is rejected.
func makeStudyRedirectChecker(baseRaw, studyPath string) func(req *http.Request, via []*http.Request) error {
	baseU, _ := url.Parse(baseRaw)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) != 1 {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted multiple or unexpected redirects (blocked)"}}
		}
		orig := via[0]
		if orig == nil || orig.URL == nil || req == nil || req.URL == nil || baseU == nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect target could not be verified"}}
		}
		if orig.Method != http.MethodGet || orig.URL.EscapedPath() != studyPath {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted unexpected redirect (blocked)"}}
		}
		if !equalFoldASCII(baseU.Scheme, req.URL.Scheme) ||
			!equalFoldASCII(baseU.Hostname(), req.URL.Hostname()) ||
			canonicalPort(baseU) != canonicalPort(req.URL) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-origin redirect (blocked)"}}
		}
		if req.URL.User != nil || req.URL.Fragment != "" || req.URL.RawPath != "" {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect target could not be verified (blocked)"}}
		}
		targetPath := req.URL.EscapedPath()
		lowerPath := strings.ToLower(targetPath)
		if strings.ContainsAny(targetPath, "\\") ||
			strings.Contains(lowerPath, "%2f") ||
			strings.Contains(lowerPath, "%5c") ||
			strings.Contains(targetPath, "..") {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect target could not be verified (blocked)"}}
		}
		if req.URL.RawQuery != "" || req.URL.ForceQuery {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted redirect with query parameters (blocked)"}}
		}
		switch targetPath {
		case "/reec/public/detail.html":
			return nil
		case "/reec/public/web.html":
			return errStudyNotFoundRedirect
		default:
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted redirect outside the allowlisted study detail path (blocked)"}}
		}
	}
}

// parseRetryAfterStrictly parses HTTP Retry-After headers conservatively.
// Returns (delay, retryable, sanitizedHeader).
// Absent header -> (fallbackDelay, true, "").
// Multiple conflicting/blank/unparseable/negative/>5s headers -> fail closed (retryable=false).
func parseRetryAfterStrictly(headers []string, now time.Time, fallback time.Duration) (time.Duration, bool, string) {
	if len(headers) == 0 {
		return fallback, true, ""
	}
	if len(headers) > 1 {
		return 0, false, RedactSensitive(strings.Join(headers, ", "))
	}
	raw := trimASCIIOWS(headers[0])
	if raw == "" || HasControlChars(raw) {
		return 0, false, RedactSensitive(headers[0])
	}
	if secs, err := ParseStrictBase10Int(raw); err == nil {
		// Reject before converting to time.Duration: secs * time.Second can overflow int64
		// and wrap to a small or negative duration that would fail open.
		if secs > maxRetryAfterSecs {
			return 0, false, raw
		}
		d := time.Duration(secs) * time.Second
		if d > maxRetryAfterDelay {
			return 0, false, raw
		}
		return d, true, raw
	}
	if ts, err := http.ParseTime(raw); err == nil {
		d := ts.Sub(now)
		if d < 0 {
			d = 0
		}
		if d > maxRetryAfterDelay {
			return 0, false, raw
		}
		return d, true, raw
	}
	return 0, false, RedactSensitive(raw)
}

func trimASCIIOWS(s string) string {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	end := len(s)
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return s[start:end]
}

func isPermanentTLSError(err error) bool {
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	var sysRoots x509.SystemRootsError
	var recordHdr tls.RecordHeaderError
	var alert tls.AlertError
	var opErr *net.OpError
	// crypto/tls reports fatal alerts as net.OpError with these operations.
	if errors.As(err, &opErr) && (opErr.Op == "remote error" || opErr.Op == "local error") {
		return true
	}
	return errors.As(err, &alert) || errors.As(err, &unknownAuth) ||
		errors.As(err, &hostErr) ||
		errors.As(err, &certInvalid) ||
		errors.As(err, &sysRoots) ||
		errors.As(err, &recordHdr)
}

func isDecompressionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) {
		return true
	}
	var corrupt flate.CorruptInputError
	if errors.As(err, &corrupt) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "gzip") || strings.Contains(msg, "flate")
}

func isTransientNetworkError(err error) bool {
	if err == nil {
		return false
	}
	var nr *nonRetryableError
	if errors.As(err, &nr) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if isPermanentTLSError(err) || isDecompressionError(err) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return true
		}
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

var errBodyTooLarge = errors.New("response body exceeds limit")

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	lr := io.LimitReader(r, limit+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errBodyTooLarge
	}
	return data, nil
}

type httpResult struct {
	Body       []byte
	FinalPath  string
	StatusCode int
}

// request performs one read-only HTTP call with strict status handling and at most one
// bounded retry on 503 (Retry-After <= 5s) or transient network errors.
func (c *Client) request(ctx context.Context, hc *http.Client, method, path string, body []byte, contentType, accept, label string) (*httpResult, error) {
	endpoint := c.baseURL + path
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var bodyReader io.Reader
		if body != nil {
			bodyReader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
		if err != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("failed to build request for %s", label)}
		}
		req.Header.Set("User-Agent", userAgent)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}

		resp, err := hc.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, errStudyNotFoundRedirect) {
				return nil, errStudyNotFoundRedirect
			}
			var nr *nonRetryableError
			if errors.As(err, &nr) {
				var ue *UpstreamError
				if errors.As(nr.err, &ue) {
					return nil, ue
				}
				return nil, &UpstreamError{Message: RedactSensitive(nr.err.Error())}
			}
			if isPermanentTLSError(err) {
				return nil, &UpstreamError{Message: fmt.Sprintf("TLS connection failed for %s: %s", label, RedactSensitive(err.Error()))}
			}
			if isDecompressionError(err) {
				return nil, &UpstreamError{Message: fmt.Sprintf("decompression error for %s: %s", label, RedactSensitive(err.Error()))}
			}
			if attempt == 0 && isTransientNetworkError(err) {
				if serr := c.sleepFunc(ctx, c.retryDelay); serr != nil {
					return nil, serr
				}
				continue
			}
			return nil, &UpstreamError{Message: fmt.Sprintf("network error fetching %s: %s", label, RedactSensitive(err.Error()))}
		}

		data, readErr := readBoundedBody(resp.Body, maxBodyBytes)
		_ = resp.Body.Close()
		finalPath := ""
		if resp.Request != nil && resp.Request.URL != nil {
			finalPath = resp.Request.URL.EscapedPath()
		}

		if resp.StatusCode == http.StatusOK {
			if readErr != nil {
				if errors.Is(readErr, errBodyTooLarge) {
					return nil, &UpstreamError{
						StatusCode: http.StatusOK,
						Message:    fmt.Sprintf("upstream response for %s exceeded %d-byte cap", label, maxBodyBytes),
					}
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if isDecompressionError(readErr) {
					return nil, &UpstreamError{Message: fmt.Sprintf("decompression error reading %s response: %s", label, RedactSensitive(readErr.Error()))}
				}
				if attempt == 0 && isTransientNetworkError(readErr) {
					if serr := c.sleepFunc(ctx, c.retryDelay); serr != nil {
						return nil, serr
					}
					continue
				}
				return nil, &UpstreamError{Message: fmt.Sprintf("error reading %s response: %s", label, RedactSensitive(readErr.Error()))}
			}
			return &httpResult{Body: data, FinalPath: finalPath, StatusCode: resp.StatusCode}, nil
		}

		switch resp.StatusCode {
		case http.StatusForbidden, http.StatusTooManyRequests:
			ra := RedactSensitive(strings.Join(resp.Header.Values("Retry-After"), ", "))
			return nil, &UpstreamError{
				StatusCode: resp.StatusCode,
				RetryAfter: ra,
				Blocked:    true,
				Message:    fmt.Sprintf("upstream rejected %s request with HTTP %d", label, resp.StatusCode),
			}
		case http.StatusNotFound:
			return nil, &UpstreamError{
				StatusCode:   http.StatusNotFound,
				Message:      fmt.Sprintf("upstream endpoint not found for %s (HTTP 404)", label),
				notFoundPath: finalPath,
			}
		case http.StatusServiceUnavailable:
			delay, canRetry, ra := parseRetryAfterStrictly(resp.Header.Values("Retry-After"), c.nowFunc(), c.retryDelay)
			if attempt == 0 && canRetry {
				if serr := c.sleepFunc(ctx, delay); serr != nil {
					return nil, serr
				}
				continue
			}
			return nil, &UpstreamError{
				StatusCode: http.StatusServiceUnavailable,
				RetryAfter: ra,
				Message:    fmt.Sprintf("upstream temporarily unavailable for %s (HTTP 503)", label),
			}
		default:
			return nil, &UpstreamError{
				StatusCode: resp.StatusCode,
				Message:    fmt.Sprintf("upstream returned HTTP %d for %s", resp.StatusCode, label),
			}
		}
	}
	return nil, &UpstreamError{Message: fmt.Sprintf("request for %s exhausted retries", label)}
}

// decodeStrictJSON validates the response bytes with a single-pass streaming validator
// (duplicate keys, unpaired surrogates, depth/token/key caps) and decodes into dst.
func decodeStrictJSON(raw []byte, dst any) error {
	if isMixedEncoding(raw) {
		return errors.New("response text is neither valid UTF-8 nor ISO-8859-1")
	}
	data := []byte(DecodeResponseText(raw))
	if err := jsonstrict.Validate(data, jsonstrict.UpstreamLimits()); err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

// Count returns the total number of clinical trials registered in REec.
func (c *Client) Count(ctx context.Context) (*CountResult, error) {
	ctx, cancel := withDefaultTimeout(ctx, defaultHTTPTimeout)
	defer cancel()

	res, err := c.request(ctx, c.httpClient, http.MethodPost, "/reec/buscador/count", nil, "", "", "count")
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(res.Body))
	if trimmed == "" {
		return nil, &UpstreamError{Message: "upstream count response was empty"}
	}
	n, err := jsonstrict.ParseExactInt64([]byte(trimmed))
	if err != nil || n < 0 {
		return nil, &UpstreamError{Message: "upstream count response was not a non-negative integer"}
	}
	return &CountResult{
		Count:            n,
		Source:           DefaultSource(),
		RetrievedAt:      c.nowRFC3339(),
		LoopbackOverride: c.loopbackOnly,
	}, nil
}
