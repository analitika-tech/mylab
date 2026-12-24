package jobs

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the IANA time zones, which the image needn't have

	"github.com/robfig/cron/v3"

	"github.com/analitika-tech/myLab/internal/master/apperr"
)

// The codes of a schedule's errors.
const (
	CodeScheduleInvalid = "schedule_invalid"
	CodeTimeZoneInvalid = "time_zone_invalid"
)

// DefaultTimeZone is a job's time zone when it names none.
const DefaultTimeZone = "UTC"

// PreviewCount is how many of a schedule's next times a preview and a job's
// next_runs show.
const PreviewCount = 5

// parser parses a standard cron expression of 5 fields, minute, hour, day
// of the month, month and day of the week, or a descriptor, with
// robfig/cron's parser: the master runs its own loop, not the package's
// scheduler.
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// descriptors are the descriptors that a schedule may be, besides 5 fields.
// @every, an interval, isn't one: jobs are calendar-shaped (P43).
var descriptors = []string{"@hourly", "@daily", "@weekly", "@monthly", "@yearly"}

// zoneName is the form of an IANA time zone's name, such as Europe/Sarajevo
// or Etc/GMT+1.
var zoneName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+\-]*(/[A-Za-z0-9_+\-]+)*$`)

// Schedule is a job's schedule: a cron expression, in a time zone.
type Schedule struct {
	// Spec is the cron expression, and Location its time zone.
	Spec     string
	Location *time.Location
	sched    cron.Schedule
}

// ParseSchedule parses a job's schedule, spec, in the time zone with the
// IANA name zone, UTC when it's "". A spec that isn't 5 fields or one of
// the descriptors, that has a seconds field, that is @every or names a time
// zone of its own, or that never comes, is a 422 CodeScheduleInvalid; a
// zone that isn't an IANA name, a 422 CodeTimeZoneInvalid.
func ParseSchedule(spec, zone string) (Schedule, error) {
	spec = strings.TrimSpace(spec)
	if err := checkSpec(spec); err != nil {
		return Schedule{}, err
	}
	sched, err := parser.Parse(spec)
	if err != nil {
		return Schedule{}, scheduleInvalid(err.Error())
	}
	loc, err := loadZone(zone)
	if err != nil {
		return Schedule{}, err
	}
	s := Schedule{Spec: spec, Location: loc, sched: sched}
	// A day that no month has, such as the 30th of February, never comes.
	if s.Next(time.Now()).IsZero() {
		return Schedule{}, scheduleInvalid("it names no time that comes, such as the 30th of February")
	}
	return s, nil
}

// checkSpec refuses what robfig/cron's parser takes, and a job's schedule
// doesn't: a time zone of its own, a descriptor other than descriptors, and
// anything but 5 fields.
func checkSpec(spec string) error {
	switch {
	case spec == "":
		return scheduleInvalid("is empty: give 5 fields, such as 0 2 * * *, or @daily")
	case strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "CRON_TZ="):
		return scheduleInvalid("names a time zone: give it as time_zone")
	case strings.HasPrefix(spec, "@"):
		if !slices.Contains(descriptors, spec) {
			return scheduleInvalid("isn't one of " + strings.Join(descriptors, ", ") + ": @every and intervals aren't schedules")
		}
		return nil
	}
	if n := len(strings.Fields(spec)); n != 5 {
		return scheduleInvalid("has " + strconv.Itoa(n) + " fields: give 5, minute, hour, day of the month, month and day of the week, without seconds")
	}
	return nil
}

// loadZone returns the time zone with the IANA name, or UTC for "".
func loadZone(name string) (*time.Location, error) {
	if name == "" {
		name = DefaultTimeZone
	}
	// Local is the master's own, which no job names; a path isn't a name.
	if name == "Local" || len(name) > 100 || !zoneName.MatchString(name) {
		return nil, timeZoneInvalid(name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, timeZoneInvalid(name)
	}
	return loc, nil
}

// Next returns the schedule's first time after t, in UTC, or the zero time
// when none comes within 5 years. A clock change, as the user decided on
// 2026-12-21, "skip it, double never": a job never fires twice for the same
// local wall-clock time, so a time that the change repeats, such as 02:30 on
// the night when clocks go back from 03:00 to 02:00, comes once, the first
// time; and a time that the change skips, such as 02:30 on the night when
// clocks go forward from 02:00 to 03:00, comes once, right after the jump,
// at 03:00.
//
// It counts the schedule's times on the wall clock, as UTC's fields, where
// no clock changes, and only then finds when the zone's clock shows each
// one: so a change of half an hour, as Australia/Lord_Howe's, or of any
// other length, never makes robfig/cron's hour-by-hour stepping name a
// time that the schedule doesn't, nor skip a day.
func (s Schedule) Next(t time.Time) time.Time {
	w := wallClock(t.In(s.Location))
	// A wall-clock time that came already, in the first pass of a time that
	// a change repeats, is passed over: a schedule names one a minute at
	// most, and no change repeats more than a day.
	for range 24*60 + 1 {
		if w = s.sched.Next(w); w.IsZero() {
			return w
		}
		if at := s.instant(w); at.After(t) {
			return at.UTC()
		}
	}
	return time.Time{}
}

// wallClock returns the wall-clock time that local shows, as UTC's fields:
// a clock without changes, on which robfig/cron's parser counts exactly.
func wallClock(local time.Time) time.Time {
	return time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), local.Second(),
		local.Nanosecond(), time.UTC)
}

// instant returns the first instant at which the clock of the schedule's
// time zone shows the wall-clock time w, given as UTC's fields, or a later
// one: w itself, its first pass when a clock change repeats it, or, when a
// change skips it, the change.
func (s Schedule) instant(w time.Time) time.Time {
	// A zone's offset is less than a day, so the offsets that w may have
	// are those of the zone a day and a quarter before w and after it, as
	// UTC's fields, and at w.
	var first time.Time
	for _, probe := range []time.Duration{-30 * time.Hour, 0, 30 * time.Hour} {
		_, offset := w.Add(probe).In(s.Location).Zone()
		at := w.Add(-time.Duration(offset) * time.Second)
		if wallClock(at.In(s.Location)).Equal(w) && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	if !first.IsZero() {
		return first
	}
	// A skipped time is, on the clock of the offset before the change,
	// within the change's gap: the zone's period after the change, which
	// starts at it.
	_, before := w.Add(-30 * time.Hour).In(s.Location).Zone()
	change, _ := w.Add(-time.Duration(before) * time.Second).In(s.Location).ZoneBounds()
	return change
}

// NextN returns the schedule's first n times after t, in UTC.
func (s Schedule) NextN(t time.Time, n int) []time.Time {
	out := make([]time.Time, 0, n)
	for len(out) < n {
		t = s.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t)
	}
	return out
}

// scheduleInvalid returns the error of a schedule that can't be.
func scheduleInvalid(problem string) error {
	return apperr.New(apperr.Validation, CodeScheduleInvalid,
		"the schedule isn't a cron expression of 5 fields, or @hourly, @daily, @weekly, @monthly or @yearly").
		WithDetails(apperr.Detail{Location: "body.schedule", Message: problem})
}

// timeZoneInvalid returns the error of a time zone that isn't one.
func timeZoneInvalid(name string) error {
	return apperr.New(apperr.Validation, CodeTimeZoneInvalid,
		"the time zone isn't an IANA time zone's name, such as UTC or Europe/Sarajevo").
		WithDetails(apperr.Detail{Location: "body.time_zone", Message: "isn't an IANA time zone: " + clip(name, 100)})
}

// clip returns s, cut to n bytes of whole characters.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
