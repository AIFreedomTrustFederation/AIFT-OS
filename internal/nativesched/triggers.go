package nativesched

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"time"
)

// maxCalendarScanDays bounds calendar evaluation after long downtime. Older
// due instants are counted as missed and handled by the missed-run policy;
// they are never materialized as an unbounded backlog.
const maxCalendarScanDays = 400

// OccurrenceID derives a stable identity from the canonical JSON encoding of
// [scheduleId, scheduleRevision, triggerKind, triggerIdentity]. JSON array
// encoding makes the serialization unambiguous (no delimiter collisions).
func OccurrenceID(scheduleID string, revision int64, triggerKind, triggerIdentity string) string {
	raw, _ := json.Marshal([]string{scheduleID, strconv.FormatInt(revision, 10), triggerKind, triggerIdentity})
	sum := sha256.Sum256(raw)
	return "occ-" + hex.EncodeToString(sum[:])
}

// intervalDue returns due instants in (after, until] for an interval anchored
// at anchor, computed arithmetically from the durable anchor (never from the
// previous tick's wall clock), plus the total number of such instants. Only the
// latest `keep` instants are returned, oldest first.
func intervalDue(anchor, after, until time.Time, every time.Duration, keep int) ([]time.Time, int) {
	if !until.After(after) || every <= 0 {
		return nil, 0
	}
	k := func(t time.Time) int64 {
		d := t.Sub(anchor)
		if d < 0 {
			return -1 // anchor itself is the first instant (k = 0)
		}
		return int64(d / every)
	}
	first := k(after) + 1
	last := k(until)
	if last < first {
		return nil, 0
	}
	total := int(last - first + 1)
	if keep > total {
		keep = total
	}
	out := make([]time.Time, 0, keep)
	for i := last - int64(keep) + 1; i <= last; i++ {
		out = append(out, anchor.Add(time.Duration(i)*every))
	}
	return out, total
}

// calendarInstant resolves a local wall-clock time on one civil date under the
// declared gap (nonexistent local time) and fold (repeated local time) policy.
func calendarInstant(y int, mo time.Month, d, hh, mm int, loc *time.Location, gap, fold string) (time.Time, bool) {
	t := time.Date(y, mo, d, hh, mm, 0, 0, loc)
	if t.Hour() != hh || t.Minute() != mm || t.Day() != d {
		// The wall time does not exist (spring-forward gap). time.Date has
		// normalized it forward to the first valid instant.
		if gap == "skip" {
			return time.Time{}, false
		}
		// next_valid: read the wall time with the offset in force before the
		// gap, which lands the same distance past the transition (02:30 in a
		// 02:00->03:00 jump becomes 03:30), independent of how time.Date
		// normalized it.
		_, before := t.Add(-6 * time.Hour).Zone()
		return time.Date(y, mo, d, hh, mm, 0, 0, time.FixedZone("", before)).In(loc), true
	}
	same := func(c time.Time) bool {
		cy, cm, cd := c.Date()
		return cy == y && cm == mo && cd == d && c.Hour() == hh && c.Minute() == mm
	}
	earlier, later := t, t
	for _, delta := range []time.Duration{-3 * time.Hour, -2 * time.Hour, -time.Hour, -30 * time.Minute} {
		if c := t.Add(delta); same(c) && c.Before(earlier) {
			earlier = c
		}
	}
	for _, delta := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour} {
		if c := t.Add(delta); same(c) && c.After(later) {
			later = c
		}
	}
	if fold == "second" {
		return later, true
	}
	return earlier, true
}

// calendarDue returns calendar due instants in (after, until], latest `keep`
// oldest first, and the total count within the bounded scan window.
func calendarDue(tr Trigger, after, until time.Time, keep int) ([]time.Time, int, error) {
	loc, err := time.LoadLocation(tr.Timezone)
	if err != nil {
		return nil, 0, err
	}
	if !until.After(after) {
		return nil, 0, nil
	}
	hh, _ := strconv.Atoi(tr.LocalTime[:2])
	mm, _ := strconv.Atoi(tr.LocalTime[3:])
	days := map[int]bool{}
	for _, d := range tr.DaysOfWeek {
		days[d] = true
	}
	start := after
	if floor := until.Add(-maxCalendarScanDays * 24 * time.Hour); start.Before(floor) {
		start = floor
	}
	cur := start.In(loc)
	day := time.Date(cur.Year(), cur.Month(), cur.Day(), 12, 0, 0, 0, loc)
	end := until.In(loc)
	endDay := time.Date(end.Year(), end.Month(), end.Day(), 12, 0, 0, 0, loc)
	var all []time.Time
	for !day.After(endDay) {
		iso := int(day.Weekday())
		if iso == 0 {
			iso = 7
		}
		if days[iso] {
			if t, ok := calendarInstant(day.Year(), day.Month(), day.Day(), hh, mm, loc, tr.GapPolicy, tr.FoldPolicy); ok {
				if t.After(after) && !t.After(until) {
					all = append(all, t.UTC())
				}
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	total := len(all)
	if keep < total {
		all = all[total-keep:]
	}
	return all, total, nil
}

// applyMissedPolicy decides which due instants become occurrences. One due
// instant is on time and always materialized. When more than one instant is
// due (downtime, clock jump), the declared policy decides: skip drops them,
// coalesce keeps the latest, bounded_catch_up keeps at most maxCatchUp latest.
func applyMissedPolicy(due []time.Time, total int, rc Recovery) (keep []time.Time, skipped int) {
	if total <= 1 {
		return due, 0
	}
	n := 0
	switch rc.MissedRuns {
	case "coalesce":
		n = 1
	case "bounded_catch_up":
		n = rc.MaxCatchUp
	}
	if n > len(due) {
		n = len(due)
	}
	return due[len(due)-n:], total - n
}
