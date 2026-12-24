package labctl

import "time"

// watchSize calls changed with the terminal's size at each change of it, until
// the function that it returns is called. Windows has no signal for it, so it
// looks twice a second.
func watchSize(t Terminal, changed func(cols, rows int)) (stop func()) {
	done := make(chan struct{})
	go func() {
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		cols, rows, _ := t.Size()
		for {
			select {
			case <-tick.C:
				c, r, err := t.Size()
				if err == nil && (c != cols || r != rows) {
					cols, rows = c, r
					changed(cols, rows)
				}
			case <-done:
				return
			}
		}
	}()
	return func() { close(done) }
}
