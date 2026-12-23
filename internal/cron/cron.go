package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule represents a parsed crontab expression or @every interval.
type Schedule struct {
	expr        string
	every       time.Duration
	minute      uint64
	hour        uint64
	dom         uint64
	month       uint64
	dow         uint64
	domWildcard bool
	dowWildcard bool
}

var monthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4,
	"may": 5, "jun": 6, "jul": 7, "aug": 8,
	"sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dowNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3,
	"thu": 4, "fri": 5, "sat": 6,
}

// Parse parses a standard 5-field crontab expression or descriptor:
//
//	minute (0-59) hour (0-23) dom (1-31) month (1-12) dow (0-7, 0 and 7 = Sun)
//
// Supported descriptors: @yearly, @annually, @monthly, @weekly, @daily,
// @midnight, @hourly, and @every <duration> (minimum 1m).
func Parse(expr string) (*Schedule, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, fmt.Errorf("cron expression is empty")
	}

	lower := strings.ToLower(trimmed)
	switch {
	case lower == "@yearly" || lower == "@annually":
		trimmed = "0 0 1 1 *"
	case lower == "@monthly":
		trimmed = "0 0 1 * *"
	case lower == "@weekly":
		trimmed = "0 0 * * 0"
	case lower == "@daily" || lower == "@midnight":
		trimmed = "0 0 * * *"
	case lower == "@hourly":
		trimmed = "0 * * * *"
	case strings.HasPrefix(lower, "@every "):
		rawDur := strings.TrimSpace(trimmed[len("@every "):])
		d, err := time.ParseDuration(rawDur)
		if err != nil {
			return nil, fmt.Errorf("invalid @every duration %q: %w", rawDur, err)
		}
		if d < time.Minute {
			return nil, fmt.Errorf("@every duration must be at least 1m (got %s)", d)
		}
		return &Schedule{expr: expr, every: d}, nil
	}

	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return nil, fmt.Errorf("expected 5 fields (minute hour dom month dow), got %d", len(fields))
	}

	minute, _, err := parseField(fields[0], 0, 59, nil, false)
	if err != nil {
		return nil, fmt.Errorf("minute field %q: %w", fields[0], err)
	}
	hour, _, err := parseField(fields[1], 0, 23, nil, false)
	if err != nil {
		return nil, fmt.Errorf("hour field %q: %w", fields[1], err)
	}
	dom, domWild, err := parseField(fields[2], 1, 31, nil, false)
	if err != nil {
		return nil, fmt.Errorf("day-of-month field %q: %w", fields[2], err)
	}
	month, _, err := parseField(fields[3], 1, 12, monthNames, false)
	if err != nil {
		return nil, fmt.Errorf("month field %q: %w", fields[3], err)
	}
	dow, dowWild, err := parseField(fields[4], 0, 7, dowNames, true)
	if err != nil {
		return nil, fmt.Errorf("day-of-week field %q: %w", fields[4], err)
	}

	return &Schedule{
		expr:        expr,
		minute:      minute,
		hour:        hour,
		dom:         dom,
		month:       month,
		dow:         dow,
		domWildcard: domWild,
		dowWildcard: dowWild,
	}, nil
}

// LoadLocation resolves an optional IANA timezone name; empty or "Local" uses time.Local.
func LoadLocation(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" || strings.EqualFold(tz, "local") {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", tz, err)
	}
	return loc, nil
}

// Next returns the next activation time strictly after from, in loc.
// Returns zero time if no match exists within 5 years.
func (s *Schedule) Next(from time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	if s.every > 0 {
		return from.In(loc).Truncate(time.Second).Add(s.every)
	}

	// Start at the next whole minute after from.
	t := from.In(loc).Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)

	for t.Before(limit) {
		if (s.month & (1 << uint(t.Month()))) == 0 {
			// Advance to the 1st of next month at 00:00.
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.dayMatches(t) {
			// Advance to next day at 00:00.
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if (s.hour & (1 << uint(t.Hour()))) == 0 {
			// Advance to the next hour (handles DST safely by adding to truncated hour).
			t = t.Add(time.Duration(60-t.Minute()) * time.Minute)
			continue
		}
		if (s.minute & (1 << uint(t.Minute()))) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// NextN returns the next n fire times strictly after from, in loc.
func (s *Schedule) NextN(from time.Time, loc *time.Location, n int) []time.Time {
	if n <= 0 {
		return nil
	}
	out := make([]time.Time, 0, n)
	cur := from
	for len(out) < n {
		nxt := s.Next(cur, loc)
		if nxt.IsZero() {
			break
		}
		out = append(out, nxt)
		cur = nxt
	}
	return out
}

// dayMatches implements standard Vixie cron semantics:
// If both dom and dow are restricted (non-wildcard), either matching satisfies the day.
// If only one is restricted, that one must match.
func (s *Schedule) dayMatches(t time.Time) bool {
	domMatch := (s.dom & (1 << uint(t.Day()))) != 0
	dowMatch := (s.dow & (1 << uint(t.Weekday()))) != 0
	if !s.domWildcard && !s.dowWildcard {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

func parseField(field string, minVal, maxVal int, names map[string]int, foldSevenToZero bool) (uint64, bool, error) {
	if field == "*" {
		return rangeBits(minVal, maxVal, 1, foldSevenToZero), true, nil
	}

	var bits uint64
	parts := strings.Split(field, ",")
	for _, part := range parts {
		if part == "" {
			return 0, false, fmt.Errorf("empty list element")
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			pieces := strings.Split(part, "/")
			if len(pieces) != 2 || pieces[1] == "" {
				return 0, false, fmt.Errorf("invalid step syntax %q", part)
			}
			var err error
			step, err = strconv.Atoi(pieces[1])
			if err != nil || step <= 0 {
				return 0, false, fmt.Errorf("step must be a positive integer in %q", part)
			}
			rangePart = pieces[0]
		}

		var start, end int
		switch {
		case rangePart == "*":
			start = minVal
			end = maxVal
			if foldSevenToZero && end == 7 {
				end = 6
			}
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return 0, false, fmt.Errorf("invalid range %q", rangePart)
			}
			var err error
			start, err = parseValue(bounds[0], minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			end, err = parseValue(bounds[1], minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			if start > end {
				return 0, false, fmt.Errorf("range start %d > end %d in %q", start, end, rangePart)
			}
		default:
			var err error
			start, err = parseValue(rangePart, minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			if strings.Contains(part, "/") {
				end = maxVal
				if foldSevenToZero && end == 7 {
					end = 6
				}
			} else {
				end = start
			}
		}

		bits |= rangeBits(start, end, step, foldSevenToZero)
	}
	if bits == 0 {
		return 0, false, fmt.Errorf("field matches no values")
	}
	return bits, false, nil
}

func parseValue(raw string, minVal, maxVal int, names map[string]int) (int, error) {
	if names != nil {
		if v, ok := names[strings.ToLower(raw)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q", raw)
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("value %d out of range [%d..%d]", v, minVal, maxVal)
	}
	return v, nil
}

func rangeBits(start, end, step int, foldSevenToZero bool) uint64 {
	var bits uint64
	for v := start; v <= end; v += step {
		b := v
		if foldSevenToZero && b == 7 {
			b = 0
		}
		bits |= 1 << uint(b)
	}
	return bits
}
