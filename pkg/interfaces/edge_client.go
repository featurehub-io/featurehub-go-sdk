package interfaces

type EdgeClient interface {
	// Initial connect process
	Connect()
	// Poll - triggers the client to check if it needs to poll again
	Poll() error
	// ContextChange - support for Server Side Evaluation, changes the header to match. Whatever a request for an earlier
	// context brings must be ignored: ReceiverFor does so. Cancel that request if it is still in flight, so that this one
	// needn't wait for it. It must not block, or use the provider, which may hold a lock. (A RequestReporter whose only request has failed, with a polling
	// interval of 0, is given "" to ask again when Init is called again, though it is never sent a context)
	ContextChange(header string)
	// Close - stops and shuts down the client. No lock is held, and it is waited for no longer than WithCloseTimeout
	Close()
	// Stopped - true once the client has stopped for good (closed, told to stop by the server, or its requests
	// were rejected). A stopped client never connects again.
	Stopped() bool
	// StopReason - why the client stopped, or nil while it has not
	StopReason() error
}

// RequestReporter is an EdgeClient that polls, and can say whether its last request failed. With a polling interval of
// 0 nothing asks again, so whatever waits for the features then stops waiting (the protocol's
// polling_transport.passive_polling.awaiting_with_zero_interval and providers.initialisation.only_request_failed).
type RequestReporter interface {
	// RequestFailed is why the last request for the current context failed, or nil if it did not, has not finished, or
	// has been asked for again since. Its text has no URL, key or context.
	RequestFailed() error
}
