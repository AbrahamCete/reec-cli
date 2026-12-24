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

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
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
		if res.Counts.CCAA < 19 {
			t.Fatalf("expected at least 19 CCAA, got %d", res.Counts.CCAA)
		}
		if res.Counts.TherapeuticAreas == 0 || res.Counts.ATCCodes < 100 || res.Counts.Hospitals == 0 {
			t.Fatalf("unexpected filter counts: %+v", res.Counts)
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
