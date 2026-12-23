package cron

import (
	"testing"
	"time"
)

func TestParseAndNext(t *testing.T) {
	utc := time.UTC

	tests := []struct {
		name string
		expr string
		from time.Time
		want time.Time
	}{
		{
			name: "every minute",
			expr: "* * * * *",
			from: time.Date(2026, 3, 10, 12, 34, 45, 0, utc),
			want: time.Date(2026, 3, 10, 12, 35, 0, 0, utc),
		},
		{
			name: "daily 03:30 before trigger",
			expr: "30 3 * * *",
			from: time.Date(2026, 3, 10, 3, 0, 0, 0, utc),
			want: time.Date(2026, 3, 10, 3, 30, 0, 0, utc),
		},
		{
			name: "daily 03:30 on exact minute advances to next day",
			expr: "30 3 * * *",
			from: time.Date(2026, 3, 10, 3, 30, 0, 0, utc),
			want: time.Date(2026, 3, 11, 3, 30, 0, 0, utc),
		},
		{
			name: "step every 15 minutes",
			expr: "*/15 * * * *",
			from: time.Date(2026, 3, 10, 10, 16, 0, 0, utc),
			want: time.Date(2026, 3, 10, 10, 30, 0, 0, utc),
		},
		{
			name: "weekdays mon-fri skips weekend",
			expr: "0 9 * * mon-fri",
			from: time.Date(2026, 3, 13, 10, 0, 0, 0, utc), // Friday 10:00
			want: time.Date(2026, 3, 16, 9, 0, 0, 0, utc),  // Monday 09:00
		},
		{
			name: "sunday as 7",
			expr: "0 4 * * 7",
			from: time.Date(2026, 3, 14, 12, 0, 0, 0, utc), // Saturday
			want: time.Date(2026, 3, 15, 4, 0, 0, 0, utc),  // Sunday
		},
		{
			name: "vixie OR when both dom and dow restricted",
			expr: "0 0 15 * mon",
			from: time.Date(2026, 3, 14, 12, 0, 0, 0, utc), // Sat Mar 14 -> Sun Mar 15 matches dom=15
			want: time.Date(2026, 3, 15, 0, 0, 0, 0, utc),
		},
		{
			name: "month name",
			expr: "0 0 1 jan *",
			from: time.Date(2026, 3, 10, 0, 0, 0, 0, utc),
			want: time.Date(2027, 1, 1, 0, 0, 0, 0, utc),
		},
		{
			name: "@daily descriptor",
			expr: "@daily",
			from: time.Date(2026, 3, 10, 0, 1, 0, 0, utc),
			want: time.Date(2026, 3, 11, 0, 0, 0, 0, utc),
		},
		{
			name: "@every 30m",
			expr: "@every 30m",
			from: time.Date(2026, 3, 10, 10, 0, 15, 0, utc),
			want: time.Date(2026, 3, 10, 10, 30, 15, 0, utc),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Parse(tc.expr)
			if err != nil {
				t.Fatalf("Parse(%q) unexpected error: %v", tc.expr, err)
			}
			got := s.Next(tc.from, utc)
			if !got.Equal(tc.want) {
				t.Fatalf("Next(%s) = %s, want %s", tc.from, got, tc.want)
			}
		})
	}
}

func TestNextNAndTimezone(t *testing.T) {
	loc, err := LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	s, err := Parse("0 9 * * *")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	from := time.Date(2026, 3, 10, 8, 0, 0, 0, loc)
	runs := s.NextN(from, loc, 3)
	if len(runs) != 3 {
		t.Fatalf("got %d runs, want 3", len(runs))
	}
	for i, r := range runs {
		if r.Hour() != 9 || r.Minute() != 0 || r.Day() != 10+i {
			t.Fatalf("run[%d] = %s, unexpected", i, r)
		}
	}
}

func TestParseInvalid(t *testing.T) {
	bad := []string{
		"",
		"* * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * * 13 *",
		"* * * * 8",
		"*/0 * * * *",
		"5-2 * * * *",
		"@every 10s",
		"@every nope",
	}
	for _, expr := range bad {
		if _, err := Parse(expr); err == nil {
			t.Errorf("Parse(%q) succeeded, expected error", expr)
		}
	}
}
