package models

// ConnectionEvent is how the source stopped for good (the protocol's repository.connection_events): the only
// reliable signal that no more features will arrive.
type ConnectionEvent string

const (
	// ConnectionFailed: the source stopped with an error (the SDK key was rejected, a failure event, or the
	// reconnect policy gave up). The features held, if any, are kept.
	ConnectionFailed ConnectionEvent = "connection_failed"
	// EnvironmentStale: FeatureHub said the environment will not be updated again (a 236 when polling, edge.stale
	// when streaming). The features held are kept.
	EnvironmentStale ConnectionEvent = "environment_stale"
)

// ConnectionEventListener is told of a ConnectionEvent.
type ConnectionEventListener func(event ConnectionEvent)
