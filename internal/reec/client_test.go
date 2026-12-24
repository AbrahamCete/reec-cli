package reec

import (
	"compress/gzip"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateLoopbackBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "localhost http", in: "http://localhost:8080", want: "http://localhost:8080"},
		{name: "mixed case LOCALHOST", in: "HTTP://LOCALHOST:8080/", want: "http://localhost:8080"},
		{name: "ipv4 loopback", in: "http://127.0.0.1:9000", want: "http://127.0.0.1:9000"},
		{name: "ipv6 loopback", in: "http://[::1]:9000", want: "http://[::1]:9000"},
		{name: "https localhost", in: "https://localhost", want: "https://localhost"},
		{name: "blank", in: "   ", wantErr: true},
		{name: "non loopback host", in: "https://reec.aemps.es", wantErr: true},
		{name: "localhost subdomain", in: "http://foo.localhost", wantErr: true},
		{name: "userinfo", in: "http://user:pass@localhost:8080", wantErr: true},
		{name: "path", in: "http://localhost:8080/reec", wantErr: true},
		{name: "query", in: "http://localhost:8080?x=1", wantErr: true},
		{name: "fragment", in: "http://localhost:8080#frag", wantErr: true},
		{name: "bad scheme ftp", in: "ftp://localhost", wantErr: true},
		{name: "empty port", in: "http://localhost:", wantErr: true},
		{name: "port out of range", in: "http://localhost:70000", wantErr: true},
		{name: "port zero", in: "http://localhost:0", wantErr: true},
		{name: "ipv6 zone", in: "http://[::1%25lo]:80", wantErr: true},
		{name: "control chars", in: "http://localhost/\x07", wantErr: true},
		{name: "other ip", in: "http://10.0.0.1:80", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateLoopbackBaseURL(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tt.in, got)
				}
				var ve *ValidationError
				if !errors.As(err, &ve) {
					t.Fatalf("expected ValidationError, got %T: %v", err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("canonical %q = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestValidateEUCTQueryLimitOffsetAndIntegers(t *testing.T) {
	euctCases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "four groups", in: "2023-508832-68-00", want: "2023-508832-68-00"},
		{name: "three groups", in: "2014-002433-59", want: "2014-002433-59"},
		{name: "trimmed", in: " 2023-508832-68-00 ", want: "2023-508832-68-00"},
		{name: "empty", in: "", wantErr: true},
		{name: "letters", in: "abc", wantErr: true},
		{name: "wrong group length", in: "2023-12345-68-00", wantErr: true},
		{name: "five groups", in: "2023-508832-68-00-01", wantErr: true},
		{name: "traversal", in: "2023-508832-68-00/../x", wantErr: true},
		{name: "control", in: "2023-508832-68-00\u202e", wantErr: true},
	}
	for _, tt := range euctCases {
		t.Run("euct/"+tt.name, func(t *testing.T) {
			got, err := ValidateEUCT(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("ValidateEUCT(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
		})
	}

	queryCases := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{name: "valid", in: " melanoma "},
		{name: "accented", in: "cáncer de mama"},
		{name: "empty", in: "", wantErr: true},
		{name: "only punctuation", in: "---", wantErr: true},
		{name: "bidi", in: "melanoma\u202e", wantErr: true},
		{name: "control", in: "melanoma\x00", wantErr: true},
		{name: "too long", in: strings.Repeat("a", MaxFilterLen+1), wantErr: true},
	}
	for _, tt := range queryCases {
		t.Run("query/"+tt.name, func(t *testing.T) {
			_, err := ValidateQuery(tt.in)
			if tt.wantErr && err == nil {
				t.Fatal("expected validation error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}

	if err := ValidateLimitOffset(1, 0); err != nil {
		t.Fatalf("valid limit/offset: %v", err)
	}
	for _, pair := range [][2]int{{0, 0}, {201, 0}, {1, -1}, {1, MaxOffset + 1}} {
		if err := ValidateLimitOffset(pair[0], pair[1]); err == nil {
			t.Fatalf("expected error for limit=%d offset=%d", pair[0], pair[1])
		}
	}

	if v, err := ParseStrictBase10Int("0123"); err != nil || v != 123 {
		t.Fatalf("ParseStrictBase10Int(0123) = %d, %v", v, err)
	}
	for _, bad := range []string{"", "-1", "+1", "1.5", "0x10", " 1"} {
		if _, err := ParseStrictBase10Int(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestRedactSensitive(t *testing.T) {
	tests := []struct {
		name        string
		in          string
		mustNotHave []string
		mustHave    []string
	}{
		{
			name:        "jsessionid header",
			in:          "Set-Cookie: JSESSIONID=abc123Secret; Path=/; HttpOnly",
			mustNotHave: []string{"abc123Secret"},
			mustHave:    []string{"Set-Cookie=[redacted]"},
		},
		{
			name:        "cookie header",
			in:          "Cookie: JSESSIONID=topsecret; other=value",
			mustNotHave: []string{"topsecret"},
			mustHave:    []string{"Cookie=[redacted]"},
		},
		{
			name:        "bare jsessionid",
			in:          "error with JSESSIONID=xyz987 in text",
			mustNotHave: []string{"xyz987"},
			mustHave:    []string{"JSESSIONID=[redacted]"},
		},
		{
			name:        "url and bearer and bidi split",
			in:          "GET https://reec.aemps.es/reec/estudio/2023-508832-68-00 failed Bearer \u202etoken123",
			mustNotHave: []string{"reec.aemps.es", "token123"},
			mustHave:    []string{"[redacted-url]", "Bearer=[redacted]"},
		},
		{
			name:        "authorization header",
			in:          "Authorization: Bearer abcdef",
			mustNotHave: []string{"abcdef"},
			mustHave:    []string{"Authorization=[redacted]"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := RedactSensitive(tt.in)
			for _, bad := range tt.mustNotHave {
				if strings.Contains(got, bad) {
					t.Fatalf("redacted output %q still contains %q", got, bad)
				}
			}
			for _, want := range tt.mustHave {
				if !strings.Contains(got, want) {
					t.Fatalf("redacted output %q missing %q", got, want)
				}
			}
		})
	}
}

func TestDecodeResponseTextAndISO88591(t *testing.T) {
	if got := DecodeISO88591([]byte{'C', 0xe1, 'n', 'c', 'e', 'r'}); got != "Cáncer" {
		t.Fatalf("DecodeISO88591 = %q", got)
	}
	valid := []byte(`{"title":"Cáncer"}`)
	if got := DecodeResponseText(valid); got != string(valid) {
		t.Fatalf("valid UTF-8 decoded unexpectedly: %q", got)
	}
	latin1 := []byte("C\xe1ncer")
	if got := DecodeResponseText(latin1); got != "Cáncer" {
		t.Fatalf("Latin-1 fallback = %q", got)
	}
}

func TestParseRetryAfterStrictly(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	fallback := 500 * time.Millisecond

	cases := []struct {
		name       string
		headers    []string
		wantDelay  time.Duration
		wantRetry  bool
		wantHeader string
	}{
		{name: "absent", headers: nil, wantDelay: fallback, wantRetry: true},
		{name: "zero", headers: []string{"0"}, wantDelay: 0, wantRetry: true, wantHeader: "0"},
		{name: "five", headers: []string{"5"}, wantDelay: 5 * time.Second, wantRetry: true, wantHeader: "5"},
		{name: "more than five", headers: []string{"6"}, wantRetry: false, wantHeader: "6"},
		{name: "overflowing int64 before duration conversion", headers: []string{"999999999999999999999999"}, wantRetry: false},
		{name: "max int64 seconds", headers: []string{"9223372036854775807"}, wantRetry: false},
		{name: "blank", headers: []string{"   "}, wantRetry: false},
		{name: "control", headers: []string{"1\u202e"}, wantRetry: false},
		{name: "negative", headers: []string{"-1"}, wantRetry: false},
		{name: "garbage", headers: []string{"soon"}, wantRetry: false},
		{name: "conflicting duplicates", headers: []string{"1", "2"}, wantRetry: false},
		{name: "http date future within bound", headers: []string{now.Add(3 * time.Second).Format(http.TimeFormat)}, wantDelay: 3 * time.Second, wantRetry: true},
		{name: "http date future beyond bound", headers: []string{now.Add(10 * time.Second).Format(http.TimeFormat)}, wantRetry: false},
		{name: "http date past", headers: []string{now.Add(-10 * time.Second).Format(http.TimeFormat)}, wantDelay: 0, wantRetry: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			delay, retry, header := parseRetryAfterStrictly(tt.headers, now, fallback)
			if retry != tt.wantRetry {
				t.Fatalf("retry = %v, want %v (header=%q)", retry, tt.wantRetry, header)
			}
			if retry && delay != tt.wantDelay {
				t.Fatalf("delay = %v, want %v", delay, tt.wantDelay)
			}
			if tt.wantHeader != "" && header != tt.wantHeader {
				t.Fatalf("header = %q, want %q", header, tt.wantHeader)
			}
			if strings.Contains(header, "JSESSIONID=") && !strings.Contains(header, "[redacted]") {
				t.Fatalf("header leaked cookie: %q", header)
			}
		})
	}
}

func fixedNow() time.Time {
	return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
}

func TestCountSuccessAndErrorStatusRules(t *testing.T) {
	t.Run("success with attribution metadata", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/reec/buscador/count" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			if ua := r.Header.Get("User-Agent"); ua != userAgent {
				t.Errorf("unexpected User-Agent %q", ua)
			}
			_, _ = io.WriteString(w, "12202\n")
		}))
		defer srv.Close()
		client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow))
		res, err := client.Count(context.Background())
		if err != nil {
			t.Fatalf("Count: %v", err)
		}
		if res.Count != 12202 {
			t.Fatalf("count = %d", res.Count)
		}
		if res.RetrievedAt != "2026-12-24T12:00:00Z" {
			t.Fatalf("retrieved_at = %q", res.RetrievedAt)
		}
		if !res.LoopbackOverride {
			t.Fatal("expected loopback_override true")
		}
		if res.Source.LegalNotice != LegalNoticeURL || res.Source.URL != RegistryURL || res.Source.Attribution == "" {
			t.Fatalf("unexpected source: %+v", res.Source)
		}
	})

	statusCases := []struct {
		name        string
		status      int
		headers     map[string][]string
		wantBlocked bool
		wantNF      bool
	}{
		{name: "403 no retry", status: http.StatusForbidden, wantBlocked: true},
		{name: "429 no retry", status: http.StatusTooManyRequests, wantBlocked: true},
		{name: "404 not found no retry", status: http.StatusNotFound, wantNF: true},
		{name: "500 no retry", status: http.StatusInternalServerError},
		{name: "502 no retry", status: http.StatusBadGateway},
		{name: "504 no retry", status: http.StatusGatewayTimeout},
	}
	for _, tc := range statusCases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "error body")
			}))
			defer srv.Close()
			client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := client.Count(context.Background())
			if err == nil {
				t.Fatal("expected error")
			}
			if hits.Load() != 1 {
				t.Fatalf("expected exactly 1 upstream hit (no retry), got %d", hits.Load())
			}
			var ue *UpstreamError
			var nf *NotFoundError
			if tc.wantNF {
				if !errors.As(err, &nf) {
					t.Fatalf("expected NotFoundError, got %T: %v", err, err)
				}
				return
			}
			if !errors.As(err, &ue) {
				t.Fatalf("expected UpstreamError, got %T: %v", err, err)
			}
			if ue.Blocked != tc.wantBlocked {
				t.Fatalf("blocked = %v, want %v", ue.Blocked, tc.wantBlocked)
			}
			if ue.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", ue.StatusCode, tc.status)
			}
		})
	}

	t.Run("503 retries once honoring bounded Retry-After", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, "7")
		}))
		defer srv.Close()
		var slept []time.Duration
		client := NewClient(
			WithBaseURL(srv.URL),
			WithNowFunc(fixedNow),
			WithSleepFunc(func(ctx context.Context, d time.Duration) error {
				slept = append(slept, d)
				return nil
			}),
		)
		res, err := client.Count(context.Background())
		if err != nil || res.Count != 7 {
			t.Fatalf("Count = %v, %v", res, err)
		}
		if hits.Load() != 2 {
			t.Fatalf("hits = %d, want 2", hits.Load())
		}
		if len(slept) != 1 || slept[0] != 2*time.Second {
			t.Fatalf("slept = %v, want [2s]", slept)
		}
	})

	t.Run("503 fails closed on blank/conflicting/overflow/over-limit Retry-After", func(t *testing.T) {
		cases := []struct {
			name    string
			headers []string
		}{
			{name: "blank", headers: []string{""}},
			{name: "negative", headers: []string{"-2"}},
			{name: "over limit", headers: []string{"6"}},
			{name: "overflow", headers: []string{"9999999999999999999999999"}},
			{name: "conflicting", headers: []string{"1", "2"}},
			{name: "garbage", headers: []string{"soon"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					for _, h := range tc.headers {
						w.Header().Add("Retry-After", h)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				defer srv.Close()
				client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow))
				_, err := client.Count(context.Background())
				if err == nil {
					t.Fatal("expected 503 error")
				}
				if hits.Load() != 1 {
					t.Fatalf("expected fail-closed single hit, got %d", hits.Load())
				}
				var ue *UpstreamError
				if !errors.As(err, &ue) || ue.StatusCode != http.StatusServiceUnavailable {
					t.Fatalf("expected UpstreamError 503, got %T: %v", err, err)
				}
			})
		}
	})
}

type funcTransport struct {
	fn func(*http.Request) (*http.Response, error)
}

func (f funcTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f.fn(r)
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestCountNetworkTLSDecompressionBodyCapAndCancellation(t *testing.T) {
	t.Run("transient network error retried once", func(t *testing.T) {
		var hits atomic.Int32
		rt := funcTransport{fn: func(r *http.Request) (*http.Response, error) {
			if hits.Add(1) == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("12202")),
				Request:    r,
			}, nil
		}}
		client := NewClient(WithHTTPClient(&http.Client{Transport: rt}), WithRetryDelay(0))
		res, err := client.Count(context.Background())
		if err != nil || res.Count != 12202 {
			t.Fatalf("Count = %v, %v", res, err)
		}
		if hits.Load() != 2 {
			t.Fatalf("hits = %d, want 2", hits.Load())
		}
	})

	t.Run("persistent network error reports upstream error", func(t *testing.T) {
		var hits atomic.Int32
		rt := funcTransport{fn: func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("boom")}
		}}
		client := NewClient(WithHTTPClient(&http.Client{Transport: rt}), WithRetryDelay(0))
		_, err := client.Count(context.Background())
		if err == nil {
			t.Fatal("expected error")
		}
		if hits.Load() != 2 {
			t.Fatalf("hits = %d, want 2 (one retry)", hits.Load())
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) {
			t.Fatalf("expected UpstreamError, got %T", err)
		}
	})

	t.Run("permanent TLS error not retried", func(t *testing.T) {
		var hits atomic.Int32
		rt := funcTransport{fn: func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return nil, x509.UnknownAuthorityError{}
		}}
		client := NewClient(WithHTTPClient(&http.Client{Transport: rt}), WithRetryDelay(0))
		_, err := client.Count(context.Background())
		if err == nil || hits.Load() != 1 {
			t.Fatalf("expected TLS error with 1 hit, got err=%v hits=%d", err, hits.Load())
		}
		if !strings.Contains(err.Error(), "TLS verification failed") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("decompression error not retried", func(t *testing.T) {
		var hits atomic.Int32
		rt := funcTransport{fn: func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(errReader{err: gzip.ErrHeader}),
				Request:    r,
			}, nil
		}}
		client := NewClient(WithHTTPClient(&http.Client{Transport: rt}), WithRetryDelay(0))
		_, err := client.Count(context.Background())
		if err == nil || hits.Load() != 1 {
			t.Fatalf("expected decompression error with 1 hit, got err=%v hits=%d", err, hits.Load())
		}
		if !strings.Contains(err.Error(), "decompression") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("body cap helper and 16 MiB upstream cap", func(t *testing.T) {
		if _, err := readBoundedBody(strings.NewReader("0123456789"), 5); !errors.Is(err, errBodyTooLarge) {
			t.Fatalf("expected errBodyTooLarge, got %v", err)
		}
		if body, err := readBoundedBody(strings.NewReader("12345"), 5); err != nil || string(body) != "12345" {
			t.Fatalf("exact limit body = %q, %v", body, err)
		}

		var hits atomic.Int32
		rt := funcTransport{fn: func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(io.LimitReader(zeroReader{}, maxBodyBytes+10)),
				Request:    r,
			}, nil
		}}
		client := NewClient(WithHTTPClient(&http.Client{Transport: rt}), WithRetryDelay(0))
		_, err := client.Count(context.Background())
		if err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("expected body cap error, got %v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("hits = %d, want 1", hits.Load())
		}
	})

	t.Run("canceled context does not issue request", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.WriteString(w, "1")
		}))
		defer srv.Close()
		client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := client.Count(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 hits, got %d", hits.Load())
		}
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = '0'
	}
	return len(p), nil
}

func TestCountRejectsInvalidBodies(t *testing.T) {
	for _, body := range []string{"", "abc", "1.5", "{}", "-1", "1 2"} {
		t.Run(fmt.Sprintf("body=%q", body), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			if _, err := client.Count(context.Background()); err == nil {
				t.Fatalf("expected error for count body %q", body)
			}
		})
	}
}
