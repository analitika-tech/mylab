//go:build unix

package labctl

import (
	"os"
	"os/signal"
	"syscall"
)

// watchSize calls changed with the terminal's size at each change of it, until
// the function that it returns is called.
func watchSize(t Terminal, changed func(cols, rows int)) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-ch:
				if cols, rows, err := t.Size(); err == nil {
					changed(cols, rows)
				}
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}
