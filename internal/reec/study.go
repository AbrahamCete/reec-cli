package reec

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
)

// GetStudy fetches one full study record. It creates an ephemeral in-memory cookie jar
// strictly scoped to this single call and same-origin host, follows only the allowlisted
// /reec/estudio/<euct> -> /reec/public/detail.html redirect, and then queries the
// cookie-bound detail endpoints.
func (c *Client) GetStudy(ctx context.Context, rawEUCT string) (*StudyResult, error) {
	euct, err := ValidateEUCT(rawEUCT)
	if err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultStudyTimeout)
	defer cancel()

	studyPath := "/reec/estudio/" + euct
	hc, err := c.newStudyHTTPClient(studyPath)
	if err != nil {
		return nil, &UpstreamError{Message: "failed to initialize ephemeral study session"}
	}

	boot, err := c.request(ctx, hc, http.MethodGet, studyPath, nil, "", "text/html", "study bootstrap")
	if err != nil {
		var ue *UpstreamError
		if errors.Is(err, errStudyNotFoundRedirect) || (errors.As(err, &ue) && ue.notFoundPath == studyPath) {
			return nil, &NotFoundError{Message: fmt.Sprintf("study %s not found in REec", euct)}
		}
		return nil, err
	}
	if boot.FinalPath != "/reec/public/detail.html" {
		return nil, &UpstreamError{Message: "upstream study session did not complete the expected detail redirect"}
	}
	baseU, err := url.Parse(c.baseURL)
	if err != nil || baseU == nil {
		return nil, &UpstreamError{Message: "invalid upstream base URL for study session"}
	}
	if len(hc.Jar.Cookies(baseU)) == 0 {
		return nil, &UpstreamError{Message: "upstream study session did not establish an ephemeral session cookie"}
	}

	const formType = "application/x-www-form-urlencoded"
	fetchDetail := func(endpoint, label string) ([]byte, error) {
		res, err := c.request(ctx, hc, http.MethodPost, "/reec/detalle/"+endpoint, nil, formType, "application/json, text/plain", label)
		if err != nil {
			return nil, err
		}
		return res.Body, nil
	}

	identRaw, err := fetchDetail("getDetailIdentifiacionByIdEstudio", "study identification")
	if err != nil {
		return nil, err
	}
	infoRaw, err := fetchDetail("getDetailInformacionByIdEstudio", "study information")
	if err != nil {
		return nil, err
	}
	orgRaw, err := fetchDetail("getDetailOrganismoByIdEstudio", "study sponsor")
	if err != nil {
		return nil, err
	}
	medRaw, err := fetchDetail("getDetailMedicamentosIdEstudio", "study drugs")
	if err != nil {
		return nil, err
	}
	fasesRaw, err := fetchDetail("getDetailFasesByIdEstudio", "study phases")
	if err != nil {
		return nil, err
	}
	centrosRaw, err := fetchDetail("getDetailCentroByIdEstudio", "study sites")
	if err != nil {
		return nil, err
	}
	ceimRaw, err := fetchDetail("getDetailCeimByIdEstudio", "study ethics committees")
	if err != nil {
		return nil, err
	}

	check := &sectionChecker{}
	for _, section := range []struct {
		label string
		raw   []byte
	}{
		{"study identification", identRaw},
		{"study information", infoRaw},
		{"study sponsor", orgRaw},
		{"study drugs", medRaw},
		{"study sites", centrosRaw},
		{"study ethics committees", ceimRaw},
	} {
		check.warnings = append(check.warnings, encodingWarnings(section.label, section.raw)...)
	}

	ident, studyID, err := parseStudyIdentification(identRaw, check)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(ident.EUCT, euct) {
		return nil, &UpstreamError{Message: fmt.Sprintf("study response identifier mismatch for requested EUCT %s", euct)}
	}
	info, err := parseStudyInformation(infoRaw, check)
	if err != nil {
		return nil, err
	}
	sponsor, err := parseStudySponsor(orgRaw, check)
	if err != nil {
		return nil, err
	}
	drugs, err := parseStudyDrugs(medRaw, check)
	if err != nil {
		return nil, err
	}
	phases, err := parseStudyPhases(fasesRaw)
	if err != nil {
		return nil, err
	}
	sites, err := parseStudySites(centrosRaw, check)
	if err != nil {
		return nil, err
	}
	committees, err := parseStudyEthicsCommittees(ceimRaw, check)
	if err != nil {
		return nil, err
	}

	return &StudyResult{
		EUCT:             euct,
		ID:               studyID,
		Identification:   ident,
		Information:      info,
		Sponsor:          sponsor,
		Drugs:            drugs,
		Phases:           phases,
		Sites:            sites,
		EthicsCommittees: committees,
		Source:           DefaultSource(),
		RetrievedAt:      c.nowRFC3339(),
		LoopbackOverride: c.loopbackOnly,
		Warnings:         check.warnings,
	}, nil
}

// Exact widths of the positional rows returned by the REec detail endpoints.
const (
	identificationWidth = 52
	informationWidth    = 30
	sponsorWidth        = 12
	drugWidth           = 16
	siteWidth           = 20
	committeeWidth      = 10
)

// sectionChecker verifies that every detail row has the expected width and belongs to the
// study named by the identification section. The seven sections are otherwise tied together
// only by server-side session state.
type sectionChecker struct {
	studyID  int64
	drifted  map[string]bool
	warnings []string
}

// checkWidth rejects short rows and records one warning per section for appended fields:
// known positions stay readable, but the caller must learn that the schema moved.
func (s *sectionChecker) checkWidth(arr rawArray, label string, want int) error {
	if len(arr) < want {
		return &UpstreamError{Message: fmt.Sprintf("%s row has %d fields (expected %d)", label, len(arr), want)}
	}
	if len(arr) > want && !s.drifted[label] {
		if s.drifted == nil {
			s.drifted = make(map[string]bool)
		}
		s.drifted[label] = true
		s.warnings = append(s.warnings, fmt.Sprintf("%s row has more fields than expected (%d, expected %d); the upstream schema may have changed", label, len(arr), want))
	}
	return nil
}

func (s *sectionChecker) checkRow(arr rawArray, label string, want int) error {
	if err := s.checkWidth(arr, label, want); err != nil {
		return err
	}
	id, err := arr.optInt(0)
	if err != nil || id == nil || *id != s.studyID {
		return &UpstreamError{Message: fmt.Sprintf("%s response does not belong to the requested study", label)}
	}
	return nil
}

func (c *Client) newStudyHTTPClient(studyPath string) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	base := *c.httpClient
	base.Jar = jar
	base.CheckRedirect = makeStudyRedirectChecker(c.baseURL, studyPath)
	return &base, nil
}

func decodeFlatArrayResponse(raw []byte, label string) (rawArray, error) {
	text := strings.TrimSpace(DecodeResponseText(raw))
	if text == "" || text[0] != '[' {
		return nil, &UpstreamError{Message: fmt.Sprintf("%s response was not a JSON array", label)}
	}
	var arr rawArray
	if err := decodeStrictJSON(raw, &arr); err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("invalid %s JSON response: %s", label, RedactSensitive(err.Error()))}
	}
	if len(arr) > 0 {
		first := trimJSONWhitespace(arr[0])
		if len(first) > 0 && first[0] == '[' {
			return nil, &UpstreamError{Message: fmt.Sprintf("%s response had an unexpected nested row shape", label)}
		}
	}
	return arr, nil
}

func parseStudyIdentification(raw []byte, check *sectionChecker) (StudyIdentification, *int64, error) {
	var out StudyIdentification
	arr, err := decodeFlatArrayResponse(raw, "study identification")
	if err != nil {
		return out, nil, err
	}
	if len(arr) == 0 {
		return out, nil, &UpstreamError{Message: "study identification response was empty"}
	}
	if err := check.checkWidth(arr, "study identification", identificationWidth); err != nil {
		return out, nil, err
	}
	if out.RowID, err = arr.optInt(0); err != nil {
		return out, nil, identFieldErr("row_id", err)
	}
	if out.RowID == nil {
		return out, nil, &UpstreamError{Message: "study identification response has no study id"}
	}
	check.studyID = *out.RowID
	if out.REecCode, err = arr.optStr(1); err != nil {
		return out, nil, identFieldErr("reec_code", err)
	}
	if out.RecordType, err = arr.optInt(2); err != nil {
		return out, nil, identFieldErr("record_type", err)
	}
	if out.EUCT, err = arr.str(3); err != nil {
		return out, nil, identFieldErr("euct", err)
	}
	if out.RecruitmentStatus, err = arr.str(4); err != nil {
		return out, nil, identFieldErr("recruitment_status", err)
	}
	if out.TitleSpanish, err = arr.str(5); err != nil {
		return out, nil, identFieldErr("title_es", err)
	}
	if out.TitleEnglish, err = arr.str(6); err != nil {
		return out, nil, identFieldErr("title_en", err)
	}
	if out.TherapeuticAreasSpanish, err = arr.stringsPipe(10); err != nil {
		return out, nil, identFieldErr("therapeutic_areas_es", err)
	}
	if out.TherapeuticAreasEnglish, err = arr.stringsPipe(11); err != nil {
		return out, nil, identFieldErr("therapeutic_areas_en", err)
	}
	if out.SexCode, err = arr.optInt(9); err != nil {
		return out, nil, identFieldErr("sex_code", err)
	}
	if out.IncludesPlacebo, err = arr.optFlag(34); err != nil {
		return out, nil, identFieldErr("includes_placebo", err)
	}
	if out.ProtocolCode, err = arr.optStr(35); err != nil {
		return out, nil, identFieldErr("protocol_code", err)
	}
	if out.Public, err = arr.optFlag(38); err != nil {
		return out, nil, identFieldErr("public", err)
	}
	if out.UnderIntervention, err = arr.optFlag(41); err != nil {
		return out, nil, identFieldErr("under_intervention", err)
	}
	if out.Unicenter, err = arr.optFlag(42); err != nil {
		return out, nil, identFieldErr("unicenter", err)
	}
	if out.MulticenterNational, err = arr.optFlag(43); err != nil {
		return out, nil, identFieldErr("multicenter_national", err)
	}
	if out.MulticenterInternational, err = arr.optFlag(44); err != nil {
		return out, nil, identFieldErr("multicenter_international", err)
	}
	hasLinked, err := arr.optFlag(45)
	if err != nil {
		return out, nil, identFieldErr("linked_euct_flag", err)
	}
	if hasLinked != nil && *hasLinked {
		if out.LinkedEUCT, err = arr.optStr(46); err != nil {
			return out, nil, identFieldErr("linked_euct", err)
		}
	}
	if out.AdvancedTherapy, err = arr.optFlag(47); err != nil {
		return out, nil, identFieldErr("advanced_therapy", err)
	}
	if out.GeneTherapy, err = arr.optFlag(48); err != nil {
		return out, nil, identFieldErr("gene_therapy", err)
	}
	if out.SomaticCellTherapy, err = arr.optFlag(49); err != nil {
		return out, nil, identFieldErr("somatic_cell_therapy", err)
	}
	if out.TissueEngineering, err = arr.optFlag(50); err != nil {
		return out, nil, identFieldErr("tissue_engineering", err)
	}
	if out.HasResults, err = arr.optFlag(51); err != nil {
		return out, nil, identFieldErr("has_results", err)
	}

	d := &out.Dates
	if d.AuthorizedAt, err = arr.civilDate(14); err != nil {
		return out, nil, identFieldErr("dates.authorized_at", err)
	}
	if d.StartAt, err = arr.civilDate(18); err != nil {
		return out, nil, identFieldErr("dates.start_at", err)
	}
	if d.FirstPatientAt, err = arr.civilDate(36); err != nil {
		return out, nil, identFieldErr("dates.first_patient_at", err)
	}
	if d.RecruitmentEndAt, err = arr.civilDate(37); err != nil {
		return out, nil, identFieldErr("dates.recruitment_end_at", err)
	}
	if d.UpdatedAt, err = arr.instant(21); err != nil {
		return out, nil, identFieldErr("dates.updated_at", err)
	}
	if d.InterruptedAt, err = arr.civilDate(22); err != nil {
		return out, nil, identFieldErr("dates.interrupted_at", err)
	}
	if d.InterruptionReasonSpanish, err = arr.optStr(23); err != nil {
		return out, nil, identFieldErr("dates.interruption_reason_es", err)
	}
	if d.InterruptionReasonEnglish, err = arr.optStr(24); err != nil {
		return out, nil, identFieldErr("dates.interruption_reason_en", err)
	}
	if d.RestartedAt, err = arr.civilDate(25); err != nil {
		return out, nil, identFieldErr("dates.restarted_at", err)
	}
	if d.RestartReasonSpanish, err = arr.optStr(32); err != nil {
		return out, nil, identFieldErr("dates.restart_reason_es", err)
	}
	if d.RestartReasonEnglish, err = arr.optStr(33); err != nil {
		return out, nil, identFieldErr("dates.restart_reason_en", err)
	}
	if d.PrematureEndSpainAt, err = arr.civilDate(26); err != nil {
		return out, nil, identFieldErr("dates.premature_end_spain_at", err)
	}
	if d.PrematureEndSpainReasonES, err = arr.optStr(27); err != nil {
		return out, nil, identFieldErr("dates.premature_end_spain_reason_es", err)
	}
	if d.PrematureEndSpainReasonEN, err = arr.optStr(28); err != nil {
		return out, nil, identFieldErr("dates.premature_end_spain_reason_en", err)
	}
	if d.PrematureEndGlobalAt, err = arr.civilDate(29); err != nil {
		return out, nil, identFieldErr("dates.premature_end_global_at", err)
	}
	if d.PrematureEndGlobalReasonES, err = arr.optStr(30); err != nil {
		return out, nil, identFieldErr("dates.premature_end_global_reason_es", err)
	}
	if d.PrematureEndGlobalReasonEN, err = arr.optStr(31); err != nil {
		return out, nil, identFieldErr("dates.premature_end_global_reason_en", err)
	}
	if d.EndSpainAt, err = arr.civilDate(19); err != nil {
		return out, nil, identFieldErr("dates.end_spain_at", err)
	}
	if d.EndGlobalAt, err = arr.civilDate(20); err != nil {
		return out, nil, identFieldErr("dates.end_global_at", err)
	}

	studyID, err := arr.optInt(39)
	if err != nil {
		return out, nil, identFieldErr("id", err)
	}
	return out, studyID, nil
}

func identFieldErr(field string, err error) error {
	return &UpstreamError{Message: fmt.Sprintf("study identification field %s: %s", field, RedactSensitive(err.Error()))}
}

func parseStudyInformation(raw []byte, check *sectionChecker) (StudyInformation, error) {
	var out StudyInformation
	arr, err := decodeFlatArrayResponse(raw, "study information")
	if err != nil {
		return out, err
	}
	if err := check.checkRow(arr, "study information", informationWidth); err != nil {
		return out, err
	}
	type strField struct {
		idx int
		dst *string
	}
	fields := []strField{
		{1, &out.TitleSpanish},
		{2, &out.TitleEnglish},
		{3, &out.ScientificTitleSpanish},
		{4, &out.ScientificTitleEnglish},
		{5, &out.SummarySpanish},
		{6, &out.SummaryEnglish},
		{7, &out.RareDisease},
		{8, &out.IndicationPublicSpanish},
		{9, &out.IndicationPublicEnglish},
		{10, &out.IndicationScientificSpanish},
		{11, &out.IndicationScientificEnglish},
		{12, &out.MainObjectiveSpanish},
		{13, &out.MainObjectiveEnglish},
		{14, &out.PrimaryVariablesSpanish},
		{15, &out.PrimaryVariablesEnglish},
		{16, &out.PrimaryTimepointsSpanish},
		{17, &out.PrimaryTimepointsEnglish},
		{18, &out.SecondaryObjectiveSpanish},
		{19, &out.SecondaryObjectiveEnglish},
		{20, &out.SecondaryVariablesSpanish},
		{21, &out.SecondaryVariablesEnglish},
		{22, &out.SecondaryTimepointsSpanish},
		{23, &out.SecondaryTimepointsEnglish},
		{25, &out.InclusionCriteriaSpanish},
		{26, &out.InclusionCriteriaEnglish},
		{27, &out.ExclusionCriteriaSpanish},
		{28, &out.ExclusionCriteriaEnglish},
	}
	for _, f := range fields {
		s, ferr := arr.str(f.idx)
		if ferr != nil {
			return out, &UpstreamError{Message: fmt.Sprintf("study information field %d: %s", f.idx, RedactSensitive(ferr.Error()))}
		}
		*f.dst = s
	}
	return out, nil
}

func parseStudySponsor(raw []byte, check *sectionChecker) (StudySponsor, error) {
	var out StudySponsor
	arr, err := decodeFlatArrayResponse(raw, "study sponsor")
	if err != nil {
		return out, err
	}
	if len(arr) == 0 {
		return out, nil
	}
	if err := check.checkRow(arr, "study sponsor", sponsorWidth); err != nil {
		return out, err
	}
	if out.StudyID, err = arr.optInt(0); err != nil {
		return out, sponsorErr(err)
	}
	if out.Name, err = arr.str(1); err != nil {
		return out, sponsorErr(err)
	}
	if out.Funder, err = arr.optStr(2); err != nil {
		return out, sponsorErr(err)
	}
	if out.Address, err = arr.optStr(3); err != nil {
		return out, sponsorErr(err)
	}
	if out.ContactName, err = arr.optStr(4); err != nil {
		return out, sponsorErr(err)
	}
	if out.Phone, err = arr.optStr(5); err != nil {
		return out, sponsorErr(err)
	}
	if out.Fax, err = arr.optStr(6); err != nil {
		return out, sponsorErr(err)
	}
	if out.Email, err = arr.optStr(7); err != nil {
		return out, sponsorErr(err)
	}
	if out.CountryID, err = arr.optInt(8); err != nil {
		return out, sponsorErr(err)
	}
	if out.CountrySpanish, err = arr.optStr(9); err != nil {
		return out, sponsorErr(err)
	}
	if out.CountryEnglish, err = arr.optStr(10); err != nil {
		return out, sponsorErr(err)
	}
	if out.SponsorTypeCode, err = arr.optInt(11); err != nil {
		return out, sponsorErr(err)
	}
	return out, nil
}

func sponsorErr(err error) error {
	return &UpstreamError{Message: "study sponsor field: " + RedactSensitive(err.Error())}
}

func parseStudyDrugs(raw []byte, check *sectionChecker) ([]StudyDrug, error) {
	const label = "study drugs"
	rows, err := decodeRowsResponse(raw, label)
	if err != nil {
		return nil, err
	}
	out := make([]StudyDrug, 0, len(rows))
	for i, arr := range rows {
		if err := check.checkRow(arr, label, drugWidth); err != nil {
			return nil, err
		}
		var d StudyDrug
		if d.StudyID, err = arr.optInt(0); err != nil {
			return nil, drugRowErr(i, err)
		}
		if d.RoleCode, err = arr.optInt(1); err != nil {
			return nil, drugRowErr(i, err)
		}
		if d.RoleCode != nil && (*d.RoleCode == 0 || *d.RoleCode == 1) {
			experimental := *d.RoleCode == 1
			d.Experimental = &experimental
		}
		nameES, err := arr.str(2)
		if err != nil {
			return nil, drugRowErr(i, err)
		}
		nameAlt, err := arr.str(3)
		if err != nil {
			return nil, drugRowErr(i, err)
		}
		d.NameAlt = nameAlt
		if strings.TrimSpace(nameES) == "" || strings.EqualFold(strings.TrimSpace(nameES), "NA") {
			d.Name = nameAlt
		} else {
			d.Name = nameES
		}
		if d.Code, err = arr.optStr(4); err != nil {
			return nil, drugRowErr(i, err)
		}
		if d.AuthorizationNumber, err = arr.optStr(5); err != nil {
			return nil, drugRowErr(i, err)
		}
		if d.ActiveSubstances, err = arr.stringsPipe(6); err != nil {
			return nil, drugRowErr(i, err)
		}
		if d.FormCodeID, err = arr.optInt(9); err != nil {
			return nil, drugRowErr(i, err)
		}
		if d.InterventionID, err = arr.optInt(10); err != nil {
			return nil, drugRowErr(i, err)
		}
		if d.Orphan, err = arr.optFlag(11); err != nil {
			return nil, drugRowErr(i, err)
		}
		// CTIS records carry route and form as free text at 12 and 15, with placeholders in
		// the dictionary form fields at 13 and 14; older records use only the dictionary.
		for _, field := range []struct {
			idx int
			dst **string
		}{{12, &d.Route}, {13, &d.FormSpanish}, {14, &d.FormEnglish}, {15, &d.Form}} {
			value, err := arr.optStr(field.idx)
			if err != nil {
				return nil, drugRowErr(i, err)
			}
			*field.dst = dropPlaceholder(value)
		}
		out = append(out, d)
	}
	return out, nil
}

// dropPlaceholder maps the upstream "no value" markers to nil.
func dropPlaceholder(s *string) *string {
	if s == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(*s)) {
	case "", "-", "not indicated", "no indicado":
		return nil
	}
	return s
}

func drugRowErr(index int, err error) error {
	return &UpstreamError{Message: fmt.Sprintf("study drugs row %d field: %s", index, RedactSensitive(err.Error()))}
}

var rePhaseKey = regexp.MustCompile(`^reec\.fase\.[a-z0-9_]+$`)

func parseStudyPhases(raw []byte) ([]string, error) {
	text := strings.TrimSpace(DecodeResponseText(raw))
	out := make([]string, 0)
	if text == "" {
		return out, nil
	}
	for _, part := range strings.Split(text, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !rePhaseKey.MatchString(part) {
			return nil, &UpstreamError{Message: "study phases response contained an unexpected value"}
		}
		out = append(out, part)
	}
	return out, nil
}

// siteStatus maps the REec site state code. An authorized site is inactive until it starts
// recruiting, so an unknown code must fail rather than be presented as any of these.
func siteStatus(code *int64) (string, error) {
	if code != nil {
		switch *code {
		case 0:
			return SiteInactive, nil
		case 1:
			return SiteActive, nil
		case 2:
			return SiteClosed, nil
		}
	}
	return "", errors.New("unknown site state code")
}

func parseStudySites(raw []byte, check *sectionChecker) ([]StudySite, error) {
	const label = "study sites"
	rows, err := decodeRowsResponse(raw, label)
	if err != nil {
		return nil, err
	}
	out := make([]StudySite, 0, len(rows))
	for i, arr := range rows {
		if err := check.checkRow(arr, label, siteWidth); err != nil {
			return nil, err
		}
		var s StudySite
		if s.StudyID, err = arr.optInt(0); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.Name, err = arr.str(1); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.Address, err = arr.str(2); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.City, err = arr.str(3); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.PostalCode, err = arr.str(4); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.Province, err = arr.str(5); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.AutonomousCommunity, err = arr.str(6); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.StatusCode, err = arr.optFlexInt(7); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.Status, err = siteStatus(s.StatusCode); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.OrganisationID, err = arr.optStr(8); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.SiteID, err = arr.optInt(10); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.Department, err = arr.str(11); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.PrincipalInvestigator, err = arr.str(12); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.ActivatedAt, err = arr.civilDate(13); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.Listed, err = arr.optFlag(14); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.ClosedAt, err = arr.civilDate(17); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.DeletedAt, err = arr.civilDate(18); err != nil {
			return nil, siteRowErr(i, err)
		}
		if s.DeactivatedAt, err = arr.civilDate(19); err != nil {
			return nil, siteRowErr(i, err)
		}
		out = append(out, s)
	}
	return out, nil
}

func siteRowErr(index int, err error) error {
	return &UpstreamError{Message: fmt.Sprintf("study sites row %d field: %s", index, RedactSensitive(err.Error()))}
}

func parseStudyEthicsCommittees(raw []byte, check *sectionChecker) ([]StudyEthicsCommittee, error) {
	const label = "study ethics committees"
	// REec answers HTTP 200 with a zero-length body when no committee is recorded.
	if len(raw) == 0 {
		return []StudyEthicsCommittee{}, nil
	}
	rows, err := decodeTopLevelJSONArray(raw, label)
	if err != nil {
		return nil, err
	}
	out := make([]StudyEthicsCommittee, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	first := trimJSONWhitespace(rows[0])
	if len(first) > 0 && first[0] == '[' {
		for i, row := range rows {
			arr, perr := parseRowCandidate(row, label, i)
			if perr != nil {
				return nil, perr
			}
			committee, cerr := parseCommitteeRow(arr, i, check)
			if cerr != nil {
				return nil, cerr
			}
			out = append(out, committee)
		}
		return out, nil
	}
	// Flat single-row shape: [study_id, committee_id, name, ...].
	var flat rawArray
	if uerr := decodeStrictJSON(raw, &flat); uerr != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("invalid %s JSON response: %s", label, RedactSensitive(uerr.Error()))}
	}
	committee, cerr := parseCommitteeRow(flat, 0, check)
	if cerr != nil {
		return nil, cerr
	}
	return append(out, committee), nil
}

func parseCommitteeRow(arr rawArray, index int, check *sectionChecker) (StudyEthicsCommittee, error) {
	var c StudyEthicsCommittee
	err := check.checkRow(arr, "study ethics committees", committeeWidth)
	if err != nil {
		return c, err
	}
	if c.StudyID, err = arr.optInt(0); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.CommitteeID, err = arr.optInt(1); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.Name, err = arr.str(2); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.Address, err = arr.str(3); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.City, err = arr.str(4); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.PostalCode, err = arr.str(5); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.Phone, err = arr.str(6); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.Email, err = arr.str(7); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.Province, err = arr.str(8); err != nil {
		return c, committeeRowErr(index, err)
	}
	if c.AutonomousCommunity, err = arr.str(9); err != nil {
		return c, committeeRowErr(index, err)
	}
	return c, nil
}

func committeeRowErr(index int, err error) error {
	return &UpstreamError{Message: fmt.Sprintf("study ethics committees row %d field: %s", index, RedactSensitive(err.Error()))}
}
