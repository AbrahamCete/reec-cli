package reec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const defaultStudyEUCT = "2023-508832-68-00"

type studyMockServer struct {
	t               *testing.T
	mu              sync.Mutex
	nextSession     int
	sessions        map[string]map[string]int
	sessionEUCT     map[string]string
	bootstrapHits   int
	detailPageHits  int
	detailCookies   []string
	fixtures        map[string][]byte
	multiCookieSeen bool
}

func newStudyMockServer(t *testing.T) (*studyMockServer, *httptest.Server) {
	t.Helper()
	m := &studyMockServer{
		t:           t,
		sessions:    make(map[string]map[string]int),
		sessionEUCT: make(map[string]string),
		fixtures:    studyFixtureBytes(t, defaultStudyEUCT),
	}
	srv := httptest.NewServer(m)
	return m, srv
}

func (m *studyMockServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/reec/estudio/"):
		euct := strings.TrimPrefix(r.URL.Path, "/reec/estudio/")
		m.mu.Lock()
		m.bootstrapHits++
		m.mu.Unlock()
		switch euct {
		case "2020-000001-00":
			http.Redirect(w, r, "/reec/public/web.html", http.StatusFound)
			return
		case "2021-000001-00":
			w.Header().Set("Location", "https://evil.example/reec/public/detail.html")
			w.WriteHeader(http.StatusFound)
			return
		case "2022-000001-00":
			http.Redirect(w, r, "/reec/other.html", http.StatusFound)
			return
		case "2024-000001-00":
			http.Redirect(w, r, "/reec/public/detail.html", http.StatusFound)
			return
		}
		m.mu.Lock()
		m.nextSession++
		sid := fmt.Sprintf("sess-%d", m.nextSession)
		m.sessions[sid] = make(map[string]int)
		m.sessionEUCT[sid] = euct
		m.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: sid, Path: "/", HttpOnly: true})
		http.Redirect(w, r, "/reec/public/detail.html", http.StatusFound)

	case r.Method == http.MethodGet && r.URL.Path == "/reec/public/detail.html":
		m.mu.Lock()
		m.detailPageHits++
		m.mu.Unlock()
		_, _ = io.WriteString(w, "<!doctype html><html>detail shell</html>")

	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/reec/detalle/"):
		ep := strings.TrimPrefix(r.URL.Path, "/reec/detalle/")
		cookieHeader := r.Header.Get("Cookie")
		cookie, err := r.Cookie("JSESSIONID")
		if err != nil || cookie == nil || cookie.Value == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		m.mu.Lock()
		_, ok := m.sessions[cookie.Value]
		euct := m.sessionEUCT[cookie.Value]
		if ok {
			m.sessions[cookie.Value][ep]++
			m.detailCookies = append(m.detailCookies, cookieHeader)
			if strings.Contains(cookieHeader, ";") {
				m.multiCookieSeen = true
			}
		}
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		// Special study exercises detail failure and cookie redaction.
		if euct == "2025-000001-00" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "failure Set-Cookie: JSESSIONID="+cookie.Value)
			return
		}
		// Special study exercises response identifier mismatch (fixture returns defaultStudyEUCT).
		body, found := m.fixtures[ep]
		if !found {
			http.NotFound(w, r)
			return
		}
		if ep == "getDetailFasesByIdEstudio" {
			w.Header().Set("Content-Type", "text/plain;charset=ISO-8859-1")
		} else {
			w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		}
		_, _ = w.Write(body)

	default:
		http.NotFound(w, r)
	}
}

func expectedRFCTime(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func TestGetStudyFullNormalization(t *testing.T) {
	m, srv := newStudyMockServer(t)
	defer srv.Close()
	client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow))

	res, err := client.GetStudy(context.Background(), defaultStudyEUCT)
	if err != nil {
		t.Fatalf("GetStudy: %v", err)
	}
	if res.EUCT != defaultStudyEUCT || res.ID == nil || *res.ID != 30607 {
		t.Fatalf("unexpected study identity: %+v", res)
	}
	if res.RetrievedAt != "2026-12-24T12:00:00Z" || !res.LoopbackOverride {
		t.Fatalf("unexpected metadata: %+v", res)
	}
	if res.Source.LegalNotice != LegalNoticeURL || res.Source.Attribution == "" {
		t.Fatalf("unexpected source: %+v", res.Source)
	}

	ident := res.Identification
	if ident.RowID == nil || *ident.RowID != 28244 || ident.REecCode != nil {
		t.Fatalf("unexpected row id/reec code: %+v", ident)
	}
	if ident.EUCT != defaultStudyEUCT || ident.RecruitmentStatus != "reec.dicc.reclut.finalizado" {
		t.Fatalf("unexpected ident euct/status: %+v", ident)
	}
	if ident.TitleSpanish != "Título español del ensayo" || ident.TitleEnglish != "English trial title" {
		t.Fatalf("unexpected titles: %+v", ident)
	}
	if len(ident.TherapeuticAreasSpanish) != 1 || ident.TherapeuticAreasSpanish[0] != "Enfermedades [C] - Cáncer [C04]" {
		t.Fatalf("unexpected areas: %+v", ident.TherapeuticAreasSpanish)
	}
	if len(ident.TherapeuticAreasEnglish) != 1 || ident.TherapeuticAreasEnglish[0] != "Diseases [C] - Cancer [C04]" {
		t.Fatalf("unexpected areas en: %+v", ident.TherapeuticAreasEnglish)
	}
	if ident.SexCode == nil || *ident.SexCode != 2 {
		t.Fatalf("sex code = %v", ident.SexCode)
	}
	if ident.IncludesPlacebo == nil || *ident.IncludesPlacebo {
		t.Fatalf("includes placebo = %v", ident.IncludesPlacebo)
	}
	if ident.ProtocolCode == nil || *ident.ProtocolCode != "GCT1015-05" {
		t.Fatalf("protocol code = %v", ident.ProtocolCode)
	}
	if ident.Public == nil || !*ident.Public || ident.UnderIntervention == nil || *ident.UnderIntervention {
		t.Fatalf("unexpected public/intervention flags: %+v", ident)
	}
	if ident.Unicenter == nil || *ident.Unicenter || ident.MulticenterNational == nil || *ident.MulticenterNational {
		t.Fatalf("unexpected multicenter flags: %+v", ident)
	}
	if ident.MulticenterInternational == nil || !*ident.MulticenterInternational {
		t.Fatalf("expected multicenter_international true: %+v", ident)
	}
	if ident.LinkedEUCT == nil || *ident.LinkedEUCT != "2017-004758-40" {
		t.Fatalf("linked euct = %v", ident.LinkedEUCT)
	}
	if ident.AdvancedTherapy == nil || *ident.AdvancedTherapy || ident.GeneTherapy == nil || *ident.GeneTherapy {
		t.Fatalf("unexpected advanced therapy flags: %+v", ident)
	}
	if ident.HasResults == nil || *ident.HasResults {
		t.Fatalf("has results = %v", ident.HasResults)
	}

	d := ident.Dates
	if d.AuthorizedAt == nil || *d.AuthorizedAt != expectedRFCTime(1655935200000) {
		t.Fatalf("authorized_at = %v", d.AuthorizedAt)
	}
	if d.StartAt == nil || *d.StartAt != expectedRFCTime(1665439200000) {
		t.Fatalf("start_at = %v", d.StartAt)
	}
	if d.FirstPatientAt == nil || *d.FirstPatientAt != expectedRFCTime(1666908000000) {
		t.Fatalf("first_patient_at = %v", d.FirstPatientAt)
	}
	if d.RecruitmentEndAt == nil || *d.RecruitmentEndAt != expectedRFCTime(1671750000000) {
		t.Fatalf("recruitment_end_at = %v", d.RecruitmentEndAt)
	}
	if d.UpdatedAt == nil || *d.UpdatedAt != expectedRFCTime(1785313897000) {
		t.Fatalf("updated_at = %v", d.UpdatedAt)
	}
	if d.InterruptedAt == nil || *d.InterruptedAt != expectedRFCTime(1700000000000) {
		t.Fatalf("interrupted_at = %v", d.InterruptedAt)
	}
	if d.InterruptionReasonSpanish == nil || *d.InterruptionReasonSpanish != "Interrupción ES" || d.InterruptionReasonEnglish == nil || *d.InterruptionReasonEnglish != "Interruption EN" {
		t.Fatalf("interruption reasons = %v/%v", d.InterruptionReasonSpanish, d.InterruptionReasonEnglish)
	}
	if d.RestartedAt == nil || *d.RestartedAt != expectedRFCTime(1705000000000) {
		t.Fatalf("restarted_at = %v", d.RestartedAt)
	}
	if d.RestartReasonSpanish == nil || *d.RestartReasonSpanish != "Reinicio ES" || d.RestartReasonEnglish == nil || *d.RestartReasonEnglish != "Restart EN" {
		t.Fatalf("restart reasons = %v/%v", d.RestartReasonSpanish, d.RestartReasonEnglish)
	}
	if d.PrematureEndSpainAt == nil || *d.PrematureEndSpainAt != expectedRFCTime(1772751600000) {
		t.Fatalf("premature_end_spain_at = %v", d.PrematureEndSpainAt)
	}
	if d.PrematureEndSpainReasonES == nil || *d.PrematureEndSpainReasonES != "Fin prematuro ES" || d.PrematureEndSpainReasonEN == nil || *d.PrematureEndSpainReasonEN != "Premature end EN" {
		t.Fatalf("premature spain reasons = %v/%v", d.PrematureEndSpainReasonES, d.PrematureEndSpainReasonEN)
	}
	if d.PrematureEndGlobalAt == nil || *d.PrematureEndGlobalAt != expectedRFCTime(1773000000000) {
		t.Fatalf("premature_end_global_at = %v", d.PrematureEndGlobalAt)
	}
	if d.PrematureEndGlobalReasonES == nil || *d.PrematureEndGlobalReasonES != "Fin global ES" || d.PrematureEndGlobalReasonEN == nil || *d.PrematureEndGlobalReasonEN != "Global end EN" {
		t.Fatalf("premature global reasons = %v/%v", d.PrematureEndGlobalReasonES, d.PrematureEndGlobalReasonEN)
	}
	if d.EndSpainAt == nil || *d.EndSpainAt != expectedRFCTime(1710000000000) {
		t.Fatalf("end_spain_at = %v", d.EndSpainAt)
	}
	if d.EndGlobalAt == nil || *d.EndGlobalAt != expectedRFCTime(1720000000000) {
		t.Fatalf("end_global_at = %v", d.EndGlobalAt)
	}

	info := res.Information
	if info.TitleSpanish != "Título español del ensayo" || info.ScientificTitleEnglish != "Scientific title EN" {
		t.Fatalf("unexpected information titles: %+v", info)
	}
	if info.SummarySpanish != "Resumen ES" || info.RareDisease != "NO" {
		t.Fatalf("unexpected summary/rare: %+v", info)
	}
	if info.IndicationPublicSpanish != "Indicación pública ES" || info.IndicationScientificSpanish != "" {
		t.Fatalf("unexpected indications: %+v", info)
	}
	if info.MainObjectiveSpanish != "Objetivo principal ES" || info.PrimaryTimepointsEnglish != "Primary timepoint EN" {
		t.Fatalf("unexpected objectives: %+v", info)
	}
	if info.SecondaryVariablesSpanish != "Variable secundaria ES" || info.InclusionCriteriaEnglish != "Inclusion criteria EN" || info.ExclusionCriteriaSpanish != "Criterios exclusión ES" {
		t.Fatalf("unexpected criteria: %+v", info)
	}

	sp := res.Sponsor
	if sp.StudyID == nil || *sp.StudyID != 28244 || sp.Name != "Genmab A/S" {
		t.Fatalf("unexpected sponsor: %+v", sp)
	}
	if sp.Funder != nil || sp.CountrySpanish == nil || *sp.CountrySpanish != "Denmark" || sp.CountryEnglish == nil || *sp.CountryEnglish != "Country is not provided" {
		t.Fatalf("unexpected sponsor country: %+v", sp)
	}
	if sp.SponsorTypeCode == nil || *sp.SponsorTypeCode != 999999000410 || sp.Email == nil || *sp.Email != "clinicaltrials@genmab.com" {
		t.Fatalf("unexpected sponsor type/email: %+v", sp)
	}

	if len(res.Drugs) != 2 {
		t.Fatalf("drugs len = %d", len(res.Drugs))
	}
	d0 := res.Drugs[0]
	if !d0.Experimental || d0.RoleCode == nil || *d0.RoleCode != 1 {
		t.Fatalf("first drug should be experimental: %+v", d0)
	}
	if d0.Name != "HuMax-TF-ADC" || d0.NameAlt != "HuMax-TF-ADC" || d0.Code == nil || *d0.Code != "PRD952264" {
		t.Fatalf("unexpected first drug naming: %+v", d0)
	}
	if d0.AuthorizationNumber != nil || len(d0.ActiveSubstances) != 0 {
		t.Fatalf("unexpected first drug extras: %+v", d0)
	}
	if d0.Orphan == nil || *d0.Orphan || d0.FormSpanish == nil || *d0.FormSpanish != "Not indicated" || d0.FormEnglish == nil || *d0.FormEnglish != "No Indicado" {
		t.Fatalf("unexpected first drug flags/forms: %+v", d0)
	}
	if d0.InterventionID == nil || *d0.InterventionID != 83130 || d0.FormCodeID == nil || *d0.FormCodeID != 612 {
		t.Fatalf("unexpected first drug ids: %+v", d0)
	}
	d1 := res.Drugs[1]
	if d1.Experimental || d1.Name != "Lenvatinib" || len(d1.ActiveSubstances) != 1 || d1.ActiveSubstances[0] != "LENVATINIB MESILATE" {
		t.Fatalf("unexpected second drug: %+v", d1)
	}
	if d1.Orphan == nil || !*d1.Orphan || d1.FormSpanish == nil || *d1.FormSpanish != "Cápsula dura" || d1.FormEnglish == nil || *d1.FormEnglish != "Capsule; hard" {
		t.Fatalf("unexpected second drug flags/forms: %+v", d1)
	}

	if len(res.Phases) != 2 || res.Phases[0] != "reec.fase.uno" || res.Phases[1] != "reec.fase.dos" {
		t.Fatalf("phases = %v", res.Phases)
	}

	if len(res.Sites) != 2 {
		t.Fatalf("sites len = %d", len(res.Sites))
	}
	s0 := res.Sites[0]
	if s0.Name != "HOSPITAL CLINICO UNIVERSITARIO VIRGEN DE LA ARRIXACA" || s0.City != "Murcia" || s0.Province != "MURCIA" {
		t.Fatalf("unexpected site: %+v", s0)
	}
	if s0.AutonomousCommunity != "MURCIA, REGIÓN DE" || s0.SiteID == nil || *s0.SiteID != 96026 || s0.OrganisationID == nil || *s0.OrganisationID != "ORG-100031138" {
		t.Fatalf("unexpected site ids: %+v", s0)
	}
	if s0.Department != "Oncology" || s0.PrincipalInvestigator != "Jeronimo Martinez Garcia" {
		t.Fatalf("unexpected site staff: %+v", s0)
	}
	if s0.StatusCode == nil || *s0.StatusCode != 2 || s0.Active == nil || !*s0.Active {
		t.Fatalf("unexpected site status: %+v", s0)
	}
	if s0.ActivatedAt == nil || *s0.ActivatedAt != expectedRFCTime(1669935600000) {
		t.Fatalf("activated_at = %v", s0.ActivatedAt)
	}
	if s0.ClosedAt == nil || *s0.ClosedAt != expectedRFCTime(1734390000000) {
		t.Fatalf("closed_at = %v", s0.ClosedAt)
	}
	if s0.DeletedAt != nil || s0.DeactivatedAt == nil || *s0.DeactivatedAt != expectedRFCTime(1655935200000) {
		t.Fatalf("unexpected site dates: %+v", s0)
	}

	if len(res.EthicsCommittees) != 1 {
		t.Fatalf("committees len = %d", len(res.EthicsCommittees))
	}
	c0 := res.EthicsCommittees[0]
	if c0.CommitteeID == nil || *c0.CommitteeID != 107 || c0.Name != "CEIm Hospital Universitario 12 de Octubre" {
		t.Fatalf("unexpected committee: %+v", c0)
	}
	if c0.Email != "ceic@h12o.es" || c0.Province != "MADRID" || c0.AutonomousCommunity != "MADRID" {
		t.Fatalf("unexpected committee details: %+v", c0)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bootstrapHits != 1 || m.detailPageHits != 1 {
		t.Fatalf("bootstrap=%d detailPage=%d", m.bootstrapHits, m.detailPageHits)
	}
	if len(m.sessions) != 1 {
		t.Fatalf("sessions = %d", len(m.sessions))
	}
	for ep, n := range m.sessions["sess-1"] {
		if n != 1 {
			t.Fatalf("endpoint %s hit %d times", ep, n)
		}
	}
	if len(m.sessions["sess-1"]) != 7 {
		t.Fatalf("expected all 7 detail endpoints, got %v", m.sessions["sess-1"])
	}
	if m.multiCookieSeen {
		t.Fatal("detail requests carried more than one cookie")
	}
	if client.httpClient.Jar != nil {
		t.Fatal("base client must not retain a cookie jar")
	}
}

func TestGetStudyErrorsAndRedirectAllowlist(t *testing.T) {
	m, srv := newStudyMockServer(t)
	defer srv.Close()

	newClient := func() *Client {
		return NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow))
	}

	t.Run("invalid EUCT validated pre-I/O", func(t *testing.T) {
		m.mu.Lock()
		before := m.bootstrapHits
		m.mu.Unlock()
		for _, bad := range []string{"", "abc", "2023-12345-68-00", "2023-508832-68-00\u202e"} {
			_, err := newClient().GetStudy(context.Background(), bad)
			if err == nil {
				t.Fatalf("expected error for %q", bad)
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("expected ValidationError for %q, got %T: %v", bad, err, err)
			}
		}
		m.mu.Lock()
		after := m.bootstrapHits
		m.mu.Unlock()
		if after != before {
			t.Fatalf("invalid EUCT hit upstream: before=%d after=%d", before, after)
		}
	})

	t.Run("unknown study redirect to web.html maps to NotFoundError", func(t *testing.T) {
		_, err := newClient().GetStudy(context.Background(), "2020-000001-00")
		if err == nil {
			t.Fatal("expected NotFoundError")
		}
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("cross-origin redirect rejected", func(t *testing.T) {
		_, err := newClient().GetStudy(context.Background(), "2021-000001-00")
		if err == nil {
			t.Fatal("expected error")
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) || !strings.Contains(ue.Message, "cross-origin") {
			t.Fatalf("expected cross-origin UpstreamError, got %T: %v", err, err)
		}
	})

	t.Run("unexpected same-origin redirect rejected", func(t *testing.T) {
		_, err := newClient().GetStudy(context.Background(), "2022-000001-00")
		if err == nil {
			t.Fatal("expected error")
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) || !strings.Contains(ue.Message, "allowlisted") {
			t.Fatalf("expected allowlist UpstreamError, got %T: %v", err, err)
		}
	})

	t.Run("missing session cookie fails closed", func(t *testing.T) {
		_, err := newClient().GetStudy(context.Background(), "2024-000001-00")
		if err == nil {
			t.Fatal("expected error")
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) || !strings.Contains(ue.Message, "session cookie") {
			t.Fatalf("expected missing-cookie UpstreamError, got %T: %v", err, err)
		}
	})

	t.Run("detail failure redacts cookie and does not retry", func(t *testing.T) {
		_, err := newClient().GetStudy(context.Background(), "2025-000001-00")
		if err == nil {
			t.Fatal("expected error")
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != http.StatusInternalServerError {
			t.Fatalf("expected UpstreamError 500, got %T: %v", err, err)
		}
		if strings.Contains(err.Error(), "sess-") || strings.Contains(strings.ToLower(err.Error()), "jsessionid") {
			t.Fatalf("error leaked session cookie: %v", err)
		}
		// Exactly one identification attempt: 500 is never retried.
		m.mu.Lock()
		defer m.mu.Unlock()
		var matchingSessions int
		for sid, eps := range m.sessions {
			if m.sessionEUCT[sid] == "2025-000001-00" {
				matchingSessions++
				if eps["getDetailIdentifiacionByIdEstudio"] != 1 {
					t.Fatalf("detail 500 retried unexpectedly: %v", eps)
				}
			}
		}
		if matchingSessions != 1 {
			t.Fatalf("expected 1 session for 2025 study, got %d", matchingSessions)
		}
	})

	t.Run("response identifier mismatch rejected", func(t *testing.T) {
		_, err := newClient().GetStudy(context.Background(), "2026-000001-00")
		if err == nil {
			t.Fatal("expected error")
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) || !strings.Contains(ue.Message, "identifier mismatch") {
			t.Fatalf("expected mismatch UpstreamError, got %T: %v", err, err)
		}
	})
}

func TestGetStudyEphemeralSessionsSequentialAndConcurrent(t *testing.T) {
	m, srv := newStudyMockServer(t)
	defer srv.Close()
	client := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow))

	// Two sequential calls create and discard separate ephemeral sessions.
	for i := 0; i < 2; i++ {
		if _, err := client.GetStudy(context.Background(), defaultStudyEUCT); err != nil {
			t.Fatalf("sequential GetStudy %d: %v", i, err)
		}
	}
	m.mu.Lock()
	if len(m.sessions) != 2 {
		t.Fatalf("sequential sessions = %d, want 2", len(m.sessions))
	}
	sids := make([]string, 0, len(m.sessions))
	for sid := range m.sessions {
		sids = append(sids, sid)
	}
	m.mu.Unlock()
	if sids[0] == sids[1] {
		t.Fatalf("sequential calls reused session %q", sids[0])
	}

	// Concurrent calls must never share a cookie jar.
	const workers = 6
	before := len(m.detailCookies)
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := client.GetStudy(context.Background(), defaultStudyEUCT); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent GetStudy: %v", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sessions) != 2+workers {
		t.Fatalf("total sessions = %d, want %d", len(m.sessions), 2+workers)
	}
	for sid, eps := range m.sessions {
		if len(eps) != 7 {
			t.Fatalf("session %s hit %d endpoints, want 7: %v", sid, len(eps), eps)
		}
		for ep, n := range eps {
			if n != 1 {
				t.Fatalf("session %s endpoint %s hit %d times", sid, ep, n)
			}
		}
	}
	if m.multiCookieSeen {
		t.Fatal("a detail request carried multiple cookies")
	}
	// Every cookie observed after the sequential calls must belong to exactly one session.
	seen := map[string]int{}
	for _, c := range m.detailCookies[before:] {
		seen[c]++
	}
	if len(seen) != workers {
		t.Fatalf("concurrent calls used %d distinct cookies, want %d", len(seen), workers)
	}
	for c, n := range seen {
		if strings.Contains(c, ";") {
			t.Fatalf("cookie header combined multiple cookies: %q", c)
		}
		if n != 7 {
			t.Fatalf("cookie %q used %d times, want 7", c, n)
		}
	}
}
