package httpserver

import "net/http"

// Handler returns the handler that the server serves.
func (s *Server) Handler() http.Handler {
	return s.srv.Handler
}
