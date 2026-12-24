package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/AbrahamCete/reec-cli/internal/reec"
)

// sanitizeText removes ANSI escape sequences (CSI/OSC/ESC), ASCII/C1 control chars,
// Unicode BiDi overrides/isolates/marks, and Unicode line/paragraph separators.
func sanitizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 0x1b {
			if i+1 < len(runes) {
				next := runes[i+1]
				if next == '[' {
					i += 2
					for i < len(runes) && (runes[i] < 0x40 || runes[i] > 0x7e) {
						i++
					}
					continue
				}
				if next == ']' {
					i += 2
					for i < len(runes) {
						if runes[i] == 0x07 {
							break
						}
						if runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
							i++
							break
						}
						i++
					}
					continue
				}
				i++
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			if r == '\t' || r == '\n' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		if r == 0x061c || r == 0x200e || r == 0x200f ||
			(r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) ||
			r == 0x2028 || r == 0x2029 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// writeContext writes data to w while honoring ctx cancellation so a CLI command
// blocked on an unread stdout/stderr pipe terminates promptly on SIGTERM/SIGINT.
func writeContext(ctx context.Context, w io.Writer, data []byte) error {
	if ctx == nil || ctx.Done() == nil {
		_, err := w.Write(data)
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := w.Write(data)
		errCh <- err
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func writeJSON(ctx context.Context, w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return writeContext(ctx, w, escapeJSONDisplayControls(buf.Bytes()))
}

func fallbackDash(s string) string {
	c := sanitizeText(strings.TrimSpace(s))
	if c == "" {
		return "-"
	}
	return c
}

// upstreamLabels translates the REec dictionary keys shown by --human, using the registry's
// own English wording. JSON output keeps the raw keys.
var upstreamLabels = map[string]string{
	"reec.dicc.reclut.activo":       "Active",
	"reec.dicc.reclut.finalizado":   "Finished",
	"reec.dicc.reclut.finrecluta":   "End of recruitment",
	"reec.dicc.reclut.interrumpido": "Halted",
	"reec.dicc.reclut.noiniciado":   "Not initiated",
	"reec.dicc.reclut.prematuro":    "Premature end",
	"reec.dicc.reclut.reclutando":   "Recruiting",
	"reec.fase.uno":                 "Phase I",
	"reec.fase.dos":                 "Phase II",
	"reec.fase.tres":                "Phase III",
	"reec.fase.cuatro":              "Phase IV",
}

// upstreamLabel returns the label for a dictionary key, or the key itself when it is unknown.
func upstreamLabel(key string) string {
	if label, ok := upstreamLabels[strings.TrimSpace(key)]; ok {
		return label
	}
	return fallbackDash(key)
}

func writeSourceFooter(buf *bytes.Buffer, src reec.Source, loopback bool) {
	if loopback {
		fmt.Fprintln(buf, "Note: Using local loopback override (REEC_BASE_URL).")
	}
	fmt.Fprintf(buf, "Source: %s — %s — %s\n", sanitizeText(src.Provider), sanitizeText(src.Registry), sanitizeText(src.URL))
	fmt.Fprintf(buf, "Legal notice: %s\n", sanitizeText(src.LegalNotice))
	if src.Attribution != "" {
		fmt.Fprintf(buf, "Attribution: %s\n", sanitizeText(src.Attribution))
	}
}

func renderCountHuman(ctx context.Context, w io.Writer, res *reec.CountResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "REec clinical trials registered in Spain: %d\n", res.Count)
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	writeSourceFooter(&buf, res.Source, res.LoopbackOverride)
	return writeContext(ctx, w, buf.Bytes())
}

func renderSearchHuman(ctx context.Context, w io.Writer, res *reec.SearchResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "REec search %q: showing %d of %d results (offset %d, limit %d, has_more=%t)\n",
		sanitizeText(res.Query), res.Returned, res.TotalResults, res.Offset, res.Limit, res.HasMore)
	if res.QueryCorrected {
		fmt.Fprintf(&buf, "Query corrected upstream: searched %q instead\n", sanitizeText(res.ExecutedQuery))
	}
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.Trials) == 0 {
		fmt.Fprintln(&buf, "No clinical trials match this query in the requested page.")
		writeSourceFooter(&buf, res.Source, res.LoopbackOverride)
		return writeContext(ctx, w, buf.Bytes())
	}
	for _, t := range res.Trials {
		fmt.Fprintf(&buf, "#%d  %s  [%s]  %s\n",
			t.Rank,
			fallbackDash(t.EUCT),
			fallbackDash(t.Relevance),
			fallbackDash(t.Title),
		)
		if strings.TrimSpace(t.Indication) != "" {
			fmt.Fprintf(&buf, "    Indication: %s\n", fallbackDash(t.Indication))
		}
	}
	writeSourceFooter(&buf, res.Source, res.LoopbackOverride)
	return writeContext(ctx, w, buf.Bytes())
}

func renderStudyHuman(ctx context.Context, w io.Writer, res *reec.StudyResult) error {
	var buf bytes.Buffer
	title := res.Identification.TitleSpanish
	if strings.TrimSpace(title) == "" {
		title = res.Identification.TitleEnglish
	}
	idPart := ""
	if res.ID != nil {
		idPart = fmt.Sprintf(" (REec ID %d)", *res.ID)
	}
	fmt.Fprintf(&buf, "Study %s%s — %s\n", fallbackDash(res.EUCT), idPart, fallbackDash(title))
	fmt.Fprintf(&buf, "Recruitment status: %s\n", upstreamLabel(res.Identification.RecruitmentStatus))
	if res.Identification.ProtocolCode != nil {
		fmt.Fprintf(&buf, "Protocol code: %s\n", fallbackDash(*res.Identification.ProtocolCode))
	}
	if len(res.Identification.TherapeuticAreasSpanish) > 0 {
		fmt.Fprintf(&buf, "Therapeutic areas: %s\n", sanitizeText(strings.Join(res.Identification.TherapeuticAreasSpanish, "; ")))
	}
	if res.Sponsor.Name != "" {
		country := ""
		if res.Sponsor.CountrySpanish != nil {
			country = fallbackDash(*res.Sponsor.CountrySpanish)
		} else if res.Sponsor.CountryEnglish != nil {
			country = fallbackDash(*res.Sponsor.CountryEnglish)
		}
		fmt.Fprintf(&buf, "Sponsor: %s (%s)\n", fallbackDash(res.Sponsor.Name), country)
	}
	if len(res.Phases) > 0 {
		phases := make([]string, 0, len(res.Phases))
		for _, p := range res.Phases {
			phases = append(phases, upstreamLabel(p))
		}
		fmt.Fprintf(&buf, "Phases: %s\n", strings.Join(phases, ", "))
	} else {
		fmt.Fprintln(&buf, "Phases: -")
	}
	writeStudyDates(&buf, res.Identification.Dates)
	fmt.Fprintf(&buf, "Drugs (%d):\n", len(res.Drugs))
	for _, d := range res.Drugs {
		role := "role not reported"
		if d.Experimental != nil {
			role = "comparator"
			if *d.Experimental {
				role = "experimental"
			}
		}
		extras := make([]string, 0, 3)
		if len(d.ActiveSubstances) > 0 {
			extras = append(extras, "substances="+strings.Join(d.ActiveSubstances, "|"))
		}
		if d.Route != nil {
			extras = append(extras, "route="+*d.Route)
		}
		if d.Form != nil {
			extras = append(extras, "form="+*d.Form)
		} else if d.FormSpanish != nil {
			extras = append(extras, "form="+*d.FormSpanish)
		}
		line := fmt.Sprintf("  - %s [%s]", fallbackDash(d.Name), role)
		if len(extras) > 0 {
			line += " " + sanitizeText(strings.Join(extras, " "))
		}
		fmt.Fprintln(&buf, line)
	}
	fmt.Fprintf(&buf, "Sites (%d):\n", len(res.Sites))
	for _, s := range res.Sites {
		fmt.Fprintf(&buf, "  - %s — %s, %s [%s]\n", fallbackDash(s.Name), fallbackDash(s.City), fallbackDash(s.Province), siteStatusText(s))
	}
	fmt.Fprintf(&buf, "Ethics committees (%d):\n", len(res.EthicsCommittees))
	for _, c := range res.EthicsCommittees {
		fmt.Fprintf(&buf, "  - %s — %s\n", fallbackDash(c.Name), fallbackDash(c.City))
	}
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	writeSourceFooter(&buf, res.Source, res.LoopbackOverride)
	return writeContext(ctx, w, buf.Bytes())
}

// writeStudyDates prints every reported milestone. The last update always appears because the
// AEMPS legal notice obliges reusers to cite it.
func writeStudyDates(buf *bytes.Buffer, d reec.StudyDates) {
	updated := "not reported"
	if d.UpdatedAt != nil {
		updated = fallbackDash(*d.UpdatedAt)
	}
	fmt.Fprintf(buf, "Last updated in REec: %s\n", updated)
	fmt.Fprintln(buf, "Dates:")
	reported := false
	for _, item := range []struct {
		label  string
		date   *string
		reason *string
	}{
		{"Authorized", d.AuthorizedAt, nil},
		{"Start", d.StartAt, nil},
		{"First patient", d.FirstPatientAt, nil},
		{"Recruitment end", d.RecruitmentEndAt, nil},
		{"Interrupted", d.InterruptedAt, firstText(d.InterruptionReasonSpanish, d.InterruptionReasonEnglish)},
		{"Restarted", d.RestartedAt, firstText(d.RestartReasonSpanish, d.RestartReasonEnglish)},
		{"Premature end in Spain", d.PrematureEndSpainAt, firstText(d.PrematureEndSpainReasonES, d.PrematureEndSpainReasonEN)},
		{"Premature global end", d.PrematureEndGlobalAt, firstText(d.PrematureEndGlobalReasonES, d.PrematureEndGlobalReasonEN)},
		{"End in Spain", d.EndSpainAt, nil},
		{"Global end", d.EndGlobalAt, nil},
	} {
		if item.date == nil {
			continue
		}
		reported = true
		fmt.Fprintf(buf, "  - %s: %s", item.label, fallbackDash(*item.date))
		if item.reason != nil {
			fmt.Fprintf(buf, " (%s)", fallbackDash(*item.reason))
		}
		fmt.Fprintln(buf)
	}
	if !reported {
		fmt.Fprintln(buf, "  - none reported")
	}
}

// firstText returns the first candidate with visible text, or nil.
func firstText(candidates ...*string) *string {
	for _, s := range candidates {
		if s != nil && strings.TrimSpace(*s) != "" {
			return s
		}
	}
	return nil
}

// siteStatusText renders a site state with the date it took effect, when reported.
func siteStatusText(s reec.StudySite) string {
	text := fallbackDash(s.Status)
	var since *string
	switch s.Status {
	case reec.SiteInactive:
		since = s.DeactivatedAt
	case reec.SiteActive:
		since = s.ActivatedAt
	case reec.SiteClosed:
		since = s.ClosedAt
	}
	if since != nil {
		text += " since " + fallbackDash(*since)
	}
	if s.Listed != nil && !*s.Listed {
		text += ", deleted from the study"
	}
	return text
}

func renderFilterPreview(buf *bytes.Buffer, title string, entries []reec.FilterEntry) {
	const preview = 10
	fmt.Fprintf(buf, "%s (%d):\n", title, len(entries))
	for i, e := range entries {
		if i >= preview {
			fmt.Fprintf(buf, "  ... showing first %d of %d (use JSON output for the full catalog)\n", preview, len(entries))
			break
		}
		if e.Code != "" {
			fmt.Fprintf(buf, "  - %s %s — %s\n", fallbackDash(e.ID), fallbackDash(e.Code), fallbackDash(e.Name))
		} else {
			fmt.Fprintf(buf, "  - %s — %s\n", fallbackDash(e.ID), fallbackDash(e.Name))
		}
	}
}

func renderFiltersHuman(ctx context.Context, w io.Writer, res *reec.FiltersResult) error {
	var buf bytes.Buffer
	fmt.Fprintln(&buf, "REec official filter catalogs")
	for _, cat := range []struct {
		title   string
		entries []reec.FilterEntry
	}{
		{"Autonomous Communities (CCAA)", res.CCAA},
		{"Therapeutic areas", res.TherapeuticAreas},
		{"ATC codes", res.ATCCodes},
		{"Hospitals", res.Hospitals},
	} {
		// nil means the catalog was not requested; an empty one is still shown with 0 entries.
		if cat.entries != nil {
			renderFilterPreview(&buf, cat.title, cat.entries)
		}
	}
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	writeSourceFooter(&buf, res.Source, res.LoopbackOverride)
	return writeContext(ctx, w, buf.Bytes())
}
