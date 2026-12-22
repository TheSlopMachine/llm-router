package calendar

import "time"

// Tier is the bucket width of a stored history. Every value counts once in
// each tier, so a query must read exactly one of them.
type Tier string

const (
	TierMinute Tier = "1m"
	TierHour   Tier = "1h"
	TierDay    Tier = "1d"
)

// Tiers lists the tiers from fine to coarse.
var Tiers = []Tier{TierMinute, TierHour, TierDay}

// Retention of the two fine tiers. The day tier has a configured one.
const (
	minuteRetention = 2 * time.Hour
	hourRetention   = 62 * 24 * time.Hour
)

// Retention returns how long a tier keeps its buckets. longest is the
// configured retention of the day tier, which bounds the others.
func (tier Tier) Retention(longest time.Duration) time.Duration {
	switch tier {
	case TierMinute:
		return min(minuteRetention, longest)
	case TierHour:
		return min(hourRetention, longest)
	default:
		return longest
	}
}

// TierStart is the start of the bucket that holds the moment in a tier.
func (c Calendar) TierStart(tier Tier, moment time.Time) time.Time {
	switch tier {
	case TierHour:
		return c.HourStart(moment)
	case TierDay:
		return c.DayStart(moment)
	default:
		return moment.Truncate(time.Minute)
	}
}

// Tier picks the tier that serves the span: the finest one that is not finer
// than needed and still holds the whole span. Coarse reports that its
// buckets are wider than the bins, so a value lands in the bin where its
// bucket starts.
func (span Span) Tier(now time.Time) (tier Tier, coarse bool) {
	switch {
	case span.BinWidth == BinMinute && !span.From.Before(now.Add(-minuteRetention)):
		return TierMinute, false
	case span.Period != Year && !span.From.Before(now.Add(-hourRetention)):
		return TierHour, span.BinWidth == BinMinute
	default:
		return TierDay, span.BinWidth != BinDay
	}
}

// BinIndex returns the bin that holds the moment. The moment must not lie
// before the first bin.
func (span Span) BinIndex(moment time.Time) int {
	low, high := 0, len(span.Bins)
	for low < high {
		middle := (low + high) / 2
		if span.Bins[middle].After(moment) {
			high = middle
		} else {
			low = middle + 1
		}
	}
	return low - 1
}
