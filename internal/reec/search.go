package reec

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
)

type rawSearchTrial struct {
	Deprioritized              bool   `json:"deprioritized"`
	EUCT                       string `json:"euct"`
	ID                         int64  `json:"id"`
	InclusionExclusionCriteria bool   `json:"inclusion_exclusion_criteria"`
	Indication                 string `json:"indication"`
	Rank                       int    `json:"rank"`
	Relevance                  string `json:"relevance"`
	ShowTangentialBefore       bool   `json:"show_tangential_before"`
	Title                      string `json:"title"`
	URL                        string `json:"url"`
}

type rawSearchResponse struct {
	ProcessingTimeSeconds *float64         `json:"processing_time_seconds"`
	Query                 string           `json:"query"`
	TotalResults          *int             `json:"total_results"`
	Trials                []rawSearchTrial `json:"trials"`
}

// Search queries the keyless ARISE full-text endpoint and applies deterministic local
// pagination over the single returned result array, reporting exact total_results,
// returned, and has_more values.
func (c *Client) Search(ctx context.Context, rawQuery string, limit, offset int) (*SearchResult, error) {
	q, err := ValidateQuery(rawQuery)
	if err != nil {
		return nil, err
	}
	if err := ValidateLimitOffset(limit, offset); err != nil {
		return nil, err
	}

	ctx, cancel := withDefaultTimeout(ctx, defaultHTTPTimeout)
	defer cancel()

	// Encode the search term as a query value; correct_query=false disables upstream autocorrection.
	path := "/reec/arise/search?q=" + url.QueryEscape(q) + "&correct_query=false"
	res, err := c.request(ctx, c.httpClient, http.MethodGet, path, nil, "", "application/json", "search")
	if err != nil {
		return nil, err
	}

	var raw rawSearchResponse
	if err := decodeStrictJSON(res.Body, &raw); err != nil {
		return nil, &UpstreamError{Message: "invalid search JSON response: " + RedactSensitive(err.Error())}
	}
	if raw.TotalResults == nil || *raw.TotalResults < 0 {
		return nil, &UpstreamError{Message: "search response is missing a valid total_results value"}
	}
	if raw.ProcessingTimeSeconds != nil {
		if math.IsNaN(*raw.ProcessingTimeSeconds) || math.IsInf(*raw.ProcessingTimeSeconds, 0) || *raw.ProcessingTimeSeconds < 0 {
			return nil, &UpstreamError{Message: "search response contained an invalid processing_time_seconds value"}
		}
	}

	total := *raw.TotalResults
	trials := make([]Trial, 0, len(raw.Trials))
	for _, t := range raw.Trials {
		if t.ID < 0 || t.Rank < 0 {
			return nil, &UpstreamError{Message: "search response contained negative trial id or rank"}
		}
		trials = append(trials, Trial{
			EUCT:                       t.EUCT,
			ID:                         t.ID,
			Title:                      t.Title,
			Indication:                 t.Indication,
			Relevance:                  t.Relevance,
			Rank:                       t.Rank,
			Deprioritized:              t.Deprioritized,
			InclusionExclusionCriteria: t.InclusionExclusionCriteria,
			ShowTangentialBefore:       t.ShowTangentialBefore,
			URL:                        t.URL,
		})
	}

	var warnings []string
	if len(trials) != total {
		warnings = append(warnings, fmt.Sprintf("upstream reported total_results=%d but returned %d trial rows", total, len(trials)))
	}
	if raw.Query != "" && raw.Query != q {
		warnings = append(warnings, fmt.Sprintf("upstream echoed a different query value %q", raw.Query))
	}

	start := offset
	if start > len(trials) {
		start = len(trials)
	}
	end := start + limit
	if end > len(trials) {
		end = len(trials)
	}
	page := make([]Trial, 0, end-start)
	page = append(page, trials[start:end]...)
	hasMore := end < len(trials)
	if offset > len(trials) {
		hasMore = false
	}

	processing := raw.ProcessingTimeSeconds
	resQuery := q
	if strings.TrimSpace(raw.Query) != "" {
		resQuery = raw.Query
	}
	return &SearchResult{
		Query:                 resQuery,
		TotalResults:          total,
		Returned:              len(page),
		Limit:                 limit,
		Offset:                offset,
		HasMore:               hasMore,
		ProcessingTimeSeconds: processing,
		Trials:                page,
		Source:                DefaultSource(),
		RetrievedAt:           c.nowRFC3339(),
		LoopbackOverride:      c.loopbackOnly,
		Warnings:              warnings,
	}, nil
}
