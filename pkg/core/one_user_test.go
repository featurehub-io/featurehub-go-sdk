package core

import (
	"context"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The protocol's another-user-refused: a provider that sends its context is for one user, and refuses any other.

func assertRefused(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	assert.ErrorContains(t, err, string(openfeature.InvalidContextCode))
	assert.ErrorContains(t, err, "create a new provider")
	assert.NotContains(t, err.Error(), "ling")
	assert.NotContains(t, err.Error(), "orm")
}

func TestAnotherUserIsRefused(t *testing.T) {
	for name, attributes := range map[string]openfeature.FlattenedContext{
		"another user":  {openfeature.TargetingKey: "orm", "plan": "free"},
		"other case":    {openfeature.TargetingKey: "LING", "plan": "free"},
		"signed out":    {"plan": "free"},
		"empty key":     {openfeature.TargetingKey: "", "plan": "free"},
		"no attributes": {},
	} {
		t.Run(name, func(t *testing.T) {
			config, source := newPlanProvider(t)
			result := config.StringEvaluation(context.Background(), "pastry", "none", attributes)
			assert.Equal(t, "none", result.Value)
			assert.Equal(t, openfeature.ErrorReason, result.Reason)
			assertRefused(t, result.Error())
			assert.Equal(t, 1, source.requests(), "only Init's")
			assert.Empty(t, drainEvents(config))
			assert.Equal(t, "free value", readPastry(config, "free").Value, "it goes on serving its own user")
			assert.Equal(t, freeHeader, config.context.activeHeader())
		})
	}
}

func TestAnotherUsersInitIsRefused(t *testing.T) {
	config, source := newPlanProvider(t)
	err := config.Init(openfeature.NewEvaluationContext("orm", map[string]any{"plan": "free"}))
	var initErr *openfeature.ProviderInitError
	require.ErrorAs(t, err, &initErr)
	assert.Equal(t, openfeature.InvalidContextCode, initErr.ErrorCode)
	assert.ErrorIs(t, err, errors.ErrAnotherUser)
	assert.NotContains(t, err.Error(), "orm")
	assert.Equal(t, 1, source.requests())
	assert.Equal(t, "free value", readPastry(config, "free").Value)
}

// The protocol's another-user-after-restart: once the user is known, initialising again with no user key (OpenFeature's
// global context often has none) is another user's: it fails and requests nothing, whether the provider is connected, its
// connection has been closed, or its last initialisation failed. The user's own key is then accepted.
func TestInitialisingAgainWithNoUserKey(t *testing.T) {
	closed := map[string]func(*Config){
		"connected":            func(*Config) {},
		"closed, active rest":  func(c *Config) { c.ActiveRest(time.Hour) },
		"closed, passive rest": func(c *Config) { c.PassiveRest(time.Hour) },
	}
	for name, closing := range closed {
		for attributes, given := range map[string]map[string]any{"empty": nil, "a plan": {"plan": "free"}} {
			t.Run(name+", "+attributes, func(t *testing.T) {
				var sources []*planSource
				config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
					sources = append(sources, &planSource{repository: repository})
					interfaces.ProcessFeaturesFor(repository, freeHeader, []*models.FeatureState{pastry(1, "free value")})
					return sources[len(sources)-1], nil
				}).ActiveRest(time.Hour)
				config.WithWaitForData(100 * time.Millisecond)
				t.Cleanup(config.Shutdown)
				ling := openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})
				require.NoError(t, config.Init(ling))
				require.Equal(t, "free value", readPastry(config, "free").Value)
				closing(config)

				err := config.Init(openfeature.NewTargetlessEvaluationContext(given))
				assertInitRefused(t, err)
				assertInitRefused(t, config.Init(openfeature.NewEvaluationContext("orm", given)))
				require.Len(t, sources, 1, "no connection is made")
				assert.Equal(t, []string{freeHeader}, sources[0].asked)
				assert.Equal(t, freeHeader, config.context.activeHeader())
				assert.Equal(t, "free value", readPastry(config, "free").Value, "the features held are unchanged")

				require.NoError(t, config.Init(ling))
				assert.Equal(t, freeHeader, sources[len(sources)-1].asked[len(sources[len(sources)-1].asked)-1])
				assert.Equal(t, "free value", readPastry(config, "free").Value)
			})
		}
	}
}

// ... and after an initialisation that failed, though only a resolution had said who the user is:
func TestInitialisingAgainWithNoUserKeyAfterAFailedInit(t *testing.T) {
	config := newAnonymousProvider(t, false)
	source := config.currentEdgeClient().(*planSource)
	require.ErrorContains(t, readPastry(config, "free").Error(), string(openfeature.ProviderNotReadyCode))
	before := source.requests()
	assertInitRefused(t, config.Init(openfeature.EvaluationContext{}))
	assert.Equal(t, before, source.requests())

	go func() {
		time.Sleep(10 * time.Millisecond)
		interfaces.ProcessFeaturesFor(source.repository, freeHeader, []*models.FeatureState{pastry(1, "free value")})
	}()
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
	assert.Equal(t, "free value", readPastry(config, "free").Value)
}

// If nobody was known yet, it is initialised as the first time, and the next resolution says who the user is:
func TestInitialisingAgainBeforeTheUserIsKnown(t *testing.T) {
	config := newAnonymousProvider(t, true)
	config.PassiveRest(time.Hour)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	_ = readPastry(config, "free")
	assertRefused(t, config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "orm"}).Error())
	assertInitRefused(t, config.Init(openfeature.EvaluationContext{}))
}

func assertInitRefused(t *testing.T, err error) {
	t.Helper()
	var initErr *openfeature.ProviderInitError
	if assert.ErrorAs(t, err, &initErr) {
		assert.Equal(t, openfeature.InvalidContextCode, initErr.ErrorCode)
		assert.ErrorIs(t, err, errors.ErrAnotherUser)
		assert.NotContains(t, err.Error(), "ling")
	}
}

func newAnonymousProvider(t *testing.T, ready bool) *Config {
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		if ready {
			interfaces.ProcessFeaturesFor(repository, "", []*models.FeatureState{pastry(1, "nobody's value")})
		}
		return &planSource{repository: repository}, nil
	}).ActiveRest(0)
	config.WithWaitForData(50 * time.Millisecond)
	t.Cleanup(config.Shutdown)
	err := config.Init(openfeature.EvaluationContext{})
	require.Equal(t, ready, err == nil)
	return config
}

// Initialised with no user key, the provider is nobody's yet: the first resolution says who the user is, even one that
// is PROVIDER_NOT_READY.
func TestTheFirstResolutionSaysWhoTheUserIs(t *testing.T) {
	for name, ready := range map[string]bool{"ready": true, "not ready": false} {
		t.Run(name, func(t *testing.T) {
			config := newAnonymousProvider(t, ready)
			first := readPastry(config, "free")
			assert.ErrorContains(t, first.Error(), string(openfeature.ProviderNotReadyCode))
			assertRefused(t, config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "orm"}).Error())
			assertRefused(t, config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{}).Error())
			assert.ErrorContains(t, readPastry(config, "paid").Error(), string(openfeature.ProviderNotReadyCode), "the user's plan may change")
		})
	}
}

// ... which may be an anonymous one, who then can't sign in:
func TestAnAnonymousUserCannotSignIn(t *testing.T) {
	config := newAnonymousProvider(t, true)
	assert.Equal(t, "nobody's value", config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{}).Value)
	assertRefused(t, readPastry(config, "free").Error())
	assert.Equal(t, "nobody's value", config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{}).Value)
}

func TestAClientEvaluatedKeyTakesAnyUser(t *testing.T) {
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
		return &planSource{repository: repository}, nil
	}).ActiveRest(0)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", nil)))
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("orm", nil)))
	for _, user := range []string{"ling", "orm", ""} {
		result := config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: user})
		assert.NoError(t, result.Error())
	}
}

// User keys are compared byte by byte: a composed e-acute and an e followed by a combining accent are two users, though they
// look the same.
func TestUserKeysThatLookTheSameAreTwoUsers(t *testing.T) {
	composed, combining := "ren\u00e9", "rene\u0301"
	for user, other := range map[string]string{composed: combining, combining: composed} {
		config := newAnonymousProvider(t, false)
		_ = config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: user})
		again := config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: user})
		assert.ErrorContains(t, again.Error(), string(openfeature.ProviderNotReadyCode))
		refused := config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: other})
		assertRefused(t, refused.Error())
		assert.NotContains(t, refused.Error().Error(), other)
	}
}
