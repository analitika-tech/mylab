package store

import "time"

// Every table stores a time as an INTEGER: milliseconds since the Unix
// epoch, which is UTC (DESIGN §8). sqlc's code takes and returns these as
// int64s, or *int64s when the column is nullable, and these functions
// convert them.

// TimeToDB returns t as the database stores it.
func TimeToDB(t time.Time) int64 {
	return t.UnixMilli()
}

// TimeFromDB returns the time that ms, as the database stores it, stands
// for, in UTC.
func TimeFromDB(ms int64) time.Time {
	return time.UnixMilli(ms).UTC()
}

// NullTimeToDB is TimeToDB for a nullable column: the zero time is NULL.
func NullTimeToDB(t time.Time) *int64 {
	if t.IsZero() {
		return nil
	}
	ms := TimeToDB(t)
	return &ms
}

// NullTimeFromDB is TimeFromDB for a nullable column: NULL is the zero
// time.
func NullTimeFromDB(ms *int64) time.Time {
	if ms == nil {
		return time.Time{}
	}
	return TimeFromDB(*ms)
}
