package reec

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Filters fetches all four official REec filter catalogs:
// CCAA, therapeutic areas, ATC codes, and hospitals.
func (c *Client) Filters(ctx context.Context) (*FiltersResult, error) {
	return c.FilterCatalog(ctx, "")
}

// ValidateCatalog checks a filter catalog name before any network I/O.
func ValidateCatalog(name string) error {
	if !slices.Contains(FilterCatalogs(), name) {
		return &ValidationError{Message: "catalog must be one of " + strings.Join(FilterCatalogs(), ", ")}
	}
	return nil
}

// FilterCatalog fetches only the named catalog, or all four when name is empty. The hospital
// catalog dominates the full response, so callers needing another one should name it.
func (c *Client) FilterCatalog(ctx context.Context, name string) (*FiltersResult, error) {
	if name != "" {
		if err := ValidateCatalog(name); err != nil {
			return nil, err
		}
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultHTTPTimeout)
	defer cancel()

	out := &FiltersResult{
		Catalog:          name,
		Source:           DefaultSource(),
		LoopbackOverride: c.loopbackOnly,
	}
	for _, cat := range []struct {
		name     string
		endpoint string
		label    string
		form     []byte
		width    int
		entries  *[]FilterEntry
		count    **int
	}{
		{CatalogCCAA, "getCCAA", "filters ccaa", nil, 2, &out.CCAA, &out.Counts.CCAA},
		{CatalogTherapeuticAreas, "getAreasTerapeuticas", "filters therapeutic areas", nil, 2, &out.TherapeuticAreas, &out.Counts.TherapeuticAreas},
		{CatalogATCCodes, "getCodigosATC", "filters atc", nil, 2, &out.ATCCodes, &out.Counts.ATCCodes},
		// getHospitales requires the advanced-search form fields; zeros return the full catalog.
		{CatalogHospitals, "getHospitales", "filters hospitals", []byte("ccaa=0&prov=0&muni=0"), 3, &out.Hospitals, &out.Counts.Hospitals},
	} {
		if name != "" && name != cat.name {
			continue
		}
		res, err := c.request(ctx, c.httpClient, http.MethodPost, "/reec/buscador/"+cat.endpoint, cat.form, "application/x-www-form-urlencoded", "application/json", cat.label)
		if err != nil {
			return nil, err
		}
		entries, drifted, err := parseFilterEntries(res.Body, cat.label, cat.width)
		if err != nil {
			return nil, err
		}
		if drifted {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s rows have more fields than expected (%d); the upstream schema may have changed", cat.label, cat.width))
		}
		out.Warnings = append(out.Warnings, encodingWarnings(cat.label, res.Body)...)
		count := len(entries)
		*cat.entries, *cat.count = entries, &count
	}
	out.RetrievedAt = c.nowRFC3339()
	return out, nil
}

// parseFilterEntries decodes [id, name] or [id, name, code] rows. drifted reports rows with
// fields beyond width.
func parseFilterEntries(raw []byte, label string, width int) (entries []FilterEntry, drifted bool, err error) {
	rows, err := decodeTopLevelJSONArray(raw, label)
	if err != nil {
		return nil, false, err
	}
	out := make([]FilterEntry, 0, len(rows))
	for i, rowRaw := range rows {
		arr, err := parseRowCandidate(rowRaw, label, i)
		if err != nil {
			return nil, false, err
		}
		drifted = drifted || len(arr) > width
		if len(arr) < width {
			return nil, false, &UpstreamError{Message: fmt.Sprintf("%s row %d has %d fields (expected %d)", label, i, len(arr), width)}
		}
		id, err := arr.scalarString(0)
		if err != nil {
			return nil, false, &UpstreamError{Message: fmt.Sprintf("%s row %d id: %v", label, i, err)}
		}
		if id == "" {
			return nil, false, &UpstreamError{Message: fmt.Sprintf("%s row %d has an empty id", label, i)}
		}
		name, err := arr.str(1)
		if err != nil {
			return nil, false, &UpstreamError{Message: fmt.Sprintf("%s row %d name: %v", label, i, err)}
		}
		entry := FilterEntry{ID: id, Name: name}
		if width == 3 {
			code, err := arr.scalarString(2)
			if err != nil {
				return nil, false, &UpstreamError{Message: fmt.Sprintf("%s row %d hospital code: %v", label, i, err)}
			}
			entry.Code = code
		}
		out = append(out, entry)
	}
	return out, drifted, nil
}
