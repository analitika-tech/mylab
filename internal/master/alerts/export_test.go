package alerts

import (
	"context"
	"crypto/x509"
	"net/netip"
	"time"

	"github.com/analitika-tech/myLab/internal/master/egress"
	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/inventory"
	"github.com/analitika-tech/myLab/internal/master/projects"
)

// SetClock sets the service's clock.
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// Load loads the pending and firing alerts, as Start does, without starting
// the engine.
func (s *Service) Load(ctx context.Context) error { return s.load(ctx) }

// ApplyWatch evaluates what a watch read of the project, as the loop does.
func (s *Service) ApplyWatch(ctx context.Context, p projects.Project, inv inventory.Inventory) {
	s.applyWatch(ctx, p, inv, s.now())
}

// ApplyVitals checks a worker's report, as the loop does.
func (s *Service) ApplyVitals(ctx context.Context, info gateway.Info, v gateway.Vitals) {
	s.applyVitals(ctx, vitalsReport{info: info, v: v})
}

// Drain does what's queued, as the loop does, until nothing is.
func (s *Service) Drain(ctx context.Context) {
	for {
		jobs, vitals := s.take()
		if len(jobs) == 0 && len(vitals) == 0 {
			return
		}
		for _, job := range jobs {
			job(ctx)
		}
		for _, v := range vitals {
			s.applyVitals(ctx, v)
		}
	}
}

// WatchAll watches every project, and does what that queued.
func (s *Service) WatchAll(ctx context.Context) {
	s.watchAll(ctx, s.now())
	s.Drain(ctx)
}

// SendNotifications sends what the notification rules queued that's due,
// as the notification job does.
func (s *Service) SendNotifications(ctx context.Context) error { return s.sendNotifications(ctx) }

// AllowLoopback makes the webhooks' POSTs connect to loopback addresses
// too, where the tests' servers listen, and trust rootCAs. The other
// addresses that they don't connect to stay refused.
func AllowLoopback(s *Service, rootCAs *x509.CertPool) {
	allowed := func(a netip.Addr) bool { return a.Unmap().IsLoopback() || egress.Allowed(a) }
	s.notifier.client = guardedClient(allowed, rootCAs, WebhookTimeout)
	s.checks.client = guardedClient(allowed, rootCAs, 0)
}

// RunDueChecks starts the checks that are due, and waits until they've
// ended and their outcomes are applied, as the check loop and the engine's
// loop do.
func (s *Service) RunDueChecks(ctx context.Context) {
	s.runDueChecks(ctx)
	s.eng.watchers.Wait()
	s.Drain(ctx)
}
