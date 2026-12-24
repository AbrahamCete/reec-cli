package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AbrahamCete/reec-cli/internal/reec"
)

func testNow() time.Time {
	return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
}

func jsonBytes(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func minimalStudyFixtures(t *testing.T) map[string][]byte {
	t.Helper()
	ident := make([]any, 52)
	ident[0] = 28244
	ident[3] = "2023-508832-68-00"
	ident[4] = "reec.dicc.reclut.finalizado"
	ident[14] = int64(1761519600000)
	ident[21] = int64(1785313897000)
	ident[26] = int64(1772751600000)
	ident[27] = "Sponsor decision"
	ident[5] = "CLI Study Title"
	ident[39] = 4242
	info := make([]any, 30)
	info[0] = 28244
	info[1] = "CLI Study Title"
	sponsor := make([]any, 12)
	sponsor[0] = 28244
	sponsor[1] = "Sponsor SA"
	drugs := [][]any{
		{28244, 1, "Drug A", "Drug A", nil, nil, nil, nil, nil, 612, 1, 0, "ORAL", "Not indicated", "No Indicado", "TABLET"},
		{28244, nil, "Drug B", "Drug B", nil, nil, nil, nil, nil, 598, 2, 0, nil, "Cápsula dura", "Capsule; hard", nil},
	}
	site := func(state string, activated, closed any) []any {
		return []any{28244, "Hospital " + state, "", "Murcia", "", "MURCIA", "", state, nil, "0", 1, "", "", activated, 1, 0, 0, closed, nil, nil}
	}
	sites := [][]any{site("0", nil, nil), site("1", int64(1669935600000), nil), site("2", int64(1669935600000), int64(1559685600000))}
	return map[string][]byte{
		"getDetailIdentifiacionByIdEstudio": jsonBytes(t, ident),
		"getDetailInformacionByIdEstudio":   jsonBytes(t, info),
		"getDetailOrganismoByIdEstudio":     jsonBytes(t, sponsor),
		"getDetailMedicamentosIdEstudio":    jsonBytes(t, drugs),
		"getDetailFasesByIdEstudio":         []byte("reec.fase.uno"),
		"getDetailCentroByIdEstudio":        jsonBytes(t, sites),
		"getDetailCeimByIdEstudio":          []byte(`[]`),
	}
}

func newCLIMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	fixtures := minimalStudyFixtures(t)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/count":
			_, _ = io.WriteString(w, "12202")

		case r.Method == http.MethodGet && r.URL.Path == "/reec/arise/search":
			q := r.URL.Query().Get("q")
			executed := q
			switch r.URL.Query().Get("correct_query") {
			case "false":
			case "true":
				executed = "corrected " + q
			default:
				t.Errorf("correct_query = %q", r.URL.Query().Get("correct_query"))
			}
			payload := map[string]any{
				"processing_time_seconds": 0.42,
				"query":                   executed,
				"total_results":           3,
				"trials": []map[string]any{
					{"euct": "2014-000001-01", "id": 1, "title": "Melanoma trial one", "indication": "Indication one", "relevance": "alta", "rank": 1},
					{"euct": "2014-000002-02", "id": 2, "title": "Bad \x1b[31mTitle\u202e", "indication": "Indication two", "relevance": "media", "rank": 2},
					{"euct": "2014-000003-03", "id": 3, "title": "Third trial", "indication": "Indication three", "relevance": "baja", "rank": 3},
				},
			}
			w.Header().Set("Content-Type", "text/plain;charset=ISO-8859-1")
			_, _ = w.Write(jsonBytes(t, payload))

		case r.Method == http.MethodGet && r.URL.Path == "/reec/estudio/2020-000001-00":
			http.Redirect(w, r, "/reec/public/web.html", http.StatusFound)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/reec/estudio/"):
			http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "cli-sess", Path: "/", HttpOnly: true})
			http.Redirect(w, r, "/reec/public/detail.html", http.StatusFound)

		case r.Method == http.MethodGet && r.URL.Path == "/reec/public/detail.html":
			_, _ = io.WriteString(w, "<html>shell</html>")

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/reec/detalle/"):
			if c, err := r.Cookie("JSESSIONID"); err != nil || c.Value != "cli-sess" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			ep := strings.TrimPrefix(r.URL.Path, "/reec/detalle/")
			body, ok := fixtures[ep]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(body)

		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/getCCAA":
			rows := make([][]any, 0, 12)
			for i := 1; i <= 12; i++ {
				rows = append(rows, []any{i, "CCAA " + string(rune('A'+i-1))})
			}
			_, _ = w.Write(jsonBytes(t, rows))

		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/getAreasTerapeuticas":
			_, _ = io.WriteString(w, `[["999999000474","Area one"]]`)

		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/getCodigosATC":
			_, _ = io.WriteString(w, `[["A01AA01","FLUORURO DE SODIO"]]`)

		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/getHospitales":
			_, _ = io.WriteString(w, `[["h1","Hospital One",280796],["h2","Hospital Two",280797]]`)

		default:
			http.NotFound(w, r)
		}
	}))
}

func newTestApp(srvURL string) *App {
	return &App{
		Version: "0.1.0-test",
		Client:  reec.NewClient(reec.WithBaseURL(srvURL), reec.WithRetryDelay(0), reec.WithNowFunc(testNow)),
		Stdin:   strings.NewReader(""),
		Stdout:  &bytes.Buffer{},
		Stderr:  &bytes.Buffer{},
	}
}

func runCLI(t *testing.T, srvURL string, args ...string) (int, string, string) {
	t.Helper()
	app := newTestApp(srvURL)
	var out, errOut bytes.Buffer
	app.Stdout = &out
	app.Stderr = &errOut
	code := app.Run(context.Background(), args)
	return code, out.String(), errOut.String()
}

func TestCLICountAndSearch(t *testing.T) {
	srv := newCLIMockServer(t)
	defer srv.Close()

	t.Run("count JSON", func(t *testing.T) {
		code, out, errOut := runCLI(t, srv.URL, "count")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		var res reec.CountResult
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out)
		}
		if res.Count != 12202 || res.Source.LegalNotice != reec.LegalNoticeURL || !res.LoopbackOverride {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("count human includes source footer and loopback notice", func(t *testing.T) {
		code, out, errOut := runCLI(t, srv.URL, "count", "--human")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		for _, want := range []string{"12202", "Source: AEMPS", "Legal notice: " + reec.LegalNoticeURL, "Note: Using local loopback override (REEC_BASE_URL)."} {
			if !strings.Contains(out, want) {
				t.Fatalf("human output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("count human without loopback omits override note", func(t *testing.T) {
		var buf bytes.Buffer
		err := renderCountHuman(context.Background(), &buf, &reec.CountResult{
			Count: 5, Source: reec.DefaultSource(), RetrievedAt: "2026-12-24T12:00:00Z",
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(buf.String(), "loopback override") {
			t.Fatalf("unexpected loopback note:\n%s", buf.String())
		}
	})

	t.Run("search JSON pagination", func(t *testing.T) {
		code, out, errOut := runCLI(t, srv.URL, "search", "melanoma")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		var res reec.SearchResult
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out)
		}
		if res.TotalResults != 3 || res.Returned != 3 || res.HasMore || res.Limit != 25 || res.Offset != 0 {
			t.Fatalf("unexpected pagination: %+v", res)
		}
		if len(res.Trials) != 3 || res.Trials[0].EUCT != "2014-000001-01" {
			t.Fatalf("unexpected trials: %+v", res.Trials)
		}

		code, out, errOut = runCLI(t, srv.URL, "search", "--limit", "1", "--offset", "1", "melanoma")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		var page reec.SearchResult
		if err := json.Unmarshal([]byte(out), &page); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if page.Returned != 1 || !page.HasMore || page.Offset != 1 || page.Trials[0].EUCT != "2014-000002-02" {
			t.Fatalf("unexpected page: %+v", page)
		}
	})

	t.Run("search human sanitizes ANSI and BiDi", func(t *testing.T) {
		code, out, errOut := runCLI(t, srv.URL, "search", "--human", "melanoma")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if strings.ContainsRune(out, 0x1b) || strings.ContainsRune(out, '\u202e') || strings.Contains(out, "[31m") {
			t.Fatalf("human output leaked escape/BiDi sequences:\n%q", out)
		}
		for _, want := range []string{"REec search \"melanoma\"", "showing 3 of 3", "has_more=false", "Source: AEMPS"} {
			if !strings.Contains(out, want) {
				t.Fatalf("human output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("search flag validation", func(t *testing.T) {
		cases := [][]string{
			{"search"},
			{"search", "melanoma", "extra"},
			{"search", "--limit", "0", "melanoma"},
			{"search", "--limit", "201", "melanoma"},
			{"search", "--limit", "abc", "melanoma"},
			{"search", "--limit", "1", "--limit", "2", "melanoma"},
			{"search", "--offset", "-1", "melanoma"},
			{"search", "--offset", "1000001", "melanoma"},
			{"search", "--bogus", "melanoma"},
			{"search", "--limit=", "melanoma"},
			{"search", "melanoma\u202e"},
		}
		for _, args := range cases {
			code, _, errOut := runCLI(t, srv.URL, args...)
			if code != ExitValidation {
				t.Fatalf("args=%v code=%d stderr=%s", args, code, errOut)
			}
			var env errorEnvelope
			if err := json.Unmarshal([]byte(errOut), &env); err != nil {
				t.Fatalf("args=%v invalid error JSON: %v (%q)", args, err, errOut)
			}
			if env.Error.Code != "validation_error" {
				t.Fatalf("args=%v error code=%q", args, env.Error.Code)
			}
		}
	})

	t.Run("human false renders JSON and double dash ends flags", func(t *testing.T) {
		code, out, errOut := runCLI(t, srv.URL, "search", "--human=false", "melanoma")
		if code != 0 || errOut != "" || !strings.HasPrefix(strings.TrimSpace(out), "{") {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		code, out, errOut = runCLI(t, srv.URL, "search", "--", "--melanoma")
		if code != 0 || errOut != "" {
			t.Fatalf("double dash: code=%d err=%q", code, errOut)
		}
	})
}

func TestCLIStudyAndFilters(t *testing.T) {
	srv := newCLIMockServer(t)
	defer srv.Close()

	t.Run("study JSON and human", func(t *testing.T) {
		code, out, errOut := runCLI(t, srv.URL, "study", "2023-508832-68-00")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		var res reec.StudyResult
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out)
		}
		if res.EUCT != "2023-508832-68-00" || res.ID == nil || *res.ID != 4242 {
			t.Fatalf("unexpected study: %+v", res)
		}
		if res.Identification.TitleSpanish != "CLI Study Title" || res.Sponsor.Name != "Sponsor SA" {
			t.Fatalf("unexpected normalized fields: %+v", res)
		}
		if len(res.Phases) != 1 || res.Phases[0] != "reec.fase.uno" {
			t.Fatalf("unexpected phases: %v", res.Phases)
		}

		code, out, errOut = runCLI(t, srv.URL, "study", "--human", "2023-508832-68-00")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		for _, want := range []string{"Study 2023-508832-68-00 (REec ID 4242)", "CLI Study Title", "Sponsor: Sponsor SA", "Phases: Phase I\n",
			"Recruitment status: Finished\n",
			"Last updated in REec: 2026-07-29T10:31:37+02:00",
			"- Authorized: 2025-10-27\n",
			"- Premature end in Spain: 2026-03-06 (Sponsor decision)",
			"Drug A [experimental] route=ORAL form=TABLET",
			"Drug B [role not reported] form=Cápsula dura",
			"Hospital 0 — Murcia, MURCIA [inactive]",
			"Hospital 1 — Murcia, MURCIA [active since 2022-12-02]",
			"Hospital 2 — Murcia, MURCIA [closed since 2019-06-05]",
			"Source: AEMPS",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("human study output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("study validation and not found exit codes", func(t *testing.T) {
		code, _, errOut := runCLI(t, srv.URL, "study", "abc")
		if code != ExitValidation {
			t.Fatalf("invalid euct exit = %d, stderr=%s", code, errOut)
		}
		var env errorEnvelope
		if err := json.Unmarshal([]byte(errOut), &env); err != nil || env.Error.Code != "validation_error" {
			t.Fatalf("invalid euct envelope: %v %q", err, errOut)
		}

		code, _, errOut = runCLI(t, srv.URL, "study", "2020-000001-00")
		if code != ExitNotFound {
			t.Fatalf("unknown study exit = %d, stderr=%s", code, errOut)
		}
		env = errorEnvelope{}
		if err := json.Unmarshal([]byte(errOut), &env); err != nil || env.Error.Code != "not_found" || env.Error.StatusCode != 404 {
			t.Fatalf("unknown study envelope: %v %q", err, errOut)
		}

		code, _, errOut = runCLI(t, srv.URL, "study", "--human", "2020-000001-00")
		if code != ExitNotFound || !strings.Contains(errOut, "Error [not_found]") {
			t.Fatalf("human not found: code=%d stderr=%q", code, errOut)
		}

		code, _, errOut = runCLI(t, srv.URL, "study")
		if code != ExitValidation {
			t.Fatalf("missing euct exit = %d stderr=%s", code, errOut)
		}
	})

	t.Run("filters JSON and human", func(t *testing.T) {
		code, out, errOut := runCLI(t, srv.URL, "filters")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		var res reec.FiltersResult
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out)
		}
		if res.Counts.CCAA == nil || *res.Counts.CCAA != 12 || len(res.Hospitals) != 2 || res.Hospitals[0].Code != "280796" {
			t.Fatalf("unexpected filters: %+v", res.Counts)
		}

		code, out, errOut = runCLI(t, srv.URL, "filters", "--human")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		for _, want := range []string{"(CCAA) (12):", "showing first 10 of 12", "Source: AEMPS", "Note: Using local loopback override (REEC_BASE_URL)."} {
			if !strings.Contains(out, want) {
				t.Fatalf("human filters output missing %q:\n%s", want, out)
			}
		}
	})
}

func TestCLISearchCorrectQueryFlag(t *testing.T) {
	srv := newCLIMockServer(t)
	defer srv.Close()

	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"default", []string{"search", "melanoma"}, false},
		{"opt-in", []string{"search", "--correct-query", "melanoma"}, true},
		{"explicit false", []string{"search", "--correct-query=false", "melanoma"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := runCLI(t, srv.URL, tc.args...)
			var res map[string]any
			if err := json.Unmarshal([]byte(out), &res); code != 0 || err != nil {
				t.Fatalf("code=%d err=%v stderr=%q", code, err, errOut)
			}
			if res["query"] != "melanoma" || res["correct_query"] != tc.want || res["query_corrected"] != tc.want {
				t.Fatalf("query=%v correct_query=%v query_corrected=%v", res["query"], res["correct_query"], res["query_corrected"])
			}
		})
	}
	_, out, _ := runCLI(t, srv.URL, "search", "--human", "--correct-query", "melanoma")
	if !strings.Contains(out, `Query corrected upstream: searched "corrected melanoma" instead`) {
		t.Fatalf("human output hides the correction:\n%s", out)
	}
	for _, args := range [][]string{{"--correct-query=maybe"}, {"--correct-query", "--correct-query"}} {
		if code, _, _ := runCLI(t, srv.URL, append(append([]string{"search"}, args...), "melanoma")...); code != ExitValidation {
			t.Errorf("args %v exit = %d, want %d", args, code, ExitValidation)
		}
	}
	if _, out, _ := runCLI(t, srv.URL, "help", "search"); !strings.Contains(out, "--correct-query") || !strings.Contains(out, "cáncer de mama") {
		t.Errorf("help does not document query correction:\n%s", out)
	}
}

func TestCLIFiltersCatalogFlag(t *testing.T) {
	srv := newCLIMockServer(t)
	defer srv.Close()

	code, out, errOut := runCLI(t, srv.URL, "filters", "--catalog", "ccaa")
	if code != 0 || strings.Contains(out, "hospitales") || !strings.Contains(out, `"catalog": "ccaa"`) {
		t.Fatalf("code=%d stderr=%q out=%s", code, errOut, out)
	}
	code, out, _ = runCLI(t, srv.URL, "filters", "--human", "--catalog=ccaa")
	if code != 0 || !strings.Contains(out, "(CCAA) (12):") || strings.Contains(out, "Hospitals") {
		t.Fatalf("human: code=%d out=%s", code, out)
	}
	if code, _, _ = runCLI(t, srv.URL, "filters", "--catalog", "bogus"); code != ExitValidation {
		t.Fatalf("unknown catalog exit = %d", code)
	}
}

func TestCLIMissingDates(t *testing.T) {
	var buf bytes.Buffer
	if err := renderStudyHuman(context.Background(), &buf, &reec.StudyResult{Warnings: []string{"drift"}}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Last updated in REec: not reported", "- none reported", "Warning: drift"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q:\n%s", want, buf.String())
		}
	}
}

func TestCLICommandsHelpVersionAndErrors(t *testing.T) {
	srv := newCLIMockServer(t)
	defer srv.Close()

	t.Run("version JSON and human", func(t *testing.T) {
		code, out, errOut := runCLI(t, srv.URL, "version")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d err=%q", code, errOut)
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(out), &payload); err != nil || payload["name"] != "reec" || payload["version"] != "0.1.0-test" {
			t.Fatalf("unexpected version payload: %v %q", err, out)
		}
		code, out, errOut = runCLI(t, srv.URL, "version", "--human")
		if code != 0 || strings.TrimSpace(out) != "reec 0.1.0-test" {
			t.Fatalf("version human: code=%d out=%q err=%q", code, out, errOut)
		}
	})

	t.Run("help and no args", func(t *testing.T) {
		for _, args := range [][]string{{}, {"help"}, {"-h"}, {"--help"}} {
			code, out, errOut := runCLI(t, srv.URL, args...)
			if code != 0 || errOut != "" || !strings.Contains(out, "Usage:\n  reec <command> [flags]") {
				t.Fatalf("args=%v code=%d out=%q err=%q", args, code, out, errOut)
			}
		}
		code, out, _ := runCLI(t, srv.URL, "help", "search")
		if code != 0 || !strings.Contains(out, "Usage: reec search") {
			t.Fatalf("help search: code=%d out=%q", code, out)
		}
		code, _, errOut := runCLI(t, srv.URL, "help", "bogus")
		if code != ExitValidation || !strings.Contains(errOut, "unknown help topic") {
			t.Fatalf("help bogus: code=%d err=%q", code, errOut)
		}
		code, _, _ = runCLI(t, srv.URL, "--help", "extra")
		if code != ExitValidation {
			t.Fatalf("--help extra exit = %d", code)
		}
		code, _, errOut = runCLI(t, srv.URL, "unknowncmd")
		if code != ExitValidation || !strings.Contains(errOut, "unknown command") {
			t.Fatalf("unknown command: code=%d err=%q", code, errOut)
		}
	})

	t.Run("control characters in arguments rejected", func(t *testing.T) {
		code, _, errOut := runCLI(t, srv.URL, "count", "bad\u202e")
		if code != ExitValidation {
			t.Fatalf("exit = %d stderr=%q", code, errOut)
		}
	})

	t.Run("mcp runner wiring and error propagation", func(t *testing.T) {
		app := newTestApp(srv.URL)
		var gotIn string
		app.Stdin = strings.NewReader("hello")
		app.RunMCP = func(ctx context.Context, client *reec.Client, in io.Reader, out io.Writer) error {
			b, _ := io.ReadAll(in)
			gotIn = string(b)
			_, _ = io.WriteString(out, "ok")
			return nil
		}
		var out bytes.Buffer
		app.Stdout = &out
		if code := app.Run(context.Background(), []string{"mcp"}); code != 0 {
			t.Fatalf("mcp exit = %d", code)
		}
		if gotIn != "hello" || out.String() != "ok" {
			t.Fatalf("runner not wired: in=%q out=%q", gotIn, out.String())
		}

		app2 := newTestApp(srv.URL)
		app2.RunMCP = func(context.Context, *reec.Client, io.Reader, io.Writer) error {
			return &reec.UpstreamError{StatusCode: 503, Message: "busy"}
		}
		var errOut bytes.Buffer
		app2.Stderr = &errOut
		if code := app2.Run(context.Background(), []string{"mcp"}); code != ExitUpstream {
			t.Fatalf("mcp error exit = %d stderr=%q", code, errOut.String())
		}
		app3 := newTestApp(srv.URL)
		app3.Stderr = &bytes.Buffer{}
		if code := app3.Run(context.Background(), []string{"mcp"}); code != ExitUpstream {
			t.Fatalf("unconfigured mcp exit = %d", code)
		}
	})
}

func TestCLIHelpersClassifyAndContextWrites(t *testing.T) {
	if code, _, _, _, _ := ClassifyError(nil); code != ExitOK {
		t.Fatalf("nil error exit = %d", code)
	}
	checks := []struct {
		err  error
		code int
		kind string
	}{
		{&reec.ValidationError{Message: "bad"}, ExitValidation, "validation_error"},
		{&reec.NotFoundError{Message: "missing"}, ExitNotFound, "not_found"},
		{&reec.UpstreamError{StatusCode: 403, Blocked: true, Message: "blocked"}, ExitUpstream, "upstream_blocked"},
		{&reec.UpstreamError{StatusCode: 500, Message: "boom"}, ExitUpstream, "upstream_error"},
		{context.Canceled, ExitUpstream, "canceled"},
		{context.DeadlineExceeded, ExitUpstream, "timeout"},
		{errors.New("https://secret.example JSESSIONID=abc"), ExitUpstream, "internal_error"},
	}
	for _, c := range checks {
		code, kind, _, _, msg := ClassifyError(c.err)
		if code != c.code || kind != c.kind {
			t.Fatalf("ClassifyError(%v) = (%d,%s), want (%d,%s)", c.err, code, kind, c.code, c.kind)
		}
		if strings.Contains(msg, "secret.example") || strings.Contains(msg, "abc") {
			t.Fatalf("classified message leaked secrets: %q", msg)
		}
	}

	if !EffectiveHumanFlag([]string{"--human"}) || EffectiveHumanFlag([]string{"--human=false"}) {
		t.Fatal("EffectiveHumanFlag basic cases failed")
	}
	if EffectiveHumanFlag([]string{"--", "--human"}) {
		t.Fatal("EffectiveHumanFlag must stop at --")
	}

	sanitized := sanitizeText("\x1b[31mred\x1b[0m \u202ehidden\u2066 \u0085 ctrl\nline")
	if strings.ContainsRune(sanitized, 0x1b) || strings.ContainsRune(sanitized, '\u202e') || strings.ContainsRune(sanitized, 0x85) {
		t.Fatalf("sanitizeText leaked controls: %q", sanitized)
	}
	for _, want := range []string{"red", "hidden", "ctrl", "line"} {
		if !strings.Contains(sanitized, want) {
			t.Fatalf("unexpected sanitized text %q missing %q", sanitized, want)
		}
	}

	var buf bytes.Buffer
	if err := writeJSON(context.Background(), &buf, map[string]string{"x": "a\u202eb"}); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(buf.String(), '\u202e') || !strings.Contains(buf.String(), `\u202e`) {
		t.Fatalf("writeJSON did not escape BiDi: %q", buf.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writeContext(ctx, &buf, []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("writeContext canceled = %v", err)
	}
}
