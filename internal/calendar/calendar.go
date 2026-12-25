// Package calendar computes the calendar periods of the router: hours, days,
// weeks, months and years in one time zone, split into chart bins. Metrics,
// meters and budgets share it, so their periods always match.
package calendar

import (
	"errors"
	"fmt"
	"strings"
	"time"
	// Windows hosts and minimal images have no zone database.
	_ "time/tzdata"
)

// Errors of the calendar parameters. Match with errors.Is.
var (
	ErrPeriodUnknown  = errors.New("period must be one of hour, day, week, month, year")
	ErrOffsetInvalid  = errors.New("offset must be between -1000 and 0")
	ErrRangeInvalid   = errors.New("from must be before to and within 5 years")
	ErrZoneUnknown    = errors.New("unknown time zone")
	ErrWeekdayUnknown = errors.New("not a day of the week")
)

// LoadLocation reads an IANA zone name. Empty is the zone of the host.
func LoadLocation(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	location, err := time.LoadLocation(name)
	// "Local" would hide that the zone follows the host.
	if err != nil || location == time.Local {
		return nil, fmt.Errorf("%q: %w", name, ErrZoneUnknown)
	}
	return location, nil
}

// ParseWeekday reads an English day name in lower case.
func ParseWeekday(name string) (time.Weekday, error) {
	for day := time.Sunday; day <= time.Saturday; day++ {
		if name == WeekdayName(day) {
			return day, nil
		}
	}
	return 0, fmt.Errorf("%q: %w", name, ErrWeekdayUnknown)
}

// WeekdayName is the name ParseWeekday reads.
func WeekdayName(day time.Weekday) string { return strings.ToLower(day.String()) }

// minOffset bounds how far back a period can lie.
const minOffset = -1000

// maxRangeDuration caps custom ranges so bin counts stay bounded.
const maxRangeDuration = 5 * 366 * 24 * time.Hour

// Period is a calendar period.
type Period string

const (
	Hour   Period = "hour"
	Day    Period = "day"
	Week   Period = "week"
	Month  Period = "month"
	Year   Period = "year"
	Custom Period = "custom"
)

// ParsePeriod reads a period name.
func ParsePeriod(raw string) (Period, error) {
	switch period := Period(raw); period {
	case Hour, Day, Week, Month, Year:
		return period, nil
	}
	return "", fmt.Errorf("%q: %w", raw, ErrPeriodUnknown)
}

// BinWidth names the width of the bins of a period.
type BinWidth string

const (
	BinMinute    BinWidth = "1m"
	BinHour      BinWidth = "1h"
	BinFourHours BinWidth = "4h"
	BinDay       BinWidth = "1d"
)

// weekBinHours is the bin width of a week on the local clock.
const weekBinHours = 4

// Calendar computes periods in one time zone.
type Calendar struct {
	Location  *time.Location
	WeekStart time.Weekday
}

// Span is one period with its bins. A bin ends where the next one starts,
// and the last bin ends at To.
type Span struct {
	Period   Period
	From     time.Time
	To       time.Time
	BinWidth BinWidth
	Bins     []time.Time
}

// Span returns the period that lies offset periods from the one holding now.
// Offset 0 is the current period, -1 the previous one.
func (c Calendar) Span(period Period, offset int, now time.Time) (Span, error) {
	if offset > 0 || offset < minOffset {
		return Span{}, fmt.Errorf("%d: %w", offset, ErrOffsetInvalid)
	}
	span := Span{Period: period}
	switch period {
	case Hour:
		span.From = c.HourStart(now)
		for range -offset {
			span.From = c.HourStart(span.From.Add(-time.Nanosecond))
		}
		span.To = c.NextHour(span.From)
		span.BinWidth = BinMinute
		for start := span.From; start.Before(span.To); start = start.Add(time.Minute) {
			span.Bins = append(span.Bins, start)
		}
	case Day:
		year, month, day := now.In(c.Location).Date()
		span.From = c.date(year, month, day+offset)
		span.To = c.date(year, month, day+offset+1)
		span.BinWidth = BinHour
		for start := span.From; start.Before(span.To); start = c.NextHour(start) {
			span.Bins = append(span.Bins, start)
		}
	case Week:
		local := now.In(c.Location)
		year, month, day := local.Date()
		first := day - (int(local.Weekday())-int(c.WeekStart)+7)%7 + 7*offset
		span.From = c.date(year, month, first)
		span.To = c.date(year, month, first+7)
		span.BinWidth = BinFourHours
		for index := range 7 {
			span.Bins = append(span.Bins, c.date(year, month, first+index))
			for hour := weekBinHours; hour < 24; hour += weekBinHours {
				start := time.Date(year, month, first+index, hour, 0, 0, 0, c.Location)
				span.Bins = append(span.Bins, c.HourStart(start))
			}
		}
	case Month:
		year, month, _ := now.In(c.Location).Date()
		span.From = c.date(year, month+time.Month(offset), 1)
		span.To = c.date(year, month+time.Month(offset)+1, 1)
		span.BinWidth = BinDay
		span.Bins = c.days(span.From, span.To)
	case Year:
		year := now.In(c.Location).Year() + offset
		span.From = c.date(year, time.January, 1)
		span.To = c.date(year+1, time.January, 1)
		span.BinWidth = BinDay
		span.Bins = c.days(span.From, span.To)
	default:
		return Span{}, fmt.Errorf("%q: %w", period, ErrPeriodUnknown)
	}
	return span, nil
}

// ParseBound parses a custom range endpoint in the calendar's zone. A date
// ("YYYY-MM-DD") resolves to local midnight, or the start of the following day
// when endOfDay is true so date bounds are inclusive. Otherwise RFC3339 is read.
func (c Calendar) ParseBound(raw string, endOfDay bool) (time.Time, error) {
	if len(raw) == len(time.DateOnly) {
		if parsed, err := time.Parse(time.DateOnly, raw); err == nil {
			year, month, day := parsed.Date()
			if endOfDay {
				day++
			}
			return c.date(year, month, day), nil
		}
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.In(c.Location), nil
	}
	return time.Time{}, fmt.Errorf("%q: %w", raw, ErrRangeInvalid)
}

// Range returns a custom span covering [from, to) with a bin width chosen from
// its duration. From aligns down to the first bin so every timestamp in the
// span maps to a valid bin index.
func (c Calendar) Range(from, to time.Time) (Span, error) {
	if from.IsZero() || to.IsZero() || !from.Before(to) || to.Sub(from) > maxRangeDuration {
		return Span{}, fmt.Errorf("%v to %v: %w", from, to, ErrRangeInvalid)
	}
	localFrom := from.In(c.Location)
	localTo := to.In(c.Location)
	duration := localTo.Sub(localFrom)
	span := Span{Period: Custom, To: localTo}
	switch {
	case duration <= 2*time.Hour:
		span.From = localFrom.Truncate(time.Minute)
		span.BinWidth = BinMinute
		for start := span.From; start.Before(span.To); start = start.Add(time.Minute) {
			span.Bins = append(span.Bins, start)
		}
	case duration <= 48*time.Hour:
		span.From = c.HourStart(localFrom)
		span.BinWidth = BinHour
		for start := span.From; start.Before(span.To); start = c.NextHour(start) {
			span.Bins = append(span.Bins, start)
		}
	case duration <= 14*24*time.Hour:
		span.BinWidth = BinFourHours
		startDay := c.DayStart(localFrom)
		for day := startDay; day.Before(span.To); day = c.NextDay(day) {
			year, month, dayOfMonth := day.Date()
			slots := make([]time.Time, 0, 24/weekBinHours)
			slots = append(slots, day)
			for hour := weekBinHours; hour < 24; hour += weekBinHours {
				slot := c.HourStart(time.Date(year, month, dayOfMonth, hour, 0, 0, 0, c.Location))
				if slot.After(slots[len(slots)-1]) {
					slots = append(slots, slot)
				}
			}
			for index, slot := range slots {
				if !slot.Before(span.To) {
					break
				}
				next := c.NextDay(day)
				if index+1 < len(slots) {
					next = slots[index+1]
				}
				if !next.After(localFrom) {
					continue
				}
				if len(span.Bins) == 0 {
					span.From = slot
				}
				span.Bins = append(span.Bins, slot)
			}
		}
	default:
		span.From = c.DayStart(localFrom)
		span.BinWidth = BinDay
		span.Bins = c.days(span.From, span.To)
	}
	return span, nil
}

// days lists the starts of the local days from one day start to another.
func (c Calendar) days(from, to time.Time) []time.Time {
	var starts []time.Time
	for start := from; start.Before(to); start = c.NextDay(start) {
		starts = append(starts, start)
	}
	return starts
}

// HourStart returns the start of the local hour that holds the moment. In a
// zone with a 30 or 45 minute offset it is no whole hour in UTC.
func (c Calendar) HourStart(moment time.Time) time.Time {
	local := moment.In(c.Location)
	start := local.Add(-time.Duration(local.Minute())*time.Minute -
		time.Duration(local.Second())*time.Second - time.Duration(local.Nanosecond()))
	// A clock change inside the hour starts a new one: some zones shift by
	// 30 minutes, which would otherwise make two hours overlap.
	if change, _ := local.ZoneBounds(); change.After(start) {
		return change.In(c.Location)
	}
	return start
}

// NextHour returns the start of the local hour after the one that holds the
// moment.
func (c Calendar) NextHour(moment time.Time) time.Time {
	start := c.HourStart(moment)
	next := start.Add(time.Hour - time.Duration(start.Minute())*time.Minute)
	if _, change := start.ZoneBounds(); !change.IsZero() && change.Before(next) {
		return change.In(c.Location)
	}
	return next
}

// DayStart returns the start of the local day that holds the moment.
func (c Calendar) DayStart(moment time.Time) time.Time {
	year, month, day := moment.In(c.Location).Date()
	return c.date(year, month, day)
}

// NextDay returns the start of the local day after the one that holds the
// moment.
func (c Calendar) NextDay(moment time.Time) time.Time {
	year, month, day := moment.In(c.Location).Date()
	return c.date(year, month, day+1)
}

// date returns the first moment of a local day. Out-of-range months and days
// normalize as in time.Date.
func (c Calendar) date(year int, month time.Month, day int) time.Time {
	start := time.Date(year, month, day, 0, 0, 0, 0, c.Location)
	// Some zones change the clock at midnight. Where 00:00 is skipped,
	// time.Date may answer with the evening before.
	if start.Hour() >= 12 {
		if _, change := start.ZoneBounds(); !change.IsZero() {
			return change.In(c.Location)
		}
	}
	// Where 00:00 happens twice, the day starts at the first one.
	if change, _ := start.ZoneBounds(); !change.IsZero() && change.Equal(start) {
		_, before := start.Add(-time.Nanosecond).Zone()
		_, after := start.Zone()
		if earlier := start.Add(-time.Duration(before-after) * time.Second); before > after && earlier.Day() == start.Day() {
			return earlier
		}
	}
	return start
}
