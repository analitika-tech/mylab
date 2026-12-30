package cijobs

import "time"

// SetNow sets the service's clock.
func (s *Service) SetNow(now func() time.Time) { s.now = now }

// Link is link.
var Link = link

// Text is text.
var Text = text
