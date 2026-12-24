package reec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // Europe/Madrid must resolve on hosts without a zone database

	"github.com/AbrahamCete/reec-cli/internal/jsonstrict"
)

// rawArray is a decoded positional JSON array row from an REec detail endpoint.
type rawArray []json.RawMessage

func decodeTopLevelJSONArray(raw []byte, label string) ([]json.RawMessage, error) {
	text := strings.TrimSpace(DecodeResponseText(raw))
	if text == "" || text[0] != '[' {
		return nil, &UpstreamError{Message: fmt.Sprintf("%s response was not a JSON array", label)}
	}
	var rows []json.RawMessage
	if err := decodeStrictJSON(raw, &rows); err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("invalid %s JSON response: %s", label, RedactSensitive(err.Error()))}
	}
	return rows, nil
}

func parseRowCandidate(raw json.RawMessage, label string, index int) (rawArray, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, &UpstreamError{Message: fmt.Sprintf("%s row %d was not a JSON array", label, index)}
	}
	var arr rawArray
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("invalid %s row %d: %s", label, index, RedactSensitive(err.Error()))}
	}
	return arr, nil
}

func decodeRowsResponse(raw []byte, label string) ([]rawArray, error) {
	rows, err := decodeTopLevelJSONArray(raw, label)
	if err != nil {
		return nil, err
	}
	out := make([]rawArray, 0, len(rows))
	for i, row := range rows {
		arr, err := parseRowCandidate(row, label, i)
		if err != nil {
			return nil, err
		}
		out = append(out, arr)
	}
	return out, nil
}

func (a rawArray) at(i int) (json.RawMessage, error) {
	if i < 0 || i >= len(a) {
		return nil, fmt.Errorf("missing index %d (row has %d fields)", i, len(a))
	}
	return a[i], nil
}

func (a rawArray) optStr(i int) (*string, error) {
	raw, err := a.at(i)
	if err != nil {
		return nil, err
	}
	trimmed := trimJSONWhitespace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return nil, fmt.Errorf("field %d is not a string", i)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return nil, fmt.Errorf("field %d is not a valid string", i)
	}
	return &s, nil
}

func (a rawArray) str(i int) (string, error) {
	p, err := a.optStr(i)
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", nil
	}
	return *p, nil
}

func (a rawArray) optInt(i int) (*int64, error) {
	raw, err := a.at(i)
	if err != nil {
		return nil, err
	}
	trimmed := trimJSONWhitespace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	n, err := jsonstrict.ParseExactInt64(trimmed)
	if err != nil {
		return nil, fmt.Errorf("field %d is not an exact integer", i)
	}
	return &n, nil
}

// optFlexInt accepts either an exact JSON integer or a JSON string containing an
// exact base-10 integer (some REec detail vectors encode numeric codes as strings).
func (a rawArray) optFlexInt(i int) (*int64, error) {
	raw, err := a.at(i)
	if err != nil {
		return nil, err
	}
	trimmed := trimJSONWhitespace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, fmt.Errorf("field %d is not a valid integer string", i)
		}
		n, err := jsonstrict.ParseExactInt64([]byte(trimJSONWhitespace([]byte(s))))
		if err != nil {
			return nil, fmt.Errorf("field %d is not an exact integer", i)
		}
		return &n, nil
	}
	n, err := jsonstrict.ParseExactInt64(trimmed)
	if err != nil {
		return nil, fmt.Errorf("field %d is not an exact integer", i)
	}
	return &n, nil
}

func (a rawArray) optFlag(i int) (*bool, error) {
	raw, err := a.at(i)
	if err != nil {
		return nil, err
	}
	trimmed := trimJSONWhitespace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, fmt.Errorf("field %d is not a 0/1 flag", i)
		}
		switch strings.TrimSpace(s) {
		case "true", "1":
			v := true
			return &v, nil
		case "false", "0":
			v := false
			return &v, nil
		default:
			return nil, fmt.Errorf("field %d is not a 0/1 flag", i)
		}
	}
	switch {
	case bytes.Equal(trimmed, []byte("true")):
		v := true
		return &v, nil
	case bytes.Equal(trimmed, []byte("false")):
		v := false
		return &v, nil
	}
	n, err := jsonstrict.ParseExactInt64(trimmed)
	if err != nil {
		return nil, fmt.Errorf("field %d is not a 0/1 flag", i)
	}
	if n != 0 && n != 1 {
		return nil, fmt.Errorf("field %d flag value is outside 0/1", i)
	}
	v := n == 1
	return &v, nil
}

// madridLocation is the zone REec uses for its milestone timestamps.
var madridLocation = sync.OnceValues(func() (*time.Location, error) {
	return time.LoadLocation("Europe/Madrid")
})

func (a rawArray) madridTime(i int, layout string) (*string, error) {
	n, err := a.optFlexInt(i)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, nil
	}
	if *n < 0 {
		return nil, fmt.Errorf("field %d timestamp is negative", i)
	}
	loc, err := madridLocation()
	if err != nil {
		return nil, fmt.Errorf("field %d: Europe/Madrid time zone is unavailable", i)
	}
	formatted := time.UnixMilli(*n).In(loc).Format(layout)
	return &formatted, nil
}

// civilDate reads a milestone date. REec stores it as midnight in Europe/Madrid, so the
// calendar day is only correct in that zone.
func (a rawArray) civilDate(i int) (*string, error) { return a.madridTime(i, time.DateOnly) }

// instant reads a real timestamp and keeps its Europe/Madrid offset.
func (a rawArray) instant(i int) (*string, error) { return a.madridTime(i, time.RFC3339) }

// scalarString accepts either a JSON string or an exact JSON integer.
func (a rawArray) scalarString(i int) (string, error) {
	raw, err := a.at(i)
	if err != nil {
		return "", err
	}
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", fmt.Errorf("field %d is missing", i)
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", fmt.Errorf("field %d is not a valid string", i)
		}
		return s, nil
	}
	n, err := jsonstrict.ParseExactInt64(trimmed)
	if err != nil {
		return "", fmt.Errorf("field %d is neither a string nor an exact integer", i)
	}
	return strconv.FormatInt(n, 10), nil
}

// stringsPipe splits a pipe-delimited upstream field into trimmed non-empty values.
func (a rawArray) stringsPipe(i int) ([]string, error) {
	s, err := a.str(i)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	parts := strings.Split(s, "|")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
