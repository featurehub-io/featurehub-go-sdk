package core

import (
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The protocol's already-running: a provider that is running, and is initialised again (registered for a second OpenFeature
// domain, say) with no user key, carries on as it is, with no request.
func TestInitialisingARunningProviderWithNoUserKey(t *testing.T) {
	for name, given := range map[string]map[string]any{"empty": nil, "a plan": {"plan": "paid"}} {
		t.Run(name, func(t *testing.T) {
			config, source := newPlanProvider(t)
			client := config.currentEdgeClient()
			require.NoError(t, config.Init(openfeature.NewTargetlessEvaluationContext(given)))
			assertInitRefused(t, config.Init(openfeature.NewEvaluationContext("orm", given)))
			require.NoError(t, config.Init(openfeature.NewTargetlessEvaluationContext(given)), "a refusal leaves it running")
			assert.Equal(t, 1, source.requests())
			assert.Same(t, client, config.currentEdgeClient())
			assert.Equal(t, freeHeader, config.context.activeHeader())
			assert.Equal(t, "free value", readPastry(config, "free").Value)
			for _, other := range []openfeature.FlattenedContext{{openfeature.TargetingKey: "orm"}, {}} {
				assertRefused(t, config.StringEvaluation(t.Context(), "pastry", "none", other).Error())
			}
		})
	}
}

// ... at once, though a change of the user's plan is on its way:
func TestInitialisingARunningProviderDoesNotWaitForAChange(t *testing.T) {
	config, source := newPlanProvider(t)
	assert.ErrorContains(t, readPastry(config, "paid").Error(), string(openfeature.ProviderNotReadyCode))
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	assert.Equal(t, []string{freeHeader, paidHeader}, source.asked)
}

// ... and while it is stale, when it goes on serving its features:
func TestInitialisingAStaleProviderWithNoUserKey(t *testing.T) {
	config, source := newPlanProvider(t)
	reason := errors.NewStopReason(errors.ErrServerRequestedStop, "status 236")
	source.stop(reason)
	config.ReportStopped(reason, "stop", nil)
	require.Equal(t, openfeature.ProviderStale, nextEvent(t, config).EventType)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	assert.Equal(t, openfeature.ProviderStale, nextEvent(t, config).EventType)
	assert.Equal(t, "free value", readPastry(config, "free").Value)
}

// If nobody is known yet, the next resolution still says who the user is:
func TestInitialisingARunningProviderBeforeTheUserIsKnown(t *testing.T) {
	config := newAnonymousProvider(t, true)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	assert.Equal(t, 1, config.currentEdgeClient().(*planSource).requests())
	_ = readPastry(config, "free")
	assertRefused(t, config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "orm"}).Error())
}

// A provider whose Init failed is not running until its features have arrived:
func TestAProviderIsRunningOnceItsLateFeaturesArrive(t *testing.T) {
	config := newAnonymousProvider(t, false)
	source := config.currentEdgeClient().(*planSource)
	require.Error(t, readPastry(config, "free").Error(), "too late")
	assertInitRefused(t, config.Init(openfeature.EvaluationContext{}))
	require.Equal(t, freeHeader, source.asked[len(source.asked)-1], "the read has asked for its own context's")
	interfaces.ProcessFeaturesFor(source.repository, freeHeader, []*models.FeatureState{pastry(5, "free value")})
	before := source.requests()
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	assert.Equal(t, before, source.requests())
}

// With the user's own key and a changed plan it succeeds with no request: the next read with that plan makes it.
func TestInitialisingARunningProviderWithAChangedPlan(t *testing.T) {
	config, source := newPlanProvider(t)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "paid"})))
	assert.Equal(t, []string{freeHeader}, source.asked)
	assert.Equal(t, "free value", readPastry(config, "free").Value)
	assert.ErrorContains(t, readPastry(config, "paid").Error(), string(openfeature.ProviderNotReadyCode))
	assert.Equal(t, []string{freeHeader, paidHeader}, source.asked)
}

// A provider whose updates have stopped for good is still running, whatever stopped them:
func TestInitialisingAStoppedProvider(t *testing.T) {
	for _, why := range []error{errors.ErrServerRequestedStop, errors.ErrKeyRejected} {
		t.Run(why.Error(), func(t *testing.T) {
			config, source := newPlanProvider(t)
			reason := errors.NewStopReason(why, "stopped")
			source.stop(reason)
			config.ReportStopped(reason, "stop", nil)
			require.Equal(t, openfeature.ProviderStale, nextEvent(t, config).EventType)
			for _, given := range []openfeature.EvaluationContext{{}, openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})} {
				require.NoError(t, config.Init(given))
				assert.Equal(t, openfeature.ProviderStale, nextEvent(t, config).EventType)
			}
			assertInitRefused(t, config.Init(openfeature.NewEvaluationContext("orm", nil)))
			assert.Equal(t, 1, source.requests())
			assert.Equal(t, "free value", readPastry(config, "free").Value)
		})
	}
}

// A provider with a client-evaluated key takes any user, and carries on in the same way whatever context it is given: while it
// is connected, once its updates have stopped for good, and if its features came only after its first Init had given up.
func TestInitialisingARunningClientEvaluatedProvider(t *testing.T) {
	for name, late := range map[string]bool{"in time": false, "late": true} {
		t.Run(name, func(t *testing.T) {
			var sources []*planSource
			config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				sources = append(sources, &planSource{repository: repository})
				if !late {
					repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
				}
				return sources[len(sources)-1], nil
			})
			config.WithWaitForData(50 * time.Millisecond)
			t.Cleanup(config.Shutdown)
			require.Equal(t, late, config.Init(openfeature.EvaluationContext{}) != nil)
			if late {
				sources[0].repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
			}
			initAgain := func() {
				t.Helper()
				for _, given := range []openfeature.EvaluationContext{{}, openfeature.NewEvaluationContext("ling", nil), openfeature.NewEvaluationContext("orm", nil)} {
					require.NoError(t, config.Init(given))
				}
				require.Len(t, sources, 1)
				assert.Zero(t, sources[0].requests())
				assert.Equal(t, "value", readPastry(config, "free").Value)
			}
			initAgain()
			reason := errors.NewStopReason(errors.ErrKeyRejected, "status 403")
			sources[0].stop(reason)
			config.ReportStopped(reason, "stop", nil)
			initAgain()
		})
	}
}

// The first user key given to a running provider whose user isn't known yet says who the user is:
func TestARunningProvidersUserCanComeFromInit(t *testing.T) {
	config := newAnonymousProvider(t, true)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", nil)))
	assertInitRefused(t, config.Init(openfeature.NewEvaluationContext("orm", nil)))
	assert.Equal(t, 1, config.currentEdgeClient().(*planSource).requests())
}

// The protocol's user-known-before-initialisation. In Go the provider is its configuration, so the user can only be known
// before the first Init if the application gave it a repository with features, and has read one for the user.
func newKnownProvider(t *testing.T) (*Config, *planSource) {
	source := &planSource{}
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source.repository = repository
		return source, nil
	}).ActiveRest(time.Hour)
	config.WithWaitForData(50 * time.Millisecond)
	t.Cleanup(config.Shutdown)
	repository := NewClientFeatureHubRepository(config.Logger)
	repository.ProcessFeaturesForContext(freeHeader, []*models.FeatureState{pastry(5, "free value")})
	require.NoError(t, config.SetRepository(repository))
	require.Equal(t, "free value", readPastry(config, "free").Value)
	return config, source
}

func TestAUserKnownBeforeTheFirstInit(t *testing.T) {
	t.Run("no user key", func(t *testing.T) {
		config, source := newKnownProvider(t)
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		assert.Equal(t, []string{freeHeader}, source.asked, "never an empty context")
		assert.Equal(t, "free value", readPastry(config, "free").Value)
		assertRefused(t, config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "orm"}).Error())
		assertRefused(t, config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{}).Error())
	})
	t.Run("another user", func(t *testing.T) {
		config, source := newKnownProvider(t)
		assertInitRefused(t, config.Init(openfeature.NewEvaluationContext("orm", nil)))
		assert.Nil(t, config.currentEdgeClient(), "no request")
		assertRefused(t, config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "orm"}).Error())
		require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
		assert.Equal(t, []string{freeHeader}, source.asked)
	})
	t.Run("another plan", func(t *testing.T) {
		config, source := newKnownProvider(t)
		require.Error(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "paid"})))
		assert.Equal(t, []string{paidHeader}, source.asked)
		result := readPastry(config, "paid")
		assert.Equal(t, "none", result.Value)
		assert.ErrorContains(t, result.Error(), string(openfeature.ProviderNotReadyCode))
	})
}

// The known user can be anonymous: attributes given with no user key are then their new ones, and only a context with none
// leaves the one already built.
func TestAnAnonymousUserKnownBeforeTheFirstInit(t *testing.T) {
	plan := func(name string) openfeature.FlattenedContext { return openfeature.FlattenedContext{"plan": name} }
	for name, test := range map[string]struct {
		given map[string]any
		asked string
	}{"another plan": {map[string]any{"plan": "paid"}, "paid"}, "no attributes": {nil, "free"}} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			config := NewConfig("http://isaan.example", serverEvaluatedKey, func(config *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				header := config.context.activeHeader()
				asked = append(asked, header)
				interfaces.ProcessFeaturesFor(repository, header, []*models.FeatureState{pastry(1, header)})
				return &planSource{repository: repository}, nil
			}).ActiveRest(time.Hour)
			config.WithWaitForData(50 * time.Millisecond)
			t.Cleanup(config.Shutdown)
			repository := NewClientFeatureHubRepository(config.Logger)
			repository.ProcessFeaturesForContext("plan=free", []*models.FeatureState{pastry(5, "plan=free")})
			require.NoError(t, config.SetRepository(repository))
			require.NoError(t, config.StringEvaluation(t.Context(), "pastry", "none", plan("free")).Error())

			require.NoError(t, config.Init(openfeature.NewTargetlessEvaluationContext(test.given)))
			assert.Equal(t, []string{"plan=" + test.asked}, asked)
			assert.Equal(t, "plan="+test.asked, config.StringEvaluation(t.Context(), "pastry", "none", plan(test.asked)).Value)
		})
	}
}

// Features a supplied repository holds for another context than Init's are not added to by single updates for Init's:
func TestASuppliedRepositorysFeaturesAreNotMixedWithAnotherContexts(t *testing.T) {
	repository := NewClientFeatureHubRepository(logrus.New())
	repository.ProcessFeaturesForContext(freeHeader, []*models.FeatureState{pastry(5, "free value")})
	repository.contextChanged(paidHeader)
	repository.ProcessFeature(pastry(6, "paid value"))
	assert.Equal(t, "free value", repository.featureMap()["pastry"].Value)
	repository.ProcessFeaturesForContext(paidHeader, []*models.FeatureState{pastry(1, "paid value")})
	assert.Equal(t, "paid value", repository.setFor(paidHeader).features["pastry"].Value)
}

// A repository that already has features when it is given to the config makes it ready:
func TestASuppliedRepositoryWithFeaturesIsReady(t *testing.T) {
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return &planSource{repository: repository}, nil
	})
	config.WithWaitForData(50 * time.Millisecond)
	t.Cleanup(config.Shutdown)
	repository := NewClientFeatureHubRepository(config.Logger)
	repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
	require.NoError(t, config.SetRepository(repository))
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	assertNoEvent(t, config)
}
