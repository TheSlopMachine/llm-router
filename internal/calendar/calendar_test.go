package calendar

import (
	"errors"
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return location
}

func TestSpanBounds(t *testing.T) {
	berlin := zone(t, "Europe/Berlin")
	// A Tuesday.
	now := time.Date(2026, 12, 22, 10, 15, 30, 0, berlin)
	at := func(year int, month time.Month, day, hour int) time.Time {
		return time.Date(year, month, day, hour, 0, 0, 0, berlin)
	}
	tests := []struct {
		name      string
		period    Period
		offset    int
		weekStart time.Weekday
		from, to  time.Time
		width     BinWidth
		bins      int
	}{
		{"this hour", Hour, 0, time.Monday, at(2026, 12, 22, 10), at(2026, 12, 22, 11), BinMinute, 60},
		{"hour before midnight", Hour, -11, time.Monday, at(2026, 12, 21, 23), at(2026, 12, 22, 0), BinMinute, 60},
		{"this day", Day, 0, time.Monday, at(2026, 12, 22, 0), at(2026, 12, 23, 0), BinHour, 24},
		{"day of the month before", Day, -22, time.Monday, at(2026, 11, 30, 0), at(2026, 12, 1, 0), BinHour, 24},
		{"week from Monday", Week, 0, time.Monday, at(2026, 12, 21, 0), at(2026, 12, 28, 0), BinFourHours, 42},
		{"week from Tuesday", Week, 0, time.Tuesday, at(2026, 12, 22, 0), at(2026, 12, 29, 0), BinFourHours, 42},
		{"week from Wednesday", Week, 0, time.Wednesday, at(2026, 12, 16, 0), at(2026, 12, 23, 0), BinFourHours, 42},
		{"week from Thursday", Week, 0, time.Thursday, at(2026, 12, 17, 0), at(2026, 12, 24, 0), BinFourHours, 42},
		{"week from Friday", Week, 0, time.Friday, at(2026, 12, 18, 0), at(2026, 12, 25, 0), BinFourHours, 42},
		{"week from Saturday", Week, 0, time.Saturday, at(2026, 12, 19, 0), at(2026, 12, 26, 0), BinFourHours, 42},
		{"week from Sunday", Week, 0, time.Sunday, at(2026, 12, 20, 0), at(2026, 12, 27, 0), BinFourHours, 42},
		{"previous week", Week, -1, time.Monday, at(2026, 12, 14, 0), at(2026, 12, 21, 0), BinFourHours, 42},
		{"this month", Month, 0, time.Monday, at(2026, 12, 1, 0), at(2027, 1, 1, 0), BinDay, 31},
		{"February", Month, -10, time.Monday, at(2026, 2, 1, 0), at(2026, 3, 1, 0), BinDay, 28},
		{"month of the year before", Month, -12, time.Monday, at(2025, 12, 1, 0), at(2026, 1, 1, 0), BinDay, 31},
		{"this year", Year, 0, time.Monday, at(2026, 1, 1, 0), at(2027, 1, 1, 0), BinDay, 365},
		{"leap year", Year, -2, time.Monday, at(2024, 1, 1, 0), at(2025, 1, 1, 0), BinDay, 366},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			span, err := Calendar{Location: berlin, WeekStart: test.weekStart}.Span(test.period, test.offset, now)
			if err != nil {
				t.Fatal(err)
			}
			if !span.From.Equal(test.from) || !span.To.Equal(test.to) {
				t.Errorf("got %v to %v, want %v to %v", span.From, span.To, test.from, test.to)
			}
			if span.BinWidth != test.width || len(span.Bins) != test.bins {
				t.Errorf("got %d bins of %s, want %d of %s", len(span.Bins), span.BinWidth, test.bins, test.width)
			}
			checkBins(t, span)
		})
	}
}

// checkBins checks that the bins cover the span in rising order.
func checkBins(t *testing.T, span Span) {
	t.Helper()
	if len(span.Bins) == 0 || !span.Bins[0].Equal(span.From) {
		t.Fatalf("bins do not start at %v: %v", span.From, span.Bins)
	}
	for index := 1; index < len(span.Bins); index++ {
		if !span.Bins[index].After(span.Bins[index-1]) {
			t.Fatalf("bin %d at %v is not after %v", index, span.Bins[index], span.Bins[index-1])
		}
	}
	if !span.Bins[len(span.Bins)-1].Before(span.To) {
		t.Fatalf("last bin %v is not before %v", span.Bins[len(span.Bins)-1], span.To)
	}
}

func TestClockChangeDays(t *testing.T) {
	tests := []struct {
		zone string
		day  time.Time
		bins int
		span time.Duration
	}{
		{"Europe/Berlin", time.Date(2026, 3, 29, 12, 0, 0, 0, time.UTC), 23, 23 * time.Hour},
		{"Europe/Berlin", time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC), 25, 25 * time.Hour},
		// Midnight is skipped: the day starts at 01:00.
		{"America/Santiago", time.Date(2026, 9, 6, 15, 0, 0, 0, time.UTC), 23, 23 * time.Hour},
		// 00:00 to 01:00 happens twice. Cuba canceled the 2026-11-01 fall-back (tzdata 2026f).
		{"America/Havana", time.Date(2025, 11, 2, 15, 0, 0, 0, time.UTC), 25, 25 * time.Hour},
		// The clock moves by 30 minutes at 02:00.
		{"Australia/Lord_Howe", time.Date(2026, 10, 4, 3, 0, 0, 0, time.UTC), 24, 23*time.Hour + 30*time.Minute},
	}
	for _, test := range tests {
		t.Run(test.zone+" "+test.day.Format(time.DateOnly), func(t *testing.T) {
			calendar := Calendar{Location: zone(t, test.zone), WeekStart: time.Monday}
			span, err := calendar.Span(Day, 0, test.day)
			if err != nil {
				t.Fatal(err)
			}
			if got := span.To.Sub(span.From); got != test.span {
				t.Errorf("day %v to %v lasts %v, want %v", span.From, span.To, got, test.span)
			}
			if len(span.Bins) != test.bins {
				t.Errorf("got %d bins, want %d: %v", len(span.Bins), test.bins, span.Bins)
			}
			checkBins(t, span)
			week, err := calendar.Span(Week, 0, test.day)
			if err != nil {
				t.Fatal(err)
			}
			if len(week.Bins) != 42 {
				t.Errorf("week has %d bins, want 42", len(week.Bins))
			}
			checkBins(t, week)
		})
	}
}

func TestHoursFollowTheLocalClock(t *testing.T) {
	moment := time.Date(2026, 12, 22, 10, 50, 0, 0, time.UTC)
	tests := []struct {
		zone string
		want time.Time
	}{
		{"Europe/Berlin", time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)},
		{"Asia/Kolkata", time.Date(2026, 12, 22, 10, 30, 0, 0, time.UTC)},
		{"Asia/Kathmandu", time.Date(2026, 12, 22, 10, 15, 0, 0, time.UTC)},
	}
	for _, test := range tests {
		calendar := Calendar{Location: zone(t, test.zone)}
		if got := calendar.HourStart(moment); !got.Equal(test.want) {
			t.Errorf("%s: got %v, want %v", test.zone, got.UTC(), test.want)
		}
		if got := calendar.NextHour(moment); !got.Equal(test.want.Add(time.Hour)) {
			t.Errorf("%s: next hour %v, want %v", test.zone, got.UTC(), test.want.Add(time.Hour))
		}
	}
}

// TestHoursAndDaysTile walks two years of hours in zones with every kind of
// offset and clock change: no hour may overlap another or cross a day.
func TestHoursAndDaysTile(t *testing.T) {
	for _, name := range []string{"UTC", "Europe/Berlin", "Asia/Kolkata", "Asia/Kathmandu", "America/St_Johns", "America/Santiago", "America/Havana", "Australia/Lord_Howe"} {
		t.Run(name, func(t *testing.T) {
			calendar := Calendar{Location: zone(t, name)}
			start := calendar.DayStart(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
			end := start.AddDate(2, 0, 0)
			for start.Before(end) {
				next := calendar.NextHour(start)
				if !next.After(start) || next.Sub(start) > time.Hour {
					t.Fatalf("hour %v is followed by %v", start, next)
				}
				last := next.Add(-time.Nanosecond)
				if got := calendar.HourStart(last); !got.Equal(start) {
					t.Fatalf("%v belongs to hour %v, want %v", last, got, start)
				}
				if first, second := calendar.DayStart(start), calendar.DayStart(last); !first.Equal(second) {
					t.Fatalf("hour %v crosses from day %v to %v", start, first, second)
				}
				start = next
			}
		})
	}
}

func TestSpanRejectsBadParameters(t *testing.T) {
	calendar := Calendar{Location: time.UTC}
	for _, offset := range []int{1, minOffset - 1} {
		if _, err := calendar.Span(Day, offset, time.Now()); !errors.Is(err, ErrOffsetInvalid) {
			t.Errorf("offset %d: got %v", offset, err)
		}
	}
	if _, err := calendar.Span("28d", 0, time.Now()); !errors.Is(err, ErrPeriodUnknown) {
		t.Errorf("unknown period: got %v", err)
	}
	if _, err := ParsePeriod("1d"); !errors.Is(err, ErrPeriodUnknown) {
		t.Errorf("parse: got %v", err)
	}
}

func TestRangeAndParseBound(t *testing.T) {
	berlin := zone(t, "Europe/Berlin")
	cal := Calendar{Location: berlin, WeekStart: time.Monday}

	tests := []struct {
		name     string
		fromRaw  string
		toRaw    string
		width    BinWidth
		wantBins int
	}{
		{"single date", "2026-12-22", "2026-12-22", BinHour, 24},
		{"two dates", "2026-12-21", "2026-12-22", BinHour, 48},
		{"five dates", "2026-12-18", "2026-12-22", BinFourHours, 30},
		{"twenty dates", "2026-12-01", "2026-12-20", BinDay, 20},
		{"one hour rfc3339", "2026-12-22T10:00:00+01:00", "2026-12-22T11:00:00+01:00", BinMinute, 60},
		{"dst spring forward day", "2026-03-29", "2026-03-29", BinHour, 23},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			from, err := cal.ParseBound(test.fromRaw, false)
			if err != nil {
				t.Fatalf("parse from: %v", err)
			}
			to, err := cal.ParseBound(test.toRaw, true)
			if err != nil {
				t.Fatalf("parse to: %v", err)
			}
			span, err := cal.Range(from, to)
			if err != nil {
				t.Fatalf("range: %v", err)
			}
			if span.Period != Custom || span.BinWidth != test.width || len(span.Bins) != test.wantBins {
				t.Fatalf("got period=%s width=%s bins=%d, want custom/%s/%d", span.Period, span.BinWidth, len(span.Bins), test.width, test.wantBins)
			}
			checkBins(t, span)
		})
	}

	// Reject inverted, invalid, and overly long ranges.
	if _, err := cal.ParseBound("not-a-date", false); !errors.Is(err, ErrRangeInvalid) {
		t.Errorf("bad bound: got %v", err)
	}
	day := time.Date(2026, 12, 22, 0, 0, 0, 0, berlin)
	if _, err := cal.Range(day, day); !errors.Is(err, ErrRangeInvalid) {
		t.Errorf("empty range: got %v", err)
	}
	if _, err := cal.Range(day, day.AddDate(6, 0, 0)); !errors.Is(err, ErrRangeInvalid) {
		t.Errorf("oversized range: got %v", err)
	}
}
