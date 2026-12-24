package reec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func searchTestServer(t *testing.T, body func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *atomic.Int32, *string) {
	t.Helper()
	var hits atomic.Int32
	var lastQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastQuery = r.URL.RawQuery
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/reec/arise/search" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.URL.Query().Get("correct_query") != "false" {
			t.Errorf("correct_query = %q, want false", r.URL.Query().Get("correct_query"))
		}
		body(w, r)
	}))
	return srv, &hits, &lastQuery
}

func TestSearchPaginationAndEncoding(t *testing.T) {
	payload := `{"processing_time_seconds":0.5,"query":"melanoma","total_results":5,"trials":[` +
		`{"euct":"2014-000001-01","id":1,"title":"A","indication":"I1","relevance":"alta","rank":1,"deprioritized":false,"inclusion_exclusion_criteria":false,"show_tangential_before":false,"url":"https://reec.aemps.es/reec/estudio/2014-000001-01"},` +
		`{"euct":"2014-000002-02","id":2,"title":"B","indication":"I2","relevance":"alta","rank":2},` +
		`{"euct":"2014-000003-03","id":3,"title":"C","indication":"I3","relevance":"media","rank":3},` +
		`{"euct":"2014-000004-04","id":4,"title":"D","indication":"I4","relevance":"media","rank":4},` +
		`{"euct":"2014-000005-05","id":5,"title":"E","indication":"I5","relevance":"baja","rank":5}]}`

	t.Run("local pagination reports exact totals", func(t *testing.T) {
		srv, hits, lastQuery := searchTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain;charset=ISO-8859-1")
			_, _ = io.WriteString(w, payload)
		})
		defer srv.Close()
		client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow))

		res, err := client.Search(context.Background(), "melanoma", 2, 1)
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		if res.TotalResults != 5 || res.Returned != 2 || res.Offset != 1 || res.Limit != 2 || !res.HasMore {
			t.Fatalf("unexpected pagination: %+v", res)
		}
		if len(res.Trials) != 2 || res.Trials[0].EUCT != "2014-000002-02" || res.Trials[1].EUCT != "2014-000003-03" {
			t.Fatalf("unexpected page trials: %+v", res.Trials)
		}
		if res.Trials[0].ID != 2 || res.Trials[0].Rank != 2 {
			t.Fatalf("unexpected trial fields: %+v", res.Trials[0])
		}
		if res.ProcessingTimeSeconds == nil || *res.ProcessingTimeSeconds != 0.5 {
			t.Fatalf("processing_time_seconds = %v", res.ProcessingTimeSeconds)
		}
		if hits.Load() != 1 || *lastQuery != "q=melanoma&correct_query=false" {
			t.Fatalf("hits=%d query=%q", hits.Load(), *lastQuery)
		}
		if !strings.Contains(res.Source.LegalNotice, "aemps.gob.es") {
			t.Fatalf("missing legal notice in source: %+v", res.Source)
		}

		last, err := client.Search(context.Background(), "melanoma", 2, 4)
		if err != nil {
			t.Fatalf("last page: %v", err)
		}
		if last.Returned != 1 || last.HasMore || last.Trials[0].EUCT != "2014-000005-05" {
			t.Fatalf("unexpected last page: %+v", last)
		}

		beyond, err := client.Search(context.Background(), "melanoma", 2, 100)
		if err != nil {
			t.Fatalf("beyond page: %v", err)
		}
		if beyond.Returned != 0 || beyond.HasMore || len(beyond.Trials) != 0 {
			t.Fatalf("unexpected beyond page: %+v", beyond)
		}
	})

	t.Run("latin1 bytes decoded to UTF-8", func(t *testing.T) {
		body := []byte(`{"processing_time_seconds":0.2,"query":"c` + "\xe1" + `ncer","total_results":1,"trials":[{"euct":"2014-000001-01","id":1,"title":"C` + "\xe1" + `ncer","rank":1}]}`)
		srv, _, _ := searchTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(body)
		})
		defer srv.Close()
		client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := client.Search(context.Background(), "cáncer", 10, 0)
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		if len(res.Trials) != 1 || res.Trials[0].Title != "Cáncer" {
			t.Fatalf("Latin-1 title not decoded: %+v", res.Trials)
		}
	})

	t.Run("utf8 bytes preserved and query escaped", func(t *testing.T) {
		srv, _, lastQuery := searchTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"query":"cáncer de mama","total_results":1,"trials":[{"euct":"2014-000001-01","id":1,"title":"Cáncer de mama","rank":1}]}`)
		})
		defer srv.Close()
		client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := client.Search(context.Background(), "cáncer de mama", 10, 0)
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		if res.Trials[0].Title != "Cáncer de mama" {
			t.Fatalf("UTF-8 title = %q", res.Trials[0].Title)
		}
		if !strings.Contains(*lastQuery, "q=c%C3%A1ncer+de+mama") && !strings.Contains(*lastQuery, "q=c%C3%A1ncer%20de%20mama") {
			t.Fatalf("query was not properly escaped: %q", *lastQuery)
		}
	})

	t.Run("total mismatch adds warning", func(t *testing.T) {
		srv, _, _ := searchTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"query":"melanoma","total_results":5,"trials":[{"euct":"2014-000001-01","id":1,"title":"A","rank":1}]}`)
		})
		defer srv.Close()
		client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := client.Search(context.Background(), "melanoma", 10, 0)
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		if len(res.Warnings) == 0 {
			t.Fatal("expected warning for total_results mismatch")
		}
	})
}

func TestSearchValidationErrorsPreIO(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"total_results":0,"trials":[]}`)
	}))
	defer srv.Close()
	client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

	cases := []struct {
		name   string
		query  string
		limit  int
		offset int
	}{
		{name: "empty query", query: " "},
		{name: "bidi query", query: "melanoma\u202e"},
		{name: "folding only", query: "---"},
		{name: "limit zero", query: "melanoma", limit: 0},
		{name: "limit too large", query: "melanoma", limit: MaxLimit + 1},
		{name: "negative offset", query: "melanoma", limit: 10, offset: -1},
		{name: "offset too large", query: "melanoma", limit: 10, offset: MaxOffset + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := client.Search(context.Background(), tc.query, tc.limit, tc.offset)
			if err == nil {
				t.Fatal("expected validation error")
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("expected ValidationError, got %T: %v", err, err)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("validation errors must not touch upstream, hits=%d", hits.Load())
	}
}

func TestSearchStrictJSONRejections(t *testing.T) {
	deep := `{"total_results":1,"trials":[],"extra":` + strings.Repeat(`{"a":`, 65) + `1` + strings.Repeat(`}`, 65) + `}`
	cases := []struct {
		name string
		body string
	}{
		{name: "empty", body: ""},
		{name: "garbage", body: "not json"},
		{name: "duplicate key", body: `{"total_results":1,"total_results":2,"trials":[]}`},
		{name: "duplicate nested key", body: `{"total_results":1,"trials":[{"euct":"a","euct":"b"}]}`},
		{name: "unpaired surrogate", body: `{"total_results":1,"trials":[{"euct":"a","title":"\uD800"}]}`},
		{name: "depth exceeded", body: deep},
		{name: "missing total", body: `{"trials":[]}`},
		{name: "negative total", body: `{"total_results":-1,"trials":[]}`},
		{name: "wrong total type", body: `{"total_results":"5","trials":[]}`},
		{name: "negative processing time", body: `{"processing_time_seconds":-1,"total_results":0,"trials":[]}`},
		{name: "negative trial rank", body: `{"total_results":1,"trials":[{"euct":"a","id":1,"rank":-1}]}`},
		{name: "trailing tokens", body: `{"total_results":0,"trials":[]} {}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := searchTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			})
			defer srv.Close()
			client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := client.Search(context.Background(), "melanoma", 10, 0)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var ue *UpstreamError
			if !errors.As(err, &ue) {
				t.Fatalf("expected UpstreamError, got %T: %v (%v)", err, err, fmt.Sprint(tc.body))
			}
		})
	}
}

func TestSearchBlockedAndServiceUnavailableStatuses(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout} {
		t.Run(fmt.Sprintf("status %d", status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()
			client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := client.Search(context.Background(), "melanoma", 10, 0)
			if err == nil || hits.Load() != 1 {
				t.Fatalf("status=%d err=%v hits=%d", status, err, hits.Load())
			}
			var ue *UpstreamError
			if !errors.As(err, &ue) || ue.StatusCode != status {
				t.Fatalf("expected UpstreamError status %d, got %T: %v", status, err, err)
			}
		})
	}
}
