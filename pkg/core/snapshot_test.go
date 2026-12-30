package core

import (
	"bytes"
	goerrors "errors"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/strategies"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// colourFeature is the protocol's evaluate-for-context conformance feature: blue, or green for country nz:
func colourFeature(version int64) *models.FeatureState {
	return &models.FeatureState{ID: "id-colour", Key: "colour", Type: models.TypeString, Value: "blue", Version: version,
		Properties: map[string]string{"shop": "kwong pastry"},
		Strategies: models.Strategies{{ID: "nz", Value: "green", Attributes: []*models.StrategyAttribute{
			{ID: "a1", Conditional: strategies.ConditionalEquals, FieldName: strategies.FieldNameCountry, Type: strategies.TypeString, Values: []interface{}{"nz"}},
		}}}}
}

func TestSnapshotEvaluatedForAContext(t *testing.T) {
	provider, _ := newTestProvider(t, []*models.FeatureState{
		colourFeature(1),
		{ID: "id-plain", Key: "plain", Type: models.TypeBoolean, Value: true, Version: 3, StrategyID: new("kept")},
	})

	nz, err := provider.FeatureSnapshot(map[string]any{"country": "nz"}, false)
	require.NoError(t, err)
	require.Len(t, nz.Features, 2)
	assert.Equal(t, "green", nz.Features[0].Value)
	assert.Equal(t, "nz", *nz.Features[0].StrategyID)
	assert.Nil(t, nz.Features[0].Strategies, "an evaluated feature has no strategies")
	assert.Equal(t, map[string]string{"shop": "kwong pastry"}, nz.Features[0].Properties)
	assert.Equal(t, "kept", *nz.Features[1].StrategyID, "a feature without strategies keeps its v")

	au, err := provider.FeatureSnapshot(map[string]any{"country": "au"}, false)
	require.NoError(t, err)
	assert.Equal(t, "blue", au.Features[0].Value)
	assert.Nil(t, au.Features[0].StrategyID)

	asDelivered, err := provider.FeatureSnapshot(nil, true)
	require.NoError(t, err)
	assert.Len(t, asDelivered.Features[0].Strategies, 1, "without a context, the strategies are included if asked for")

	sha, err := provider.FeaturesSHA()
	require.NoError(t, err)
	assert.Equal(t, models.ComputeSHA([]*models.FeatureState{colourFeature(1), {ID: "id-plain", Version: 3}}), sha)
	all := []*models.FeatureState{colourFeature(1), {ID: "id-plain", Version: 3}}
	assert.Equal(t, models.SnapshotSHA(all, true, "country=nz"), nz.SHA, "the sha covers every feature, the form and the context")
	assert.Equal(t, models.SnapshotSHA(all, false, ""), asDelivered.SHA, "served as delivered: another sha")
	assert.NotEqual(t, sha, nz.SHA, "a snapshot's sha is never the features' SHA")

	// a snapshot is a copy
	nz.Features[0].Properties["shop"] = "changed"
	again, _ := provider.FeatureSnapshot(nil, true)
	assert.Equal(t, "kwong pastry", again.Features[0].Properties["shop"])
}

// the protocol's snapshot-api-choice conformance check:
func TestSnapshotIncludesStrategiesOnlyWhenAskedForWithNoContext(t *testing.T) {
	provider, _ := newTestProvider(t, []*models.FeatureState{colourFeature(1)})

	for _, context := range []map[string]any{nil, {}} {
		evaluated, err := provider.FeatureSnapshot(context, false)
		require.NoError(t, err)
		assert.Nil(t, evaluated.Features[0].Strategies, "no context and no choice evaluates as for an empty context")
		assert.Equal(t, "blue", evaluated.Features[0].Value)

		withStrategies, err := provider.FeatureSnapshot(context, true)
		require.NoError(t, err)
		assert.Len(t, withStrategies.Features[0].Strategies, 1, "an empty context is no context")
	}

	nz, err := provider.FeatureSnapshot(map[string]any{"country": "nz"}, true)
	require.NoError(t, err)
	assert.Equal(t, "green", nz.Features[0].Value, "a context is evaluated for, either way")
	assert.Nil(t, nz.Features[0].Strategies)
}

func TestSnapshotIgnoresInterceptors(t *testing.T) {
	provider, _ := newTestProvider(t, []*models.FeatureState{colourFeature(1)})
	provider.AddValueInterceptor(interceptorThatMatches("overridden"))

	snapshot, err := provider.FeatureSnapshot(map[string]any{}, false)
	require.NoError(t, err)
	assert.Equal(t, "blue", snapshot.Features[0].Value, "local overrides stay local")
}

func TestSnapshotErrors(t *testing.T) {
	provider, _ := newTestProvider(t, nil)
	_, err := provider.FeatureSnapshot(nil, false)
	assert.ErrorIs(t, err, errors.ErrNoFeatures, "no features yet")
	_, err = provider.FeaturesSHA()
	assert.ErrorIs(t, err, errors.ErrNoFeatures)

	provider.repo().ProcessFeatures([]*models.FeatureState{colourFeature(1)})
	_, err = provider.FeatureSnapshot(map[string]any{"chago": map[string]any{"nested": true}}, false)
	var invalid *errors.ErrInvalidContext
	assert.True(t, goerrors.As(err, &invalid))

	provider.Shutdown()
	_, err = provider.FeatureSnapshot(nil, true)
	assert.ErrorIs(t, err, errors.ErrNoFeatures)
}

func TestSHAIsRecomputedOnEveryChange(t *testing.T) {
	repository := createRepository()
	empty := repository.sha()
	assert.Equal(t, models.ComputeSHA(nil), empty)

	repository.ProcessFeatures([]*models.FeatureState{colourFeature(1)})
	one := repository.sha()
	assert.NotEqual(t, empty, one)

	repository.ProcessFeature(colourFeature(2))
	two := repository.sha()
	assert.NotEqual(t, one, two)

	repository.ProcessDeleteFeature(&models.FeatureState{ID: "id-colour", Key: "colour"})
	assert.Equal(t, empty, repository.sha())
}

func TestSameVersionWithANewValueReplacesTheFeature(t *testing.T) {
	// a server-evaluated feature changes value and v, but not version, when the context changes
	config := NewConfig("http://localhost", "default/env/key*", nil)
	config.Logger.SetOutput(new(bytes.Buffer))
	repository := config.repo()
	repository.ProcessFeatures([]*models.FeatureState{{ID: "id-ling", Key: "ling", Type: models.TypeString, Value: "blue", Version: 1}})

	repository.ProcessFeature(&models.FeatureState{ID: "id-ling", Key: "ling", Type: models.TypeString, Value: "green", Version: 1, StrategyID: new("nz")})
	value, _ := getString(repository, "ling")
	assert.Equal(t, "green", *value)
	assert.Equal(t, []string{"ling"}, (<-config.EventChannel()).FlagChanges, "a change, though the version is the same")

	// the same feature again is not applied
	repository.ProcessFeature(&models.FeatureState{ID: "id-ling", Key: "ling", Type: models.TypeString, Value: "green", Version: 1, StrategyID: new("nz")})
	// an older version is ignored
	repository.ProcessFeature(&models.FeatureState{ID: "id-ling", Key: "ling", Type: models.TypeString, Value: "red", Version: 0})
	value, _ = getString(repository, "ling")
	assert.Equal(t, "green", *value)
	assertNoEvent(t, config)

	// in a full set too: a same-version change is applied, an older version is not
	repository.ProcessFeatures([]*models.FeatureState{{ID: "id-ling", Key: "ling", Type: models.TypeString, Value: "blue", Version: 1}})
	value, _ = getString(repository, "ling")
	assert.Equal(t, "blue", *value)
	assert.Equal(t, []string{"ling"}, (<-config.EventChannel()).FlagChanges)
	repository.ProcessFeatures([]*models.FeatureState{{ID: "id-ling", Key: "ling", Type: models.TypeString, Value: "red", Version: 0}})
	value, _ = getString(repository, "ling")
	assert.Equal(t, "blue", *value, "the newer feature held is kept")
	assertNoEvent(t, config)
}

// snapshotConfig is a config fed by a snapshot server:
func snapshotConfig(options *SnapshotOptions) *Config {
	config := NewConfig("", "", nil)
	config.Snapshot = options
	return config
}

func TestSnapshotConfigValidation(t *testing.T) {

	valid := snapshotConfig(&SnapshotOptions{URL: "http://my.app/features"}).ActiveRest(time.Second)
	assert.NoError(t, valid.Validate())
	assert.True(t, valid.ClientEvaluated(), "without SendContext the features are evaluated here")

	sendsContext := snapshotConfig(&SnapshotOptions{URL: "http://my.app/features", SendContext: true}).PassiveRest(time.Second)
	assert.NoError(t, sendsContext.Validate())
	assert.False(t, sendsContext.ClientEvaluated())

	for name, config := range map[string]*Config{
		"no URL":            snapshotConfig(&SnapshotOptions{}).ActiveRest(time.Second),
		"streaming":         snapshotConfig(&SnapshotOptions{URL: "http://my.app/features"}).Streaming(),
		"negative interval": snapshotConfig(&SnapshotOptions{URL: "http://my.app/features"}).ActiveRest(-time.Second),
	} {
		assert.Error(t, config.Validate(), name)
	}
	assert.NoError(t, snapshotConfig(&SnapshotOptions{URL: "http://my.app/features"}).PassiveRest(0).Validate(), "0 polls once")

	withKey := snapshotConfig(&SnapshotOptions{URL: "http://my.app/features"}).ActiveRest(time.Second)
	withKey.SDKKey = "default/env/key*"
	assert.ErrorContains(t, withKey.Validate(), "server address or SDK key")
}
