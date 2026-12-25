package errors

import stderrors "errors"

// ErrAnotherUser is returned when a provider that sends its context (a server-evaluated key, or a snapshot with
// SendContext) is given a context with another user key than its user's, signing in and out included. Such a provider is
// for one user: only that user's own attributes may change. It never names either user.
var ErrAnotherUser = stderrors.New("this provider is for one user, and the evaluation context has another user key " +
	"(targetingKey), or none: shut this provider down and create a new provider for another user")
