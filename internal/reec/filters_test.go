package reec

import (
	"context"
	"encoding/json"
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
	if got := string(mustJSON(t, res.Counts)); got != `{"ccaa":2,"areas_terapeuticas":1,"codigos_atc":1,"hospitales":1}` {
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
	if got := string(mustJSON(t, res.Counts)); got != `{"ccaa":0,"areas_terapeuticas":0,"codigos_atc":0,"hospitales":0}` {
		t.Fatalf("expected zero counts, got %+v", res.Counts)
	}
}

func TestFilterCatalogFetchesOnlyTheNamedOne(t *testing.T) {
	bodies := map[string]string{
		"/reec/buscador/getCCAA":              `[[1,"ANDALUCIA"]]`,
		"/reec/buscador/getAreasTerapeuticas": `[["a","Area"]]`,
		"/reec/buscador/getCodigosATC":        `[]`,
		"/reec/buscador/getHospitales":        `[["h","Hospital",1,"appended"]]`,
	}
	var mu sync.Mutex
	var hits []string
	srv := newHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.URL.Path)
		mu.Unlock()
		_, _ = io.WriteString(w, bodies[r.URL.Path])
	})
	client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

	for _, tc := range []struct {
		catalog, path, counts string
		warnings              int
	}{
		{CatalogCCAA, "/reec/buscador/getCCAA", `{"ccaa":1}`, 0},
		{CatalogTherapeuticAreas, "/reec/buscador/getAreasTerapeuticas", `{"areas_terapeuticas":1}`, 0},
		{CatalogATCCodes, "/reec/buscador/getCodigosATC", `{"codigos_atc":0}`, 0},
		{CatalogHospitals, "/reec/buscador/getHospitales", `{"hospitales":1}`, 1},
	} {
		t.Run(tc.catalog, func(t *testing.T) {
			hits = nil
			res, err := client.FilterCatalog(context.Background(), tc.catalog)
			if err != nil {
				t.Fatalf("FilterCatalog: %v", err)
			}
			if len(hits) != 1 || hits[0] != tc.path {
				t.Fatalf("hits = %v, want only %s", hits, tc.path)
			}
			if got := string(mustJSON(t, res.Counts)); got != tc.counts {
				t.Fatalf("counts = %s, want %s", got, tc.counts)
			}
			if len(res.Warnings) != tc.warnings {
				t.Fatalf("warnings = %q, want %d", res.Warnings, tc.warnings)
			}
			var out map[string]any
			if err := json.Unmarshal(mustJSON(t, res), &out); err != nil {
				t.Fatal(err)
			}
			for _, name := range FilterCatalogs() {
				if _, present := out[name]; present != (name == tc.catalog) {
					t.Errorf("catalog %s present = %v", name, present)
				}
			}
		})
	}

	hits = nil
	_, err := client.FilterCatalog(context.Background(), "bogus")
	var ve *ValidationError
	if !errors.As(err, &ve) || len(hits) != 0 {
		t.Fatalf("err = %T %v, hits = %v; want ValidationError before I/O", err, err, hits)
	}
}
