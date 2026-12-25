package interfaces

import (
	"context"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
)

// FeatureRepository is the read side of the feature cache, as given to value interceptors (which may read other
// features). Features are read through OpenFeature, which evaluates rollout strategies; these methods do not.
type FeatureRepository interface {
	GetFeature(context context.Context, featureKey string) (feature *models.FeatureState, matched bool, value interface{}, err error)
	// GetInternalString - nil is a valid value for string data types
	GetInternalString(context context.Context, key string, expectedType models.FeatureValueType) (feature *models.FeatureState, matched bool, value *string, err error)
	// GetInternalNumber - nil is a valid value for numeric data types
	GetInternalNumber(context context.Context, key string) (feature *models.FeatureState, matched bool, value *float64, err error)
	// GetInternalBoolean - will always be true or false
	GetInternalBoolean(context context.Context, key string) (feature *models.FeatureState, matched bool, value bool, err error)
}

// FeatureHubConfig is a FeatureHub OpenFeature provider and its configuration. Register it with OpenFeature
// (openfeature.SetProviderAndWait), which connects it to FeatureHub (Init) and closes it (Shutdown), and read
// features through an OpenFeature client. The provider emits OpenFeature events: PROVIDER_READY once it has
// features, PROVIDER_CONFIGURATION_CHANGED (with the changed keys) as they change, and PROVIDER_ERROR (code
// PROVIDER_FATAL) if FeatureHub stops it for good.
type FeatureHubConfig interface {
	openfeature.FeatureProvider
	openfeature.ContextAwareStateHandler
	openfeature.EventHandler

	// Validation and metadata
	Validate() error
	EnvironmentID() string
	ClientEvaluated() bool
	FeaturesURL() string
	PollingFeaturesURL() string
	Timeout() time.Duration
	SSEReadTimeout() time.Duration
	SSEConnectTimeout() time.Duration
	SSEMaxRetryDelay() time.Duration
	Headers() map[string]string
	CloseTimeout() time.Duration
	EdgeType() models.EdgeType
	// ConnectionFailed and EnvironmentStale report how the source stopped for good, if it has, and
	// AddConnectionEventListener is told when it does (see models.ConnectionEvent).
	ConnectionFailed() bool
	EnvironmentStale() bool
	AddConnectionEventListener(listener models.ConnectionEventListener) func()

	// Configuration (fluent), set before the provider is registered
	WithSDKKey(key string) FeatureHubConfig
	WithLogLevel(logLevel logrus.Level) FeatureHubConfig
	WithWaitForData(value time.Duration) FeatureHubConfig
	WithSSEReadTimeout(value time.Duration) FeatureHubConfig
	WithSSEConnectTimeout(value time.Duration) FeatureHubConfig
	WithSSEMaxRetryDelay(value time.Duration) FeatureHubConfig
	WithHeader(name, value string) FeatureHubConfig
	WithCloseTimeout(value time.Duration) FeatureHubConfig
	AddValueInterceptor(valueInterceptor FeatureValueInterceptor)
}

// ContextRepository is an InternalRepository that records the context a full set of features was fetched for (its
// x-featurehub header, "" for none). An edge client that sends the context (a server-evaluated key, or a snapshot
// with SendContext) gives its features to ProcessFeaturesForContext, if the repository has it, so that the provider
// answers a resolution only from the features of its own context (the protocol's
// providers.context_change.single_context). ProcessFeaturesFor does this.
type ContextRepository interface {
	ProcessFeaturesForContext(header string, features []*models.FeatureState)
}

// ProcessFeaturesFor gives a full set of features fetched for a context (its x-featurehub header) to the
// repository: to ProcessFeaturesForContext if it is a ContextRepository, otherwise to ProcessFeatures.
func ProcessFeaturesFor(repository InternalRepository, header string, features []*models.FeatureState) {
	if contextRepository, ok := repository.(ContextRepository); ok {
		contextRepository.ProcessFeaturesForContext(header, features)
		return
	}
	repository.ProcessFeatures(features)
}

// InternalRepository is the write side of the feature cache, used by edge clients.
type InternalRepository interface {
	ProcessFeature(feature *models.FeatureState)
	ProcessFeatures(features []*models.FeatureState)
	ProcessDeleteFeature(feature *models.FeatureState)
	AddValueInterceptor(valueInterceptor FeatureValueInterceptor)
	IsReady() bool // Is the repository ready, does it have its initial state?
	Close()        // Close calls Close on all registered value interceptors.
}
