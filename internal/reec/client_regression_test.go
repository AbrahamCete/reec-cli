package reec

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func newHTTPServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func searchBody(t *testing.T, body string) (*SearchResult, error) {
	t.Helper()
	srv := newHTTPServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) })
	return NewClient(WithBaseURL(srv.URL), WithRetryDelay(0)).Search(context.Background(), "melanoma", 10, 0)
}

func TestSearchSchemaDriftIsRejected(t *testing.T) {
	const row = `"euct":"2014-000001-01","id":1,"rank":1,"title":"A"`
	for name, body := range map[string]string{
		"null row":              `{"total_results":1,"trials":[null]}`,
		"empty row":             `{"total_results":1,"trials":[{}]}`,
		"non-object row":        `{"total_results":1,"trials":[1]}`,
		"renamed euct":          `{"total_results":1,"trials":[{"code":"2014-000001-01","id":1,"rank":1,"title":"A"}]}`,
		"euct in another case":  `{"total_results":1,"trials":[{"EUCT":"2014-000001-01","id":1,"rank":1,"title":"A"}]}`,
		"empty euct":            `{"total_results":1,"trials":[{"euct":"","id":1,"rank":1,"title":"A"}]}`,
		"missing id":            `{"total_results":1,"trials":[{"euct":"2014-000001-01","rank":1,"title":"A"}]}`,
		"null id":               `{"total_results":1,"trials":[{"euct":"2014-000001-01","id":null,"rank":1,"title":"A"}]}`,
		"missing rank":          `{"total_results":1,"trials":[{"euct":"2014-000001-01","id":1,"title":"A"}]}`,
		"missing title":         `{"total_results":1,"trials":[{"euct":"2014-000001-01","id":1,"rank":1}]}`,
		"wrong optional type":   `{"total_results":1,"trials":[{` + row + `,"indication":5}]}`,
		"trials missing, zero":  `{"total_results":0}`,
		"trials missing":        `{"total_results":1380}`,
		"trials null":           `{"total_results":1380,"trials":null}`,
		"trials object":         `{"total_results":1,"trials":{}}`,
		"root null":             `null`,
		"case-variant row keys": `{"total_results":1,"trials":[{` + row + `,"EUCT":"9999-999999-99"}]}`,
		"case-variant root key": `{"total_results":5,"TOTAL_RESULTS":0,"trials":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			res, err := searchBody(t, body)
			if err == nil {
				t.Fatalf("accepted %s as %+v", body, res)
			}
			requireUpstreamError(t, err)
		})
	}
	t.Run("live rows with an empty title are kept", func(t *testing.T) {
		res, err := searchBody(t, `{"total_results":1,"trials":[{"euct":"2014-000001-01","id":1,"rank":1,"title":""}]}`)
		if err != nil || len(res.Trials) != 1 {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})
}

func TestSearchHasMoreHonoursUpstreamTotal(t *testing.T) {
	res, err := searchBody(t, `{"total_results":100,"trials":[{"euct":"2014-000001-01","id":1,"rank":1,"title":"A"}]}`)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if !res.HasMore || len(res.Warnings) != 1 {
		t.Fatalf("has_more=%v warnings=%q, want true with one warning", res.HasMore, res.Warnings)
	}
}

func TestResponseEncodingProblemsAreVisible(t *testing.T) {
	t.Run("pure Latin-1 is decoded with a warning", func(t *testing.T) {
		res, err := searchBody(t, "{\"total_results\":1,\"trials\":[{\"euct\":\"2014-000001-01\",\"id\":1,\"rank\":1,\"title\":\"C\xe1ncer\"}]}")
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		if res.Trials[0].Title != "Cáncer" || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "ISO-8859-1") {
			t.Fatalf("title=%q warnings=%q", res.Trials[0].Title, res.Warnings)
		}
	})
	t.Run("corrupt UTF-8 is rejected instead of double-encoded", func(t *testing.T) {
		_, err := searchBody(t, "{\"total_results\":1,\"trials\":[{\"euct\":\"2014-000001-01\",\"id\":1,\"rank\":1,\"title\":\"Cáncer \xff\"}]}")
		requireUpstreamError(t, err)
	})
	t.Run("study sections warn too", func(t *testing.T) {
		res, err := fetchStudy(t, func(f map[string][]byte) {
			f[epSponsor] = []byte("[28244,\"Fundaci\xf3n\",null,null,null,null,null,null,null,null,null,null]")
		})
		if err != nil {
			t.Fatalf("GetStudy: %v", err)
		}
		if res.Sponsor.Name != "Fundación" || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "ISO-8859-1") {
			t.Fatalf("sponsor=%q warnings=%q", res.Sponsor.Name, res.Warnings)
		}
	})
}

func TestRedactSensitiveResistsSplittingAndJoining(t *testing.T) {
	const secret = "S3CR3T"
	for _, in := range []string{
		"x\nJSESSIONID=" + secret,
		"bearer\t" + secret,
		"x\nhttps://u:" + secret + "@h/",
		"x\u202eJSESSIONID=" + secret,
		"JSESS\u200bIONID=" + secret,
		"JSESS\ufeffIONID=" + secret,
		"pass\u2060word=" + secret,
		"x\nauthorization: " + secret,
		"x\x00cookie: a=" + secret,
		"x\npassword=" + secret,
		// Forms produced by %q in standard library errors.
		`malformed HTTP response "\tJSESSIONID=` + secret + `"`,
		`malformed HTTP response "bearer\t` + secret + `"`,
		`malformed HTTP response "JSESS\u200bIONID=` + secret + `"`,
		`{"JSESSIONID":"` + secret + `"}`,
	} {
		if got := RedactSensitive(in); strings.Contains(got, secret) {
			t.Errorf("RedactSensitive(%q) leaked: %q", in, got)
		}
	}
	if got := RedactSensitive("study sites\nrow 3"); got != "study sites row 3" {
		t.Errorf("words were joined: %q", got)
	}
}

func TestMalformedStatusLineDoesNotLeakSession(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 4096)
			_, _ = conn.Read(buf)
			_, _ = io.WriteString(conn, "\tJSESSIONID=SECRET\r\n\r\n")
			_ = conn.Close()
		}
	}()
	_, err = NewClient(WithBaseURL("http://"+ln.Addr().String()), WithRetryDelay(0)).Count(context.Background())
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err = %v", err)
	}
}

func TestEndpoint404IsNotAMissingRecord(t *testing.T) {
	srv := newHTTPServer(t, http.NotFound)
	c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
	_, countErr := c.Count(context.Background())
	_, searchErr := c.Search(context.Background(), "melanoma", 1, 0)
	_, filtersErr := c.Filters(context.Background())
	for name, err := range map[string]error{"count": countErr, "search": searchErr, "filters": filtersErr} {
		var ue *UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != http.StatusNotFound {
			t.Errorf("%s: err = %T %v, want UpstreamError 404", name, err, err)
		}
	}
}

func TestFatalTLSAlertIsNotRetried(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var conns atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			// Consume the whole ClientHello record so closing does not reset the connection.
			hdr := make([]byte, 5)
			if _, err := io.ReadFull(conn, hdr); err == nil {
				_, _ = io.CopyN(io.Discard, conn, int64(hdr[3])<<8|int64(hdr[4]))
			}
			_, _ = conn.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28}) // fatal handshake_failure
			_ = conn.Close()
		}
	}()
	_, err = NewClient(WithBaseURL("https://"+ln.Addr().String()), WithRetryDelay(0)).Count(context.Background())
	requireUpstreamError(t, err)
	if !strings.Contains(err.Error(), "handshake failure") {
		t.Fatalf("test did not exercise a TLS alert: %v", err)
	}
	if n := conns.Load(); n != 1 {
		t.Fatalf("connections = %d, want 1 (no retry)", n)
	}
}

func TestSearchQueryCorrectionIsOptInAndVisible(t *testing.T) {
	const trials = `"total_results":1,"trials":[{"euct":"2014-000001-01","id":1,"rank":1,"title":"A"}]`
	const original = "cáncer de mama"
	for _, tc := range []struct {
		name          string
		correct       bool
		body          string
		wantParam     string
		wantCorrected bool
		wantExecuted  string
		wantRepair    bool
		wantWarnings  int
	}{
		{"off by default", false, `{"query":"cáncer de mama",` + trials + `}`, "false", false, original, false, 0},
		{"translated", true, `{"query":"breast cancer","query_repair":{"original":"cáncer de mama","repaired":"cáncer de mama"},` + trials + `}`, "true", true, "breast cancer", true, 0},
		{"enabled but unchanged", true, `{"query":"cáncer de mama",` + trials + `}`, "true", false, original, false, 0},
		{"enabled without upstream echo", true, `{` + trials + `}`, "true", false, "", false, 1},
		{"unrequested rewrite is flagged", false, `{"query":"breast cancer",` + trials + `}`, "false", true, "breast cancer", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var param string
			srv := newHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
				param = r.URL.Query().Get("correct_query")
				_, _ = io.WriteString(w, tc.body)
			})
			res, err := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0)).SearchWithOptions(context.Background(), original, SearchOptions{Limit: 10, CorrectQuery: tc.correct})
			if err != nil {
				t.Fatalf("SearchWithOptions: %v", err)
			}
			if param != tc.wantParam || res.CorrectQuery != tc.correct {
				t.Errorf("correct_query sent=%s reported=%v", param, res.CorrectQuery)
			}
			if res.Query != original || res.QueryCorrected != tc.wantCorrected || res.ExecutedQuery != tc.wantExecuted {
				t.Errorf("query=%q corrected=%v executed=%q", res.Query, res.QueryCorrected, res.ExecutedQuery)
			}
			if (res.QueryRepair != nil) != tc.wantRepair || len(res.Warnings) != tc.wantWarnings {
				t.Errorf("repair=%v warnings=%q", res.QueryRepair, res.Warnings)
			}
		})
	}
}
