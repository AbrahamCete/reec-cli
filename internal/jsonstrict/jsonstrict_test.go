package jsonstrict

import (
	"strings"
	"testing"
)

func TestValidateStrictJSON(t *testing.T) {
	lim := StrictLimits()
	deep := func(n int) string {
		return strings.Repeat(`{"a":`, n) + "1" + strings.Repeat("}", n)
	}

	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{name: "simple object", raw: `{"a":1,"b":[true,null,"x"]}`},
		{name: "escaped key duplicate", raw: `{"a":1,"\u0061":2}`, wantErr: "duplicate key"},
		{name: "case variant duplicate", raw: `{"euct":1,"EUCT":2}`, wantErr: "duplicate key"},
		{name: "unicode fold duplicate", raw: `{"rank":1,"ran\u212a":2}`, wantErr: "duplicate key"},
		{name: "similar distinct keys", raw: `{"id":1,"ids":2}`},
		{name: "nested duplicate", raw: `{"a":{"x":1,"x":2}}`, wantErr: "duplicate key"},
		{name: "unpaired high surrogate", raw: `{"s":"\uD800"}`, wantErr: "unpaired"},
		{name: "unpaired low surrogate", raw: `{"s":"\uDC00"}`, wantErr: "unpaired"},
		{name: "valid surrogate pair", raw: `{"s":"\uD83D\uDE00"}`},
		{name: "depth 64 root inclusive", raw: deep(64)},
		{name: "depth 65 rejected", raw: deep(65), wantErr: "depth"},
		{name: "trailing tokens", raw: `{"a":1} {"b":2}`, wantErr: "trailing"},
		{name: "invalid utf8", raw: "{\"s\":\"\xff\"}", wantErr: "UTF-8"},
		{name: "number too long", raw: `{"n":` + strings.Repeat("1", 129) + `}`, wantErr: "number"},
		{name: "malformed", raw: `{"a":}`, wantErr: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate([]byte(tt.raw), lim)
			if tt.wantErr == "" {
				if tt.name == "malformed" {
					if err == nil {
						t.Fatal("expected syntax error")
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}

	var sb strings.Builder
	sb.WriteByte('{')
	for i := 0; i < 260; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`"k`)
		sb.WriteString(strings.Repeat("x", i%3))
		sb.WriteString(string(rune('0' + i%10)))
		sb.WriteString(`":1`)
	}
	sb.WriteByte('}')
	if err := Validate([]byte(sb.String()), lim); err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("expected key related error for 260-key object, got %v", err)
	}
}

func TestParseExactInt64(t *testing.T) {
	good := map[string]int64{
		"0":                   0,
		"42":                  42,
		"-42":                 -42,
		"9223372036854775807": 9223372036854775807,
		" 7\n":                7,
	}
	for in, want := range good {
		got, err := ParseExactInt64([]byte(in))
		if err != nil || got != want {
			t.Fatalf("ParseExactInt64(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "1.5", "1e3", "01", "+1", "--1", "abc", "null", " "} {
		if _, err := ParseExactInt64([]byte(bad)); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
