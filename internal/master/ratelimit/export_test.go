package ratelimit

// NewWithMaxKeys is New with a smaller cap on the keys, so that a test can
// fill it.
func NewWithMaxKeys(limit Limit, maxKeys int) *Limiter {
	return newLimiter(limit, maxKeys)
}
