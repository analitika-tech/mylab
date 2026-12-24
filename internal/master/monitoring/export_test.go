package monitoring

import "time"

// SetPace shortens the overviews' interval and their polls' timeout, for a
// test.
func SetPace(o *Overviews, every, timeout time.Duration) {
	o.every, o.timeout = every, timeout
}
