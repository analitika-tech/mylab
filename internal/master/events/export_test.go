package events

// PublishNow publishes the event at once, as the commit of the transaction
// that publishes it does.
func (b *Broker) PublishNow(ev Event) {
	b.publish(ev)
}

// Epoch returns the broker's epoch.
func (b *Broker) Epoch() string {
	return b.epoch
}
