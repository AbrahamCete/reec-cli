package reec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// SearchOptions controls local pagination and upstream query correction.
type SearchOptions struct {
	Limit  int
	Offset int
	// CorrectQuery lets ARISE repair or translate the query before searching. It is off by
	// default so that the text searched is always the text the caller wrote.
	CorrectQuery bool
}

type rawSearchResponse struct {
	ProcessingTimeSeconds *float64
	Query                 string
	QueryRepair           *QueryRepair
	TotalResults          *int
	Trials                []Trial
}

// jsonObject is a decoded JSON object with exact, case-sensitive keys. encoding/json matches
// struct fields case-insensitively, which would let a renamed key pass as the expected one.
type jsonObject map[string]json.RawMessage

// field decodes key into dst. A missing or null required key is an error; a missing or null
// optional key leaves dst untouched.
func (o jsonObject) field(key string, required bool, dst any) error {
	raw, ok := o[key]
	if !ok || string(trimJSONWhitespace(raw)) == "null" {
		if required {
			return fmt.Errorf("%s is missing", key)
		}
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s has an unexpected type", key)
	}
	return nil
}

func decodeSearchResponse(body []byte) (*rawSearchResponse, error) {
	var root jsonObject
	if err := decodeStrictJSON(body, &root); err != nil {
		return nil, err
	}
	var out rawSearchResponse
	var rows []jsonObject
	var repair jsonObject
	if err := errors.Join(
		root.field("total_results", true, &out.TotalResults),
		root.field("trials", true, &rows),
		root.field("query", false, &out.Query),
		root.field("processing_time_seconds", false, &out.ProcessingTimeSeconds),
		root.field("query_repair", false, &repair),
	); err != nil {
		return nil, err
	}
	if repair != nil {
		out.QueryRepair = &QueryRepair{}
		if err := errors.Join(
			repair.field("original", true, &out.QueryRepair.Original),
			repair.field("repaired", true, &out.QueryRepair.Repaired),
		); err != nil {
			return nil, fmt.Errorf("query_repair: %w", err)
		}
	}
	out.Trials = make([]Trial, 0, len(rows))
	for i, row := range rows {
		var t Trial
		// title is required but may be empty: REec publishes a few untitled trials.
		if err := errors.Join(
			row.field("euct", true, &t.EUCT),
			row.field("id", true, &t.ID),
			row.field("rank", true, &t.Rank),
			row.field("title", true, &t.Title),
			row.field("indication", false, &t.Indication),
			row.field("relevance", false, &t.Relevance),
			row.field("url", false, &t.URL),
			row.field("deprioritized", false, &t.Deprioritized),
			row.field("inclusion_exclusion_criteria", false, &t.InclusionExclusionCriteria),
			row.field("show_tangential_before", false, &t.ShowTangentialBefore),
		); err != nil {
			return nil, fmt.Errorf("trial row %d: %w", i, err)
		}
		if strings.TrimSpace(t.EUCT) == "" {
			return nil, fmt.Errorf("trial row %d: euct is empty", i)
		}
		if t.ID < 0 || t.Rank < 0 {
			return nil, fmt.Errorf("trial row %d: negative id or rank", i)
		}
		out.Trials = append(out.Trials, t)
	}
	return &out, nil
}

// Search runs SearchWithOptions without query correction.
func (c *Client) Search(ctx context.Context, rawQuery string, limit, offset int) (*SearchResult, error) {
	return c.SearchWithOptions(ctx, rawQuery, SearchOptions{Limit: limit, Offset: offset})
}

// SearchWithOptions queries the keyless ARISE full-text endpoint and applies deterministic
// local pagination over the single returned result array, reporting exact total_results,
// returned, and has_more values.
func (c *Client) SearchWithOptions(ctx context.Context, rawQuery string, opts SearchOptions) (*SearchResult, error) {
	limit, offset := opts.Limit, opts.Offset
	q, err := ValidateQuery(rawQuery)
	if err != nil {
		return nil, err
	}
	if err := ValidateLimitOffset(limit, offset); err != nil {
		return nil, err
	}

	ctx, cancel := withDefaultTimeout(ctx, defaultHTTPTimeout)
	defer cancel()

	path := "/reec/arise/search?q=" + url.QueryEscape(q) + "&correct_query=" + strconv.FormatBool(opts.CorrectQuery)
	res, err := c.request(ctx, c.httpClient, http.MethodGet, path, nil, "", "application/json", "search")
	if err != nil {
		return nil, err
	}

	raw, err := decodeSearchResponse(res.Body)
	if err != nil {
		return nil, &UpstreamError{Message: "invalid search JSON response: " + RedactSensitive(err.Error())}
	}
	if *raw.TotalResults < 0 {
		return nil, &UpstreamError{Message: "search response is missing a valid total_results value"}
	}
	if raw.ProcessingTimeSeconds != nil && *raw.ProcessingTimeSeconds < 0 {
		return nil, &UpstreamError{Message: "search response contained an invalid processing_time_seconds value"}
	}

	total := *raw.TotalResults
	trials := raw.Trials
	warnings := encodingWarnings("search", res.Body)
	switch {
	case len(trials) < total:
		warnings = append(warnings, fmt.Sprintf("upstream reported total_results=%d but returned only %d trial rows; results beyond offset %d cannot be retrieved", total, len(trials), len(trials)))
	case len(trials) > total:
		warnings = append(warnings, fmt.Sprintf("upstream reported total_results=%d but returned %d trial rows", total, len(trials)))
	}

	// ARISE reports the text it searched. With correction enabled a translation shows up only
	// there: query_repair can repeat the original text.
	executed := strings.TrimSpace(raw.Query)
	corrected := executed != "" && executed != q
	switch {
	case corrected && !opts.CorrectQuery:
		warnings = append(warnings, fmt.Sprintf("upstream searched a different query %q although correction was disabled", executed))
	case executed == "" && opts.CorrectQuery:
		warnings = append(warnings, "upstream did not report the query it executed, so a correction cannot be ruled out")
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
	// Rows the upstream counted but did not send still exist, so they count as more.
	hasMore := offset+len(page) < max(total, len(trials))

	return &SearchResult{
		Query:                 q,
		CorrectQuery:          opts.CorrectQuery,
		QueryCorrected:        corrected,
		ExecutedQuery:         executed,
		QueryRepair:           raw.QueryRepair,
		TotalResults:          total,
		Returned:              len(page),
		Limit:                 limit,
		Offset:                offset,
		HasMore:               hasMore,
		ProcessingTimeSeconds: raw.ProcessingTimeSeconds,
		Trials:                page,
		Source:                DefaultSource(),
		RetrievedAt:           c.nowRFC3339(),
		LoopbackOverride:      c.loopbackOnly,
		Warnings:              warnings,
	}, nil
}
