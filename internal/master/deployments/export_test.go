package deployments

import "github.com/analitika-tech/mylab/internal/master/output"

// SetAppendHook runs h before each chunk of output is stored: a test
// fails the store with it.
func SetAppendHook(s *Service, h func(output.Chunk) error) {
	s.appendHook = h
}
