package reec

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AbrahamCete/reec-cli/internal/jsonstrict"
)

const (
	// DefaultBaseURL is the canonical AEMPS REec origin.
	DefaultBaseURL = "https://reec.aemps.es"
	// RegistryURL is the human-facing REec registry page.
	RegistryURL = "https://reec.aemps.es/reec/public/web.html"
	// LegalNoticeURL is the AEMPS legal notice governing reuse with attribution.
	LegalNoticeURL = "https://www.aemps.gob.es/aviso-legal/"
	// AttributionNotice summarizes the AEMPS reuse conditions.
	AttributionNotice = "REec data from AEMPS; reused with attribution under the AEMPS legal notice. Cite the source and the last update date of the retrieved records."

	// DefaultLimit is the default number of ARISE search trials returned per page.
	DefaultLimit = 25
	// MaxLimit is the maximum number of ARISE search trials returned per page.
	MaxLimit = 200
	// MaxOffset is the maximum accepted local pagination offset.
	MaxOffset = 1_000_000
	// MaxFilterLen bounds free-text query and filter arguments in runes.
	MaxFilterLen = 256
)

// ValidationError reports invalid input or configuration (CLI exit code 2).
type ValidationError struct{ Message string }

func (e *ValidationError) Error() string { return e.Message }

// NotFoundError reports a missing upstream resource (CLI exit code 3).
type NotFoundError struct{ Message string }

func (e *NotFoundError) Error() string { return e.Message }

// UpstreamError reports an upstream, network, or response-shape failure (CLI exit code 1).
type UpstreamError struct {
	StatusCode int
	RetryAfter string
	Blocked    bool
	Message    string

	// notFoundPath is the path that answered HTTP 404. Only the study bootstrap may turn it
	// into a NotFoundError; anywhere else a 404 means the endpoint itself is gone.
	notFoundPath string
}

func (e *UpstreamError) Error() string { return e.Message }

// Source describes data provenance and AEMPS attribution.
type Source struct {
	Provider    string `json:"provider"`
	Registry    string `json:"registry"`
	URL         string `json:"url"`
	LegalNotice string `json:"legal_notice"`
	Attribution string `json:"attribution"`
}

// DefaultSource returns the REec provenance block included in every result.
func DefaultSource() Source {
	return Source{
		Provider:    "AEMPS — Agencia Española de Medicamentos y Productos Sanitarios",
		Registry:    "REec — Registro Español de Estudios Clínicos",
		URL:         RegistryURL,
		LegalNotice: LegalNoticeURL,
		Attribution: AttributionNotice,
	}
}

// CountResult is the response of the REec clinical trial counter endpoint.
type CountResult struct {
	Count            int64    `json:"count"`
	Source           Source   `json:"source"`
	RetrievedAt      string   `json:"retrieved_at"`
	LoopbackOverride bool     `json:"loopback_override"`
	Warnings         []string `json:"warnings,omitempty"`
}

// Trial is one normalized ARISE search result row.
type Trial struct {
	EUCT                       string `json:"euct"`
	ID                         int64  `json:"id"`
	Title                      string `json:"title"`
	Indication                 string `json:"indication"`
	Relevance                  string `json:"relevance"`
	Rank                       int    `json:"rank"`
	Deprioritized              bool   `json:"deprioritized"`
	InclusionExclusionCriteria bool   `json:"inclusion_exclusion_criteria"`
	ShowTangentialBefore       bool   `json:"show_tangential_before"`
	URL                        string `json:"url"`
}

// QueryRepair is the spelling repair ARISE reports when query correction is enabled.
type QueryRepair struct {
	Original string `json:"original"`
	Repaired string `json:"repaired"`
}

// SearchResult is a locally paginated ARISE search response. Query is always the text the
// caller asked for; ExecutedQuery is the text ARISE reports having searched.
type SearchResult struct {
	Query                 string       `json:"query"`
	CorrectQuery          bool         `json:"correct_query"`
	QueryCorrected        bool         `json:"query_corrected"`
	ExecutedQuery         string       `json:"executed_query,omitempty"`
	QueryRepair           *QueryRepair `json:"query_repair,omitempty"`
	TotalResults          int          `json:"total_results"`
	Returned              int          `json:"returned"`
	Limit                 int          `json:"limit"`
	Offset                int          `json:"offset"`
	HasMore               bool         `json:"has_more"`
	ProcessingTimeSeconds *float64     `json:"processing_time_seconds,omitempty"`
	Trials                []Trial      `json:"trials"`
	Source                Source       `json:"source"`
	RetrievedAt           string       `json:"retrieved_at"`
	LoopbackOverride      bool         `json:"loopback_override"`
	Warnings              []string     `json:"warnings,omitempty"`
}

// StudyDates holds nullable REec milestones as Europe/Madrid calendar dates (YYYY-MM-DD).
// UpdatedAt is an instant, in RFC3339 with the Europe/Madrid offset.
type StudyDates struct {
	AuthorizedAt               *string `json:"authorized_at,omitempty"`
	StartAt                    *string `json:"start_at,omitempty"`
	FirstPatientAt             *string `json:"first_patient_at,omitempty"`
	RecruitmentEndAt           *string `json:"recruitment_end_at,omitempty"`
	UpdatedAt                  *string `json:"updated_at,omitempty"`
	InterruptedAt              *string `json:"interrupted_at,omitempty"`
	InterruptionReasonSpanish  *string `json:"interruption_reason_es,omitempty"`
	InterruptionReasonEnglish  *string `json:"interruption_reason_en,omitempty"`
	RestartedAt                *string `json:"restarted_at,omitempty"`
	RestartReasonSpanish       *string `json:"restart_reason_es,omitempty"`
	RestartReasonEnglish       *string `json:"restart_reason_en,omitempty"`
	PrematureEndSpainAt        *string `json:"premature_end_spain_at,omitempty"`
	PrematureEndSpainReasonES  *string `json:"premature_end_spain_reason_es,omitempty"`
	PrematureEndSpainReasonEN  *string `json:"premature_end_spain_reason_en,omitempty"`
	PrematureEndGlobalAt       *string `json:"premature_end_global_at,omitempty"`
	PrematureEndGlobalReasonES *string `json:"premature_end_global_reason_es,omitempty"`
	PrematureEndGlobalReasonEN *string `json:"premature_end_global_reason_en,omitempty"`
	EndSpainAt                 *string `json:"end_spain_at,omitempty"`
	EndGlobalAt                *string `json:"end_global_at,omitempty"`
}

// StudyIdentification mirrors /reec/detalle/getDetailIdentifiacionByIdEstudio.
type StudyIdentification struct {
	RowID                    *int64     `json:"row_id,omitempty"`
	REecCode                 *string    `json:"reec_code,omitempty"`
	RecordType               *int64     `json:"record_type,omitempty"`
	EUCT                     string     `json:"euct"`
	RecruitmentStatus        string     `json:"recruitment_status,omitempty"`
	TitleSpanish             string     `json:"title_es,omitempty"`
	TitleEnglish             string     `json:"title_en,omitempty"`
	TherapeuticAreasSpanish  []string   `json:"therapeutic_areas_es,omitempty"`
	TherapeuticAreasEnglish  []string   `json:"therapeutic_areas_en,omitempty"`
	SexCode                  *int64     `json:"sex_code,omitempty"`
	IncludesPlacebo          *bool      `json:"includes_placebo,omitempty"`
	ProtocolCode             *string    `json:"protocol_code,omitempty"`
	Public                   *bool      `json:"public,omitempty"`
	UnderIntervention        *bool      `json:"under_intervention,omitempty"`
	Unicenter                *bool      `json:"unicenter,omitempty"`
	MulticenterNational      *bool      `json:"multicenter_national,omitempty"`
	MulticenterInternational *bool      `json:"multicenter_international,omitempty"`
	LinkedEUCT               *string    `json:"linked_euct,omitempty"`
	AdvancedTherapy          *bool      `json:"advanced_therapy,omitempty"`
	GeneTherapy              *bool      `json:"gene_therapy,omitempty"`
	SomaticCellTherapy       *bool      `json:"somatic_cell_therapy,omitempty"`
	TissueEngineering        *bool      `json:"tissue_engineering,omitempty"`
	HasResults               *bool      `json:"has_results,omitempty"`
	Dates                    StudyDates `json:"dates"`
}

// StudyInformation mirrors /reec/detalle/getDetailInformacionByIdEstudio.
type StudyInformation struct {
	TitleSpanish                string `json:"title_es,omitempty"`
	TitleEnglish                string `json:"title_en,omitempty"`
	ScientificTitleSpanish      string `json:"scientific_title_es,omitempty"`
	ScientificTitleEnglish      string `json:"scientific_title_en,omitempty"`
	SummarySpanish              string `json:"summary_es,omitempty"`
	SummaryEnglish              string `json:"summary_en,omitempty"`
	RareDisease                 string `json:"rare_disease,omitempty"`
	IndicationPublicSpanish     string `json:"indication_public_es,omitempty"`
	IndicationPublicEnglish     string `json:"indication_public_en,omitempty"`
	IndicationScientificSpanish string `json:"indication_scientific_es,omitempty"`
	IndicationScientificEnglish string `json:"indication_scientific_en,omitempty"`
	MainObjectiveSpanish        string `json:"main_objective_es,omitempty"`
	MainObjectiveEnglish        string `json:"main_objective_en,omitempty"`
	PrimaryVariablesSpanish     string `json:"primary_variables_es,omitempty"`
	PrimaryVariablesEnglish     string `json:"primary_variables_en,omitempty"`
	PrimaryTimepointsSpanish    string `json:"primary_timepoints_es,omitempty"`
	PrimaryTimepointsEnglish    string `json:"primary_timepoints_en,omitempty"`
	SecondaryObjectiveSpanish   string `json:"secondary_objective_es,omitempty"`
	SecondaryObjectiveEnglish   string `json:"secondary_objective_en,omitempty"`
	SecondaryVariablesSpanish   string `json:"secondary_variables_es,omitempty"`
	SecondaryVariablesEnglish   string `json:"secondary_variables_en,omitempty"`
	SecondaryTimepointsSpanish  string `json:"secondary_timepoints_es,omitempty"`
	SecondaryTimepointsEnglish  string `json:"secondary_timepoints_en,omitempty"`
	InclusionCriteriaSpanish    string `json:"inclusion_criteria_es,omitempty"`
	InclusionCriteriaEnglish    string `json:"inclusion_criteria_en,omitempty"`
	ExclusionCriteriaSpanish    string `json:"exclusion_criteria_es,omitempty"`
	ExclusionCriteriaEnglish    string `json:"exclusion_criteria_en,omitempty"`
}

// StudySponsor mirrors /reec/detalle/getDetailOrganismoByIdEstudio.
type StudySponsor struct {
	StudyID         *int64  `json:"study_id,omitempty"`
	Name            string  `json:"name,omitempty"`
	Funder          *string `json:"funder,omitempty"`
	Address         *string `json:"address,omitempty"`
	ContactName     *string `json:"contact_name,omitempty"`
	Phone           *string `json:"phone,omitempty"`
	Fax             *string `json:"fax,omitempty"`
	Email           *string `json:"email,omitempty"`
	CountryID       *int64  `json:"country_id,omitempty"`
	CountrySpanish  *string `json:"country_es,omitempty"`
	CountryEnglish  *string `json:"country_en,omitempty"`
	SponsorTypeCode *int64  `json:"sponsor_type_code,omitempty"`
}

// StudyDrug mirrors one row of /reec/detalle/getDetailMedicamentosIdEstudio. Experimental is
// nil when the role is missing or unknown. Route and Form are the free text of CTIS records;
// FormSpanish and FormEnglish are the dictionary values of older ones.
type StudyDrug struct {
	StudyID             *int64   `json:"study_id,omitempty"`
	RoleCode            *int64   `json:"role_code,omitempty"`
	Experimental        *bool    `json:"experimental"`
	Name                string   `json:"name,omitempty"`
	NameAlt             string   `json:"name_alt,omitempty"`
	Code                *string  `json:"code,omitempty"`
	AuthorizationNumber *string  `json:"authorization_number,omitempty"`
	ActiveSubstances    []string `json:"active_substances,omitempty"`
	Orphan              *bool    `json:"orphan,omitempty"`
	Route               *string  `json:"route,omitempty"`
	Form                *string  `json:"form,omitempty"`
	FormSpanish         *string  `json:"form_es,omitempty"`
	FormEnglish         *string  `json:"form_en,omitempty"`
	InterventionID      *int64   `json:"intervention_id,omitempty"`
	FormCodeID          *int64   `json:"form_code_id,omitempty"`
}

// Site states reported by REec. An inactive site is authorized but has not started recruiting.
const (
	SiteInactive = "inactive"
	SiteActive   = "active"
	SiteClosed   = "closed"
)

// StudySite mirrors one row of /reec/detalle/getDetailCentroByIdEstudio. Status is the site
// state; Listed is only the upstream "not deleted" marker.
type StudySite struct {
	StudyID               *int64  `json:"study_id,omitempty"`
	SiteID                *int64  `json:"site_id,omitempty"`
	OrganisationID        *string `json:"organisation_id,omitempty"`
	Name                  string  `json:"name,omitempty"`
	Address               string  `json:"address,omitempty"`
	City                  string  `json:"city,omitempty"`
	PostalCode            string  `json:"postal_code,omitempty"`
	Province              string  `json:"province,omitempty"`
	AutonomousCommunity   string  `json:"autonomous_community,omitempty"`
	Department            string  `json:"department,omitempty"`
	PrincipalInvestigator string  `json:"principal_investigator,omitempty"`
	StatusCode            *int64  `json:"status_code,omitempty"`
	Status                string  `json:"status"`
	Listed                *bool   `json:"listed,omitempty"`
	ActivatedAt           *string `json:"activated_at,omitempty"`
	ClosedAt              *string `json:"closed_at,omitempty"`
	DeletedAt             *string `json:"deleted_at,omitempty"`
	DeactivatedAt         *string `json:"deactivated_at,omitempty"`
}

// StudyEthicsCommittee mirrors /reec/detalle/getDetailCeimByIdEstudio.
type StudyEthicsCommittee struct {
	StudyID             *int64 `json:"study_id,omitempty"`
	CommitteeID         *int64 `json:"committee_id,omitempty"`
	Name                string `json:"name,omitempty"`
	Address             string `json:"address,omitempty"`
	City                string `json:"city,omitempty"`
	PostalCode          string `json:"postal_code,omitempty"`
	Phone               string `json:"phone,omitempty"`
	Email               string `json:"email,omitempty"`
	Province            string `json:"province,omitempty"`
	AutonomousCommunity string `json:"autonomous_community,omitempty"`
}

// StudyResult is the normalized full study record assembled from the cookie-bound
// per-call REec detail endpoints.
type StudyResult struct {
	EUCT             string                 `json:"euct"`
	ID               *int64                 `json:"id,omitempty"`
	Identification   StudyIdentification    `json:"identification"`
	Information      StudyInformation       `json:"information"`
	Sponsor          StudySponsor           `json:"sponsor"`
	Drugs            []StudyDrug            `json:"drugs"`
	Phases           []string               `json:"phases"`
	Sites            []StudySite            `json:"sites"`
	EthicsCommittees []StudyEthicsCommittee `json:"ethics_committees"`
	Source           Source                 `json:"source"`
	RetrievedAt      string                 `json:"retrieved_at"`
	LoopbackOverride bool                   `json:"loopback_override"`
	Warnings         []string               `json:"warnings,omitempty"`
}

// FilterEntry is one official REec filter catalog entry.
type FilterEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Code string `json:"code,omitempty"`
}

// Filter catalog names, equal to their JSON keys in FiltersResult.
const (
	CatalogCCAA             = "ccaa"
	CatalogTherapeuticAreas = "areas_terapeuticas"
	CatalogATCCodes         = "codigos_atc"
	CatalogHospitals        = "hospitales"
)

// FilterCatalogs lists the accepted catalog names.
func FilterCatalogs() []string {
	return []string{CatalogCCAA, CatalogTherapeuticAreas, CatalogATCCodes, CatalogHospitals}
}

// FilterCounts reports catalog cardinalities. A catalog that was not requested is nil, not zero.
type FilterCounts struct {
	CCAA             *int `json:"ccaa,omitempty"`
	TherapeuticAreas *int `json:"areas_terapeuticas,omitempty"`
	ATCCodes         *int `json:"codigos_atc,omitempty"`
	Hospitals        *int `json:"hospitales,omitempty"`
}

// FiltersResult holds the official REec filter catalogs. A catalog that was not requested is
// nil and omitted from JSON; an empty one is an empty array.
type FiltersResult struct {
	Catalog          string        `json:"catalog,omitempty"`
	CCAA             []FilterEntry `json:"ccaa,omitzero"`
	TherapeuticAreas []FilterEntry `json:"areas_terapeuticas,omitzero"`
	ATCCodes         []FilterEntry `json:"codigos_atc,omitzero"`
	Hospitals        []FilterEntry `json:"hospitales,omitzero"`
	Counts           FilterCounts  `json:"counts"`
	Source           Source        `json:"source"`
	RetrievedAt      string        `json:"retrieved_at"`
	LoopbackOverride bool          `json:"loopback_override"`
	Warnings         []string      `json:"warnings,omitempty"`
}

// HasControlChars reports whether s contains ASCII controls, C1 controls, BiDi overrides/isolates,
// or Unicode line/paragraph separators.
func HasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) ||
			r == 0x061c || r == 0x200e || r == 0x200f ||
			(r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) ||
			r == 0x2028 || r == 0x2029 {
			return true
		}
	}
	return false
}

// normalizeDiagnostic removes every rune that could split a secret pattern (controls, BiDi and
// zero-width formatting), and turns whitespace controls into spaces so words are not joined.
func normalizeDiagnostic(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// The patterns have no leading word boundary: text glued to a keyword must not disable them.
// ws also accepts the literal \t, \n, \r, \v, and \f that %q writes in library errors.
const (
	ws       = `(?:\s|\\[tnrvf])`
	assign   = `["']?` + ws + `*[:=]` + ws + `*["']?`
	valueEnd = `[^\s,;"']+`
)

var (
	// Escaped control and invisible runes, as written by %q.
	reEscapedInvisible = regexp.MustCompile(`(?i)\\x(?:[01][0-9a-f]|7f)|\\u(?:00[01][0-9a-f]|00[89][0-9a-f]|00ad|061c|180e|200[b-f]|202[a-e]|206[0-9a-f]|feff)`)

	reURL          = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
	reAuth         = regexp.MustCompile(`(?i)authorization` + assign + `[^\r\n,;]+`)
	reBareBearer   = regexp.MustCompile(`(?i)bearer` + ws + `+` + valueEnd)
	reBearer       = regexp.MustCompile(`(?i)(bearer|token|apikey|api_key|password|secret)` + assign + valueEnd)
	reSetCookie    = regexp.MustCompile(`(?i)set-cookie` + assign + `[^\r\n]+`)
	reCookieHeader = regexp.MustCompile(`(?i)cookie` + assign + `[^\r\n]+`)
	reJSESSIONID   = regexp.MustCompile(`(?i)jsessionid` + assign + valueEnd)
)

// RedactSensitive first removes injected formatting so it cannot split patterns, then redacts
// URLs, cookies, JSESSIONID, and credential-like tokens from diagnostic messages.
func RedactSensitive(s string) string {
	clean := reEscapedInvisible.ReplaceAllString(normalizeDiagnostic(s), "")
	clean = reSetCookie.ReplaceAllString(clean, "Set-Cookie=[redacted]")
	clean = reCookieHeader.ReplaceAllString(clean, "Cookie=[redacted]")
	clean = reAuth.ReplaceAllString(clean, "Authorization=[redacted]")
	clean = reBareBearer.ReplaceAllString(clean, "Bearer=[redacted]")
	clean = reJSESSIONID.ReplaceAllString(clean, "JSESSIONID=[redacted]")
	clean = reURL.ReplaceAllString(clean, "[redacted-url]")
	clean = reBearer.ReplaceAllString(clean, "$1=[redacted]")
	return strings.TrimSpace(clean)
}

// FoldSearch normalizes text for accent- and case-insensitive matching.
func FoldSearch(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		r = foldLatinRune(r)
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func foldLatinRune(r rune) rune {
	switch r {
	case 'á', 'à', 'ä', 'â', 'ã', 'å':
		return 'a'
	case 'é', 'è', 'ë', 'ê':
		return 'e'
	case 'í', 'ì', 'ï', 'î':
		return 'i'
	case 'ó', 'ò', 'ö', 'ô', 'õ', 'ø':
		return 'o'
	case 'ú', 'ù', 'ü', 'û':
		return 'u'
	case 'ñ':
		return 'n'
	case 'ç':
		return 'c'
	case 'ý', 'ÿ':
		return 'y'
	default:
		return r
	}
}

// ValidateFilterText checks that an optional user filter or query is valid UTF-8,
// free of control/BiDi characters, bounded in length, and does not fold to empty.
func ValidateFilterText(name, val string) (string, error) {
	if !utf8.ValidString(val) {
		return "", &ValidationError{Message: fmt.Sprintf("%s must be valid UTF-8", name)}
	}
	if HasControlChars(val) {
		return "", &ValidationError{Message: fmt.Sprintf("%s must not contain control or formatting characters", name)}
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return "", &ValidationError{Message: fmt.Sprintf("%s must not be empty", name)}
	}
	if utf8.RuneCountInString(trimmed) > MaxFilterLen {
		return "", &ValidationError{Message: fmt.Sprintf("%s exceeds maximum length of %d characters", name, MaxFilterLen)}
	}
	if FoldSearch(trimmed) == "" {
		return "", &ValidationError{Message: fmt.Sprintf("%s must contain at least one letter or digit", name)}
	}
	return trimmed, nil
}

// ValidateQuery validates a search query text.
func ValidateQuery(raw string) (string, error) {
	return ValidateFilterText("query", raw)
}

// ValidateEUCT validates an EUCT / EudraCT study identifier before any network I/O.
// Accepted forms: YYYY-NNNNNN-NN or YYYY-NNNNNN-NN-NN (e.g. 2023-508832-68-00).
func ValidateEUCT(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &ValidationError{Message: "euct must be valid UTF-8"}
	}
	if HasControlChars(raw) {
		return "", &ValidationError{Message: "euct must not contain control or formatting characters"}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: "euct is required"}
	}
	parts := strings.Split(trimmed, "-")
	if len(parts) != 3 && len(parts) != 4 {
		return "", &ValidationError{Message: "euct must match EudraCT format YYYY-NNNNNN-NN or YYYY-NNNNNN-NN-NN (for example, 2023-508832-68-00)"}
	}
	wantLens := []int{4, 6, 2, 2}
	for i, part := range parts {
		if len(part) != wantLens[i] {
			return "", &ValidationError{Message: "euct must match EudraCT format YYYY-NNNNNN-NN or YYYY-NNNNNN-NN-NN (for example, 2023-508832-68-00)"}
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return "", &ValidationError{Message: "euct must contain ASCII digits and hyphens only (for example, 2023-508832-68-00)"}
			}
		}
	}
	if len(trimmed) > 18 {
		return "", &ValidationError{Message: "euct is too long"}
	}
	return trimmed, nil
}

// ParseStrictBase10Int parses an unsigned ASCII base-10 integer (no sign, whitespace, hex, or underscores).
func ParseStrictBase10Int(s string) (int, error) {
	if s == "" {
		return 0, errors.New("empty integer")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("must be a non-negative base-10 integer")
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 || v > math.MaxInt {
		return 0, errors.New("integer out of range")
	}
	return int(v), nil
}

// ParseExactJSONInt64 parses an exact JSON integer token without floats or scientific notation.
func ParseExactJSONInt64(raw []byte) (int64, error) {
	return jsonstrict.ParseExactInt64(raw)
}

// DecodeISO88591 converts ISO-8859-1 bytes directly to UTF-8 without external dependencies.
func DecodeISO88591(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw) + len(raw)/8)
	for _, c := range raw {
		b.WriteRune(rune(c))
	}
	return b.String()
}

// DecodeResponseText decodes an REec payload according to its live byte encoding:
// valid UTF-8 is used as-is; otherwise the bytes are treated as ISO-8859-1 (Latin-1).
func DecodeResponseText(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	return DecodeISO88591(raw)
}

// isMixedEncoding reports whether raw contains both valid multi-byte UTF-8 sequences and
// invalid bytes. Such a body is damaged UTF-8: reading it as ISO-8859-1 would turn every
// accented letter into two wrong ones.
func isMixedEncoding(raw []byte) bool {
	multibyte, invalid := false, false
	for len(raw) > 0 {
		r, size := utf8.DecodeRune(raw)
		if r == utf8.RuneError && size == 1 {
			invalid = true
		} else if size > 1 {
			multibyte = true
		}
		if multibyte && invalid {
			return true
		}
		raw = raw[size:]
	}
	return false
}

// encodingWarnings reports when the ISO-8859-1 fallback was needed for a response.
func encodingWarnings(label string, raw []byte) []string {
	if utf8.Valid(raw) {
		return nil
	}
	return []string{label + " response was not valid UTF-8 and was decoded as ISO-8859-1; accented text may be wrong"}
}

// ValidateLimitOffset validates local pagination arguments.
func ValidateLimitOffset(limit, offset int) error {
	if limit < 1 || limit > MaxLimit {
		return &ValidationError{Message: fmt.Sprintf("limit must be between 1 and %d", MaxLimit)}
	}
	if offset < 0 || offset > MaxOffset {
		return &ValidationError{Message: fmt.Sprintf("offset must be between 0 and %d", MaxOffset)}
	}
	return nil
}

// trimJSONWhitespace trims JSON whitespace from both ends.
func trimJSONWhitespace(b []byte) []byte {
	return bytes.Trim(b, " \t\r\n")
}
