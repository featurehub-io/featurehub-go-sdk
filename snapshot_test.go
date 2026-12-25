package client

import (
	"bytes"
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/snapshot"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/strategies"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/isolated"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newServer is a snapshot server for a provider holding a colour feature: blue, or green in Thailand.
func newServer(t *testing.T, options ...snapshot.Option) string {
	t.Helper()
	server := core.NewConfig("http://localhost", "default/env/key*", nil)
	server.Logger.SetOutput(new(bytes.Buffer))
	repository := core.NewClientFeatureHubRepository(server.Logger)
	require.NoError(t, server.SetRepository(repository))
	repository.ProcessFeatures([]*models.FeatureState{{
		ID: "id-colour", Key: "colour", Type: models.TypeString, Value: "blue", Version: 1,
		Strategies: models.Strategies{{ID: "thai", Value: "green", Attributes: []*models.StrategyAttribute{
			{ID: "a1", Conditional: strategies.ConditionalEquals, FieldName: strategies.FieldNameCountry, Type: strategies.TypeString, Values: []interface{}{"thailand"}},
		}}},
	}})
	ts := httptest.NewServer(snapshot.NewHandler(server, options...))
	t.Cleanup(ts.Close)
	return ts.URL + "/features"
}

func TestNewSnapshotEvaluatesLocally(t *testing.T) {
	provider := NewSnapshot(core.SnapshotOptions{URL: newServer(t, snapshot.WithStrategiesWithoutContext())}).ActiveRest(time.Minute)
	provider.Logger.SetOutput(new(bytes.Buffer))
	api := isolated.NewAPI()
	require.NoError(t, api.SetProviderAndWait(context.Background(), provider))
	t.Cleanup(func() { api.Shutdown(context.Background()) }) //nolint:errcheck

	features := api.NewClient()
	thai, err := features.StringValue(context.Background(), "colour", "", openfeature.NewEvaluationContext("lingling", map[string]any{"country": "thailand"}))
	require.NoError(t, err)
	assert.Equal(t, "green", thai)
	other, _ := features.StringValue(context.Background(), "colour", "", openfeature.NewEvaluationContext("orm", map[string]any{"country": "japan"}))
	assert.Equal(t, "blue", other)
}

func TestNewSnapshotSendingTheContext(t *testing.T) {
	provider := NewSnapshot(core.SnapshotOptions{URL: newServer(t), SendContext: true}).PassiveRest(time.Minute)
	provider.Logger.SetOutput(new(bytes.Buffer))
	api := isolated.NewAPI()
	api.SetEvaluationContext(openfeature.NewEvaluationContext("lingling", map[string]any{"country": "thailand"}))
	require.NoError(t, api.SetProviderAndWait(context.Background(), provider))
	t.Cleanup(func() { api.Shutdown(context.Background()) }) //nolint:errcheck

	details, err := api.NewClient().StringValueDetails(context.Background(), "colour", "", openfeature.EvaluationContext{})
	require.NoError(t, err)
	assert.Equal(t, "green", details.Value, "the server evaluated it for the context given at Init")
	assert.Equal(t, openfeature.TargetingMatchReason, details.Reason)
	assert.Equal(t, "thai", details.Variant)
}

func TestNewSnapshotIgnoresTheFeatureHubEnvironment(t *testing.T) {
	t.Setenv(EnvEdgeURL, "http://kwong.pastry:8085")
	t.Setenv(EnvClientAPIKey, "default/env/key*")

	provider := NewSnapshot(core.SnapshotOptions{URL: "http://my.app/features"}).ActiveRest(time.Second)

	assert.Empty(t, provider.ServerAddress)
	assert.Empty(t, provider.SDKKey)
	assert.NoError(t, provider.Validate())
}
