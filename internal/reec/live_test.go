package reec

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLiveREecEndpoints(t *testing.T) {
	if os.Getenv("REEC_LIVE") != "1" {
		t.Skip("set REEC_LIVE=1 to run live integration tests against reec.aemps.es")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c := NewClient()

	t.Run("count", func(t *testing.T) {
		res, err := c.Count(ctx)
		if err != nil {
			t.Fatalf("Count live failed: %v", err)
		}
		if res.Count < 10000 {
			t.Fatalf("expected more than 10000 registered trials, got %d", res.Count)
		}
		if res.Source.LegalNotice != LegalNoticeURL {
			t.Fatalf("unexpected source: %+v", res.Source)
		}
	})

	t.Run("search melanoma with local pagination", func(t *testing.T) {
		res, err := c.Search(ctx, "melanoma", 5, 0)
		if err != nil {
			t.Fatalf("Search live failed: %v", err)
		}
		if res.TotalResults < 1000 {
			t.Fatalf("expected at least 1000 melanoma trials, got %d", res.TotalResults)
		}
		if res.Returned != 5 || len(res.Trials) != 5 || !res.HasMore {
			t.Fatalf("unexpected first page: total=%d returned=%d has_more=%v", res.TotalResults, res.Returned, res.HasMore)
		}
		if res.Trials[0].EUCT == "" || res.Trials[0].Title == "" {
			t.Fatalf("unexpected first trial: %+v", res.Trials[0])
		}
		page2, err := c.Search(ctx, "melanoma", 5, 5)
		if err != nil {
			t.Fatalf("Search page 2 live failed: %v", err)
		}
		if page2.Returned != 5 || page2.Trials[0].EUCT == res.Trials[0].EUCT {
			t.Fatalf("pagination did not advance: first=%q second=%q", res.Trials[0].EUCT, page2.Trials[0].EUCT)
		}
	})

	t.Run("study 2023-508832-68-00 full details", func(t *testing.T) {
		res, err := c.GetStudy(ctx, "2023-508832-68-00")
		if err != nil {
			t.Fatalf("GetStudy live failed: %v", err)
		}
		if res.EUCT != "2023-508832-68-00" || res.ID == nil || *res.ID <= 0 {
			t.Fatalf("unexpected identity: euct=%q id=%v", res.EUCT, res.ID)
		}
		title := strings.ToLower(res.Identification.TitleSpanish + " " + res.Identification.TitleEnglish)
		if !strings.Contains(title, "tisotumab") {
			t.Fatalf("expected tisotumab in study title, got %q", title)
		}
		if res.Sponsor.Name == "" {
			t.Fatal("expected non-empty sponsor name")
		}
		if len(res.Drugs) == 0 {
			t.Fatal("expected at least one drug")
		}
		if len(res.Phases) == 0 {
			t.Fatal("expected at least one phase")
		}
		if len(res.Sites) == 0 {
			t.Fatal("expected at least one site")
		}
		if len(res.EthicsCommittees) == 0 {
			t.Fatal("expected at least one ethics committee")
		}
		if res.Information.MainObjectiveSpanish == "" && res.Information.MainObjectiveEnglish == "" {
			t.Fatal("expected study information objectives")
		}
	})

	t.Run("filters official catalogs", func(t *testing.T) {
		res, err := c.Filters(ctx)
		if err != nil {
			t.Fatalf("Filters live failed: %v", err)
		}
		if len(res.CCAA) < 19 {
			t.Fatalf("expected at least 19 CCAA, got %d", len(res.CCAA))
		}
		if len(res.TherapeuticAreas) == 0 || len(res.ATCCodes) < 100 || len(res.Hospitals) == 0 {
			t.Fatalf("unexpected filter counts: %s", mustJSON(t, res.Counts))
		}
		foundMadrid := false
		for _, e := range res.CCAA {
			if strings.Contains(strings.ToUpper(e.Name), "MADRID") {
				foundMadrid = true
				break
			}
		}
		if !foundMadrid {
			t.Fatal("expected MADRID in CCAA catalog")
		}
	})
}

func TestLiveStudyNormalization(t *testing.T) {
	if os.Getenv("REEC_LIVE") != "1" {
		t.Skip("set REEC_LIVE=1 to run live integration tests against reec.aemps.es")
	}
	c := NewClient()
	study := func(t *testing.T, euct string) *StudyResult {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		res, err := c.GetStudy(ctx, euct)
		if err != nil {
			t.Fatalf("GetStudy(%s): %v", euct, err)
		}
		if len(res.Warnings) != 0 {
			t.Errorf("%s: unexpected warnings %q", euct, res.Warnings)
		}
		return res
	}

	for _, euct := range []string{"2011-005189-39", "2022-501426-38-00"} {
		t.Run("no ethics committee recorded "+euct, func(t *testing.T) {
			res := study(t, euct)
			if res.EthicsCommittees == nil || len(res.EthicsCommittees) != 0 {
				t.Errorf("ethics_committees = %#v, want non-nil empty", res.EthicsCommittees)
			}
			if len(res.Drugs) == 0 || len(res.Sites) == 0 || res.Sponsor.Name == "" {
				t.Errorf("sections lost: drugs=%d sites=%d sponsor=%q", len(res.Drugs), len(res.Sites), res.Sponsor.Name)
			}
		})
	}
	t.Run("Madrid dates and CTIS route and form 2025-520566-22-00", func(t *testing.T) {
		res := study(t, "2025-520566-22-00")
		if d := res.Identification.Dates.AuthorizedAt; d == nil || *d != "2025-10-27" {
			t.Errorf("authorized_at = %s, want 2025-10-27", mustJSON(t, d))
		}
		if u := res.Identification.Dates.UpdatedAt; u == nil {
			t.Error("updated_at is missing")
		} else if _, err := time.Parse(time.RFC3339, *u); err != nil || strings.HasSuffix(*u, "Z") {
			t.Errorf("updated_at = %q, want RFC3339 with a Madrid offset", *u)
		}
		found := false
		for _, d := range res.Drugs {
			if d.FormSpanish != nil || d.FormEnglish != nil {
				t.Errorf("placeholder form published: %s", mustJSON(t, d))
			}
			found = found || (d.Route != nil && *d.Route == "ORAL" && d.Form != nil && *d.Form == "FILM-COATED TABLET")
		}
		if !found {
			t.Errorf("no ORAL / FILM-COATED TABLET drug: %s", mustJSON(t, res.Drugs))
		}
	})
	t.Run("closed site 2016-001448-21", func(t *testing.T) {
		for _, s := range study(t, "2016-001448-21").Sites {
			if s.SiteID != nil && *s.SiteID == 21248 {
				if s.Status != SiteClosed || s.ClosedAt == nil || *s.ClosedAt != "2019-06-05" {
					t.Errorf("site = %s, want closed on 2019-06-05", mustJSON(t, s))
				}
				return
			}
		}
		t.Error("site 21248 not found")
	})
	t.Run("query correction", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		literal, err := c.Search(ctx, "cáncer de mama", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		corrected, err := c.SearchWithOptions(ctx, "cáncer de mama", SearchOptions{Limit: 1, CorrectQuery: true})
		if err != nil {
			t.Fatal(err)
		}
		if literal.QueryCorrected || literal.ExecutedQuery != "cáncer de mama" {
			t.Errorf("literal search was rewritten: %+v", literal)
		}
		if !corrected.QueryCorrected || corrected.Query != "cáncer de mama" || corrected.TotalResults <= literal.TotalResults {
			t.Errorf("corrected=%v executed=%q total=%d, literal total=%d", corrected.QueryCorrected, corrected.ExecutedQuery, corrected.TotalResults, literal.TotalResults)
		}
	})
}
