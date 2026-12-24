package gateway

// SetBeforeWelcome runs f in each handshake once the connection is
// registered, before welcome is sent: a test makes a call then.
func SetBeforeWelcome(g *Gateway, f func()) {
	g.beforeWelcome = f
}
