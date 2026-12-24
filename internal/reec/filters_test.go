package reec

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestFiltersFetchAllCatalogs(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]int{}
	hospForm := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		mu.Lock()
		seen[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/reec/buscador/getCCAA":
			_, _ = io.WriteString(w, `[[1,"ANDALUCIA"],[9,"CATALUÑA"]]`)
		case "/reec/buscador/getAreasTerapeuticas":
			_, _ = io.WriteString(w, `[["999999000474","ATENCION A LA SALUD [N] - ADMINISTRACION [N04]"]]`)
		case "/reec/buscador/getCodigosATC":
			_, _ = io.WriteString(w, `[["A01AA01","FLUORURO DE SODIO"]]`)
		case "/reec/buscador/getHospitales":
			_ = r.ParseForm()
			mu.Lock()
			hospForm = r.PostForm.Encode()
			mu.Unlock()
			if r.PostForm.Get("ccaa") != "0" || r.PostForm.Get("prov") != "0" || r.PostForm.Get("muni") != "0" {
				t.Errorf("getHospitales form = %v", r.PostForm)
			}
			_, _ = io.WriteString(w, `[["ag1bu1tymr","A.L.M. UNIVASS, S.L.",280796]]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow))

	res, err := client.Filters(context.Background())
	if err != nil {
		t.Fatalf("Filters: %v", err)
	}
	if res.Counts.CCAA != 2 || res.Counts.TherapeuticAreas != 1 || res.Counts.ATCCodes != 1 || res.Counts.Hospitals != 1 {
		t.Fatalf("unexpected counts: %+v", res.Counts)
	}
	if res.CCAA[0].ID != "1" || res.CCAA[0].Name != "ANDALUCIA" || res.CCAA[1].Name != "CATALUÑA" {
		t.Fatalf("unexpected ccaa: %+v", res.CCAA)
	}
	if res.TherapeuticAreas[0].ID != "999999000474" {
		t.Fatalf("unexpected areas: %+v", res.TherapeuticAreas)
	}
	if res.ATCCodes[0].ID != "A01AA01" || res.ATCCodes[0].Name != "FLUORURO DE SODIO" {
		t.Fatalf("unexpected atc: %+v", res.ATCCodes)
	}
	if res.Hospitals[0].ID != "ag1bu1tymr" || res.Hospitals[0].Name != "A.L.M. UNIVASS, S.L." || res.Hospitals[0].Code != "280796" {
		t.Fatalf("unexpected hospitals: %+v", res.Hospitals)
	}
	if res.RetrievedAt != "2026-12-24T12:00:00Z" || !res.LoopbackOverride {
		t.Fatalf("unexpected metadata: %+v", res)
	}
	if res.Source.LegalNotice != LegalNoticeURL {
		t.Fatalf("unexpected source: %+v", res.Source)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{"/reec/buscador/getCCAA", "/reec/buscador/getAreasTerapeuticas", "/reec/buscador/getCodigosATC", "/reec/buscador/getHospitales"} {
		if seen[p] != 1 {
			t.Fatalf("endpoint %s hits = %d, want 1", p, seen[p])
		}
	}
	if hospForm == "" {
		t.Fatal("getHospitales form was not captured")
	}
}

func TestFiltersMalformedRowsAndEmptyCatalogs(t *testing.T) {
	badCases := []struct {
		name string
		path string
		body string
	}{
		{name: "not array", path: "/reec/buscador/getCCAA", body: `{"a":1}`},
		{name: "short row", path: "/reec/buscador/getCCAA", body: `[[1]]`},
		{name: "numeric name", path: "/reec/buscador/getCCAA", body: `[[1,2]]`},
		{name: "null row", path: "/reec/buscador/getCCAA", body: `[null]`},
		{name: "hospital short row", path: "/reec/buscador/getHospitales", body: `[["id","name"]]`},
		{name: "duplicate keys", path: "/reec/buscador/getCCAA", body: `[[1,"a"],[2,"b"]]{"x":1,"x":2}`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/reec/buscador/getCCAA":
					if tc.path == r.URL.Path {
						_, _ = io.WriteString(w, tc.body)
						return
					}
					_, _ = io.WriteString(w, `[[1,"ANDALUCIA"]]`)
				case "/reec/buscador/getHospitales":
					if tc.path == r.URL.Path {
						_, _ = io.WriteString(w, tc.body)
						return
					}
					_, _ = io.WriteString(w, `[["id","name","280796"]]`)
				default:
					_, _ = io.WriteString(w, `[["id","name"]]`)
				}
			}))
			defer srv.Close()
			client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			if _, err := client.Filters(context.Background()); err == nil {
				t.Fatal("expected UpstreamError for malformed filter catalog")
			} else {
				var ue *UpstreamError
				if !errors.As(err, &ue) {
					t.Fatalf("expected UpstreamError, got %T: %v", err, err)
				}
			}
		})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
	res, err := client.Filters(context.Background())
	if err != nil {
		t.Fatalf("Filters empty: %v", err)
	}
	if res.CCAA == nil || res.TherapeuticAreas == nil || res.ATCCodes == nil || res.Hospitals == nil {
		t.Fatalf("empty catalogs must be non-nil empty slices: %+v", res)
	}
	if res.Counts != (FilterCounts{}) {
		t.Fatalf("expected zero counts, got %+v", res.Counts)
	}
}
