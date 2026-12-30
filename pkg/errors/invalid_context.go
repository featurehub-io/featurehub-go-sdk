package errors

import stderrors "errors"

// ErrInvalidContext is returned when an evaluation context has an attribute FeatureHub cannot represent: an object
// (e.g. a map or struct), or a list containing one. Attributes must be strings, numbers, booleans, times, or lists
// of those.
type ErrInvalidContext struct {
	Key string // the attribute
}

func NewErrInvalidContext(key string) *ErrInvalidContext {
	return &ErrInvalidContext{Key: key}
}

func (e *ErrInvalidContext) Error() string {
	return "context attribute '" + e.Key + "' is an object or contains objects; FeatureHub attributes must be " +
		"strings, numbers, booleans, times, or lists of those"
}

// ErrNoFeatures is returned for a feature snapshot asked for before the provider has any features (its own
// connection to FeatureHub has not delivered them yet), or after it has been shut down.
var ErrNoFeatures = stderrors.New("the provider has no features yet")
