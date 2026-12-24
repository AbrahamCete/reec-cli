package reec

import (
	"context"
	"fmt"
	"net/http"
)

// Filters fetches the four official REec filter catalogs:
// CCAA, therapeutic areas, ATC codes, and hospitals.
func (c *Client) Filters(ctx context.Context) (*FiltersResult, error) {
	ctx, cancel := withDefaultTimeout(ctx, defaultHTTPTimeout)
	defer cancel()

	const formType = "application/x-www-form-urlencoded"
	const label = "filters"

	ccaaRes, err := c.request(ctx, c.httpClient, http.MethodPost, "/reec/buscador/getCCAA", nil, formType, "application/json", label+" ccaa")
	if err != nil {
		return nil, err
	}
	areasRes, err := c.request(ctx, c.httpClient, http.MethodPost, "/reec/buscador/getAreasTerapeuticas", nil, formType, "application/json", label+" therapeutic areas")
	if err != nil {
		return nil, err
	}
	atcRes, err := c.request(ctx, c.httpClient, http.MethodPost, "/reec/buscador/getCodigosATC", nil, formType, "application/json", label+" atc")
	if err != nil {
		return nil, err
	}
	// getHospitales requires the advanced-search form fields; zeros return the full catalog.
	hospRes, err := c.request(ctx, c.httpClient, http.MethodPost, "/reec/buscador/getHospitales", []byte("ccaa=0&prov=0&muni=0"), formType, "application/json", label+" hospitals")
	if err != nil {
		return nil, err
	}

	ccaa, err := parseFilterEntries(ccaaRes.Body, label+" ccaa", false)
	if err != nil {
		return nil, err
	}
	areas, err := parseFilterEntries(areasRes.Body, label+" therapeutic areas", false)
	if err != nil {
		return nil, err
	}
	atcs, err := parseFilterEntries(atcRes.Body, label+" atc", false)
	if err != nil {
		return nil, err
	}
	hospitals, err := parseFilterEntries(hospRes.Body, label+" hospitals", true)
	if err != nil {
		return nil, err
	}

	return &FiltersResult{
		CCAA:             ccaa,
		TherapeuticAreas: areas,
		ATCCodes:         atcs,
		Hospitals:        hospitals,
		Counts: FilterCounts{
			CCAA:             len(ccaa),
			TherapeuticAreas: len(areas),
			ATCCodes:         len(atcs),
			Hospitals:        len(hospitals),
		},
		Source:           DefaultSource(),
		RetrievedAt:      c.nowRFC3339(),
		LoopbackOverride: c.loopbackOnly,
	}, nil
}

func parseFilterEntries(raw []byte, label string, triple bool) ([]FilterEntry, error) {
	rows, err := decodeTopLevelJSONArray(raw, label)
	if err != nil {
		return nil, err
	}
	out := make([]FilterEntry, 0, len(rows))
	for i, rowRaw := range rows {
		arr, err := parseRowCandidate(rowRaw, label, i)
		if err != nil {
			return nil, err
		}
		minLen := 2
		if triple {
			minLen = 3
		}
		if len(arr) < minLen {
			return nil, &UpstreamError{Message: fmt.Sprintf("%s row %d has %d fields (expected at least %d)", label, i, len(arr), minLen)}
		}
		id, err := arr.scalarString(0)
		if err != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("%s row %d id: %v", label, i, err)}
		}
		if id == "" {
			return nil, &UpstreamError{Message: fmt.Sprintf("%s row %d has an empty id", label, i)}
		}
		name, err := arr.str(1)
		if err != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("%s row %d name: %v", label, i, err)}
		}
		entry := FilterEntry{ID: id, Name: name}
		if triple {
			code, err := arr.scalarString(2)
			if err != nil {
				return nil, &UpstreamError{Message: fmt.Sprintf("%s row %d hospital code: %v", label, i, err)}
			}
			entry.Code = code
		}
		out = append(out, entry)
	}
	return out, nil
}
