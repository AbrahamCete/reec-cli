package reec

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// fetchStudy runs GetStudy against the mock after mutating its fixtures.
func fetchStudy(t *testing.T, mutate func(fixtures map[string][]byte)) (*StudyResult, error) {
	t.Helper()
	m, srv := newStudyMockServer(t)
	defer srv.Close()
	mutate(m.fixtures)
	client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow))
	return client.GetStudy(context.Background(), defaultStudyEUCT)
}

// studyAsJSON decodes the public JSON form, which is the contract consumers see.
func studyAsJSON(t *testing.T, res *StudyResult) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(mustJSON(t, res), &out); err != nil {
		t.Fatalf("unmarshal study: %v", err)
	}
	return out
}

func jsonRow(t *testing.T, study map[string]any, section string, index int) map[string]any {
	t.Helper()
	rows, ok := study[section].([]any)
	if !ok || index >= len(rows) {
		t.Fatalf("section %q has no row %d: %v", section, index, study[section])
	}
	return rows[index].(map[string]any)
}

// editRow replaces positions in a flat array fixture (row < 0) or in one row of a nested one.
func editRow(t *testing.T, fixtures map[string][]byte, endpoint string, row int, edits map[int]any) {
	t.Helper()
	apply := func(arr []any) {
		for i, v := range edits {
			arr[i] = v
		}
	}
	if row < 0 {
		var arr []any
		if err := json.Unmarshal(fixtures[endpoint], &arr); err != nil {
			t.Fatalf("fixture %s: %v", endpoint, err)
		}
		apply(arr)
		fixtures[endpoint] = mustJSON(t, arr)
		return
	}
	var rows [][]any
	if err := json.Unmarshal(fixtures[endpoint], &rows); err != nil {
		t.Fatalf("fixture %s: %v", endpoint, err)
	}
	apply(rows[row])
	fixtures[endpoint] = mustJSON(t, rows)
}

func requireUpstreamError(t *testing.T, err error) *UpstreamError {
	t.Helper()
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("expected UpstreamError, got %T: %v", err, err)
	}
	return ue
}

const (
	epIdent   = "getDetailIdentifiacionByIdEstudio"
	epInfo    = "getDetailInformacionByIdEstudio"
	epSponsor = "getDetailOrganismoByIdEstudio"
	epDrugs   = "getDetailMedicamentosIdEstudio"
	epPhases  = "getDetailFasesByIdEstudio"
	epSites   = "getDetailCentroByIdEstudio"
	epCeim    = "getDetailCeimByIdEstudio"
)

func TestStudyEmptyEthicsCommitteeBody(t *testing.T) {
	t.Run("exactly empty body means no committee recorded", func(t *testing.T) {
		res, err := fetchStudy(t, func(f map[string][]byte) { f[epCeim] = []byte{} })
		if err != nil {
			t.Fatalf("GetStudy: %v", err)
		}
		if res.EthicsCommittees == nil || len(res.EthicsCommittees) != 0 {
			t.Fatalf("ethics_committees = %#v, want non-nil empty", res.EthicsCommittees)
		}
		if len(res.Sites) != 2 || len(res.Drugs) != 2 {
			t.Fatalf("other sections were lost: %+v", res)
		}
	})
	for _, body := range []string{"<html>expired</html>", `{"error":"x"}`, "null", " "} {
		t.Run("rejects "+body, func(t *testing.T) {
			_, err := fetchStudy(t, func(f map[string][]byte) { f[epCeim] = []byte(body) })
			requireUpstreamError(t, err)
		})
	}
	t.Run("empty body stays an error for other sections", func(t *testing.T) {
		for _, ep := range []string{epIdent, epInfo, epSponsor, epDrugs, epSites} {
			_, err := fetchStudy(t, func(f map[string][]byte) { f[ep] = []byte{} })
			requireUpstreamError(t, err)
		}
	})
}

func TestStudyDatesUseMadridCivilCalendar(t *testing.T) {
	res, err := fetchStudy(t, func(f map[string][]byte) {
		editRow(t, f, epIdent, -1, map[int]any{
			14: int64(1761519600000), // 2025-10-27T00:00+01:00 (CET), 2025-10-26 in UTC
			18: int64(1655935200000), // 2022-06-23T00:00+02:00 (CEST), 2022-06-22 in UTC
			21: int64(1785313897000), // 2026-07-29T10:31:37+02:00
		})
		editRow(t, f, epSites, 0, map[int]any{17: "1559685600000"}) // 2019-06-05T00:00+02:00
	})
	if err != nil {
		t.Fatalf("GetStudy: %v", err)
	}
	study := studyAsJSON(t, res)
	dates := study["identification"].(map[string]any)["dates"].(map[string]any)
	site := jsonRow(t, study, "sites", 0)
	for _, c := range []struct {
		name string
		got  any
		want string
	}{
		{"authorized_at winter", dates["authorized_at"], "2025-10-27"},
		{"start_at summer", dates["start_at"], "2022-06-23"},
		{"updated_at keeps the instant", dates["updated_at"], "2026-07-29T10:31:37+02:00"},
		{"site activated_at", site["activated_at"], "2022-12-02"},
		{"site closed_at", site["closed_at"], "2019-06-05"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %s", c.name, c.got, c.want)
		}
	}
}

func TestStudySiteStatusComesFromStateCode(t *testing.T) {
	for code, want := range map[string]string{"0": "inactive", "1": "active", "2": "closed"} {
		t.Run(want, func(t *testing.T) {
			res, err := fetchStudy(t, func(f map[string][]byte) {
				editRow(t, f, epSites, 0, map[int]any{7: code, 14: 1})
			})
			if err != nil {
				t.Fatalf("GetStudy: %v", err)
			}
			site := jsonRow(t, studyAsJSON(t, res), "sites", 0)
			if site["status"] != want {
				t.Errorf("status = %v, want %s", site["status"], want)
			}
			if _, present := site["active"]; present {
				t.Errorf("site still publishes the misleading active flag: %v", site)
			}
			if site["listed"] != true {
				t.Errorf("listed = %v, want true", site["listed"])
			}
		})
	}
	for name, code := range map[string]any{"unknown": "3", "null": nil} {
		t.Run(name+" state fails", func(t *testing.T) {
			_, err := fetchStudy(t, func(f map[string][]byte) {
				editRow(t, f, epSites, 0, map[int]any{7: code})
			})
			requireUpstreamError(t, err)
		})
	}
}

func TestStudyDrugRouteAndForm(t *testing.T) {
	res, err := fetchStudy(t, func(f map[string][]byte) {
		editRow(t, f, epDrugs, 0, map[int]any{12: "ORAL", 15: "FILM-COATED TABLET"})
		editRow(t, f, epDrugs, 1, map[int]any{12: "-", 15: "-"})
	})
	if err != nil {
		t.Fatalf("GetStudy: %v", err)
	}
	study := studyAsJSON(t, res)
	ctis := jsonRow(t, study, "drugs", 0)
	if ctis["route"] != "ORAL" || ctis["form"] != "FILM-COATED TABLET" {
		t.Errorf("CTIS route/form = %v/%v", ctis["route"], ctis["form"])
	}
	if ctis["form_es"] != nil || ctis["form_en"] != nil {
		t.Errorf("placeholder forms published as facts: %v/%v", ctis["form_es"], ctis["form_en"])
	}
	legacy := jsonRow(t, study, "drugs", 1)
	if legacy["form_es"] != "Cápsula dura" || legacy["form_en"] != "Capsule; hard" {
		t.Errorf("dictionary forms lost: %v", legacy)
	}
	if legacy["route"] != nil || legacy["form"] != nil {
		t.Errorf("dash placeholder published: %v", legacy)
	}
}

func TestStudyDrugRoleIsNeverGuessed(t *testing.T) {
	for _, c := range []struct {
		name string
		code any
		want any
	}{{"experimental", 1, true}, {"comparator", 0, false}, {"null", nil, nil}, {"unexpected", 7, nil}} {
		t.Run(c.name, func(t *testing.T) {
			res, err := fetchStudy(t, func(f map[string][]byte) {
				editRow(t, f, epDrugs, 0, map[int]any{1: c.code})
			})
			if err != nil {
				t.Fatalf("GetStudy: %v", err)
			}
			got, present := jsonRow(t, studyAsJSON(t, res), "drugs", 0)["experimental"]
			if !present || got != c.want {
				t.Fatalf("experimental = %v (present=%v), want %v", got, present, c.want)
			}
		})
	}
}

func TestStudyPhasesRejectNonPhaseText(t *testing.T) {
	for _, body := range []string{
		"<html><body>Error, session expired</body></html>",
		`{"error":"session expired"}`,
		"reec.fase.uno,unexpected",
		"reec.dicc.reclut.finalizado",
	} {
		_, err := fetchStudy(t, func(f map[string][]byte) { f[epPhases] = []byte(body) })
		if err == nil {
			t.Errorf("phases body %q was accepted", body)
			continue
		}
		requireUpstreamError(t, err)
	}
	res, err := fetchStudy(t, func(f map[string][]byte) { f[epPhases] = []byte{} })
	if err != nil || res.Phases == nil || len(res.Phases) != 0 {
		t.Fatalf("empty phases body = %v, %v", res, err)
	}
}

func TestStudySectionsMustBelongToTheSameStudy(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		row      int
		edits    map[int]any
	}{
		{"null identification euct", epIdent, -1, map[int]any{3: nil}},
		{"null identification id", epIdent, -1, map[int]any{0: nil}},
		{"information of another study", epInfo, -1, map[int]any{0: 999}},
		{"sponsor of another study", epSponsor, -1, map[int]any{0: 999}},
		{"drug of another study", epDrugs, 1, map[int]any{0: 999}},
		{"site of another study", epSites, 1, map[int]any{0: 999}},
		{"site without study id", epSites, 0, map[int]any{0: nil}},
		{"committee of another study", epCeim, -1, map[int]any{0: 999}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := fetchStudy(t, func(f map[string][]byte) { editRow(t, f, c.endpoint, c.row, c.edits) })
			requireUpstreamError(t, err)
		})
	}
}

func TestStudyAppendedFieldsRaiseDriftWarning(t *testing.T) {
	grow := func(raw []byte, nested bool) []byte {
		if nested {
			var rows [][]any
			if err := json.Unmarshal(raw, &rows); err != nil {
				t.Fatal(err)
			}
			for i := range rows {
				rows[i] = append(rows[i], "new")
			}
			return mustJSON(t, rows)
		}
		var arr []any
		if err := json.Unmarshal(raw, &arr); err != nil {
			t.Fatal(err)
		}
		return mustJSON(t, append(arr, "new"))
	}
	res, err := fetchStudy(t, func(map[string][]byte) {})
	if err != nil || len(res.Warnings) != 0 {
		t.Fatalf("expected-width study: warnings=%v err=%v", res.Warnings, err)
	}
	for ep, nested := range map[string]bool{epIdent: false, epInfo: false, epSponsor: false, epDrugs: true, epSites: true, epCeim: false} {
		res, err := fetchStudy(t, func(f map[string][]byte) { f[ep] = grow(f[ep], nested) })
		if err != nil {
			t.Fatalf("%s: %v", ep, err)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "more fields") {
			t.Errorf("%s: warnings = %q, want one drift warning", ep, res.Warnings)
		}
	}
}

func TestStudyNotFoundIsReservedForTheBootstrap(t *testing.T) {
	t.Run("missing detail endpoint is an upstream failure", func(t *testing.T) {
		_, err := fetchStudy(t, func(f map[string][]byte) { delete(f, epSites) })
		if ue := requireUpstreamError(t, err); ue.StatusCode != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", ue.StatusCode)
		}
	})
	for _, c := range []struct {
		name     string
		path     string
		notFound bool
	}{
		{"bootstrap 404", "/reec/estudio/" + defaultStudyEUCT, true},
		{"detail page 404", "/reec/public/detail.html", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, srv := newStudyMockServer(t)
			srv.Close()
			srv = newHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == c.path {
					http.NotFound(w, r)
					return
				}
				m.ServeHTTP(w, r)
			})
			_, err := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0)).GetStudy(context.Background(), defaultStudyEUCT)
			var nf *NotFoundError
			if errors.As(err, &nf) != c.notFound {
				t.Fatalf("err = %T %v, want NotFoundError=%v", err, err, c.notFound)
			}
			if !c.notFound {
				requireUpstreamError(t, err)
			}
		})
	}
}
