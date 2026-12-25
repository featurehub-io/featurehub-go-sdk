package client

import (
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	polling "github.com/featurehub-io/featurehub-go-sdk/v2/pkg/polling-client"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/snapshot"
	streaming "github.com/featurehub-io/featurehub-go-sdk/v2/pkg/streaming-client"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/updater"
)

// Environment variables New reads when it is not given a server address or SDK key:
const (
	EnvEdgeURL      = "FEATUREHUB_EDGE_URL"
	EnvClientAPIKey = "FEATUREHUB_CLIENT_API_KEY"
	EnvServerAPIKey = "FEATUREHUB_SERVER_API_KEY"
)

// New returns a FeatureHub OpenFeature provider that connects to FeatureHub, wired with all supported edge client
// implementations. Call one of Streaming(), ActiveRest(interval), or PassiveRest(interval) before registering it
// with OpenFeature to select the edge type. Otherwise FEATUREHUB_CONNECT_TYPE (active, passive or streaming) and
// FEATUREHUB_CONNECT_INTERVAL choose it; with neither set, it streams. A server-evaluated key (one without a "*")
// can't be streamed, so it must poll, and is for one user, one provider and one context, never more: a server that
// handles many users needs a client-evaluated key.
//
// An empty serverAddress is read from FEATUREHUB_EDGE_URL. An empty sdkKey is read from FEATUREHUB_CLIENT_API_KEY,
// or else FEATUREHUB_SERVER_API_KEY. Either may still be empty if the variables are not set; the provider then
// fails to initialise, but they can be set on the config (ServerAddress, SDKKey) before it is registered.
//
// Go packages cannot be cyclic, so this root package acts as the orchestration point
// that wires core, streaming-client, polling-client and snapshot together.
func New(serverAddress, sdkKey string) *core.Config {
	if serverAddress == "" {
		serverAddress = core.EnvOrDefaultStr(EnvEdgeURL, "")
	}
	if sdkKey == "" {
		sdkKey = core.EnvOrDefaultStr(EnvClientAPIKey, core.EnvOrDefaultStr(EnvServerAPIKey, ""))
	}
	return core.NewConfig(serverAddress, sdkKey, edgeClient)
}

// NewSnapshot returns a FeatureHub OpenFeature provider that gets its features from a snapshot server (your own
// server re-serving FeatureHub's features with snapshot.NewHandler) rather than from FeatureHub. Call
// ActiveRest(interval) to poll it, or PassiveRest(interval) to refresh when features are read, before registering
// the provider: a snapshot can't be streamed. (FEATUREHUB_CONNECT_INTERVAL, and FEATUREHUB_CONNECT_TYPE=passive for
// passive polling, choose these too.) No FeatureHub server address or SDK key is used.
func NewSnapshot(options core.SnapshotOptions) *core.Config {
	config := core.NewConfig("", "", edgeClient)
	config.Snapshot = &options
	return config
}

// edgeClient makes the edge client for a config: a snapshot client for a snapshot URL, otherwise the streaming or
// polling client for FeatureHub.
func edgeClient(config *core.Config, internalRepository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
	if config.Snapshot != nil {
		return snapshot.NewClient(config, internalRepository)
	}
	switch config.EdgeType() {
	case models.EdgeStreaming:
		return streaming.NewStreamingClient(config, internalRepository)
	case models.EdgeActiveRest, models.EdgePassiveRest:
		return polling.NewPollingClient(config, internalRepository)
	default:
		return nil, errors.NewErrBadConfig("no edge type configured: call config.Streaming(), config.ActiveRest(), or config.PassiveRest() before registering the provider")
	}
}

// NewFeatureUpdater returns an updater that changes features' values and locks through FeatureHub Edge (for tests
// and test tools; see the updater package). An empty serverAddress or sdkKey is read from the environment, as New
// does.
func NewFeatureUpdater(serverAddress, sdkKey string, options ...updater.Option) (*updater.FeatureUpdater, error) {
	if serverAddress == "" {
		serverAddress = core.EnvOrDefaultStr(EnvEdgeURL, "")
	}
	if sdkKey == "" {
		sdkKey = core.EnvOrDefaultStr(EnvClientAPIKey, core.EnvOrDefaultStr(EnvServerAPIKey, ""))
	}
	return updater.New(serverAddress, sdkKey, options...)
}
