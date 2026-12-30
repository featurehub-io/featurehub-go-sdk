package core

import (
	"context"
	"net/http"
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

// features that arrive at the moment Init gives up still leave OpenFeature with a ready provider, though OpenFeature
// records Init's error on its own goroutine:
func TestFeaturesArrivingAsInitGivesUpLeaveTheProviderReady(t *testing.T) {
	config := NewConfig("http://isaan.example", clientEvaluatedKey, nil)
	finished := config.initStarted()
	require.Error(t, config.gaveUp(context.DeadlineExceeded))
	config.repo().ProcessFeatures(readyFeatures)
	assertNoEvent(t, config)
	finished()
	assertNoEvent(t, config)
	assert.Equal(t, openfeature.ProviderReady, nextEvent(t, config).EventType)
}

// the same just after Init has returned:
func TestFeaturesArrivingJustAfterInitGaveUpLeaveTheProviderReady(t *testing.T) {
	config := NewConfig("http://isaan.example", clientEvaluatedKey, nil)
	finished := config.initStarted()
	require.Error(t, config.gaveUp(context.DeadlineExceeded))
	finished()
	config.repo().ProcessFeatures(readyFeatures)
	changed := *readyFeatures[0]
	changed.Version = 2
	config.repo().ProcessFeatures([]*models.FeatureState{&changed})
	assertNoEvent(t, config)
	assert.Equal(t, openfeature.ProviderReady, nextEvent(t, config).EventType)
	assert.Equal(t, openfeature.ProviderConfigChange, nextEvent(t, config).EventType, "in order")
}

// A provider that has gone stale stays stale when it is registered again, for another domain say: OpenFeature makes it
// READY when Init returns.
func TestAStaleProviderRegisteredAgainIsStaleAgain(t *testing.T) {
	config, source := newPlanProvider(t)
	reason := errors.NewStopReason(errors.ErrServerRequestedStop, "status 236")
	source.stop(reason)
	config.ReportStopped(reason, "stop", nil)
	require.Equal(t, openfeature.ProviderStale, nextEvent(t, config).EventType)

	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
	assert.Equal(t, openfeature.ProviderStale, nextEvent(t, config).EventType)
	assertNoEvent(t, config)
}

// An Init that gave up on its new context's features is announced as ready when they arrive:
func TestAContextWhoseFeaturesAreLateForInitIsAnnounced(t *testing.T) {
	for name, wait := range map[string]func(*Config) error{
		"time limit": func(config *Config) error {
			return config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "paid"}))
		},
		"cancelled": func(config *Config) error {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			config.WaitForData = nil
			return config.InitWithContext(ctx, openfeature.NewEvaluationContext("ling", map[string]any{"plan": "paid"}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			config, source := newPlanProvider(t)
			config.ActiveRest(time.Hour) // closes the connection, so Init makes another
			require.Error(t, wait(config))
			interfaces.ProcessFeaturesFor(source.repository, paidHeader, []*models.FeatureState{pastry(5, "paid value")})
			assert.Equal(t, openfeature.ProviderReady, nextEvent(t, config).EventType)
			assertNoEvent(t, config)
			assert.Equal(t, "paid value", readPastry(config, "paid").Value)
		})
	}
}

// A provider rejected before it had features can be given another key and started again:
func TestARejectedProviderCanBeStartedAgain(t *testing.T) {
	rejected := true
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(config *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source := &planSource{repository: repository}
		if rejected {
			source.reason = errors.NewStopReason(errors.ErrKeyRejected, "status 403")
			config.ReportStopped(source.reason, "rejected", nil)
		} else {
			repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
		}
		return source, nil
	})
	t.Cleanup(config.Shutdown)
	require.True(t, isFatal(config.Init(openfeature.EvaluationContext{})))
	require.True(t, config.ConnectionFailed())

	rejected = false
	config.ActiveRest(0)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	result := config.StringEvaluation(t.Context(), "pastry", "none", openfeature.FlattenedContext{})
	assert.NoError(t, result.Error())
	assert.Equal(t, "value", result.Value)
	assert.False(t, config.ConnectionFailed(), "the new connection has not failed")
}

// The first Shutdown is limited by the close timeout, not only one that waits for it:
func TestTheFirstShutdownIsLimited(t *testing.T) {
	config := NewConfig("http://isaan.example", clientEvaluatedKey, nil)
	config.WithCloseTimeout(50 * time.Millisecond)
	config.Logger.SetLevel(logrus.PanicLevel)
	release := make(chan struct{})
	defer close(release)
	config.AddValueInterceptor(interfaces.FeatureValueInterceptor{Close: func() { <-release }})
	done := make(chan struct{})
	go func() {
		config.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown is still waiting for the interceptor")
	}
}

// The protocol's initialise-after-shutdown:
func TestAfterShutdownEveryErrorSaysANewProviderIsNeeded(t *testing.T) {
	config, _ := newPlanProvider(t)
	config.Shutdown()
	err := config.Init(openfeature.EvaluationContext{})
	assert.True(t, isFatal(err))
	assert.ErrorContains(t, err, "create a new provider")
	assert.ErrorContains(t, readPastry(config, "free").Error(), "create a new provider")
}

// Shutdown ends the wait of a resolution at once, which is PROVIDER_NOT_READY:
func TestShutdownEndsAResolutionsWait(t *testing.T) {
	config, source := newPlanProvider(t)
	config.WithWaitForData(time.Minute)
	result := make(chan openfeature.StringResolutionDetail, 1)
	go func() { result <- readPastry(config, "paid") }()
	require.Eventually(t, func() bool { return source.requests() == 2 }, time.Second, time.Millisecond)
	config.Shutdown()
	select {
	case r := <-result:
		assert.ErrorContains(t, r.Error(), string(openfeature.ProviderNotReadyCode))
	case <-time.After(time.Second):
		t.Fatal("still waiting")
	}
}

func TestWithLogLevelSetsTheLoggersLevel(t *testing.T) {
	config := NewConfig("http://isaan.example", clientEvaluatedKey, nil)
	config.WithLogLevel(logrus.DebugLevel)
	assert.Equal(t, logrus.DebugLevel, config.Logger.GetLevel())
	(&Config{}).WithLogLevel(logrus.DebugLevel) // no logger: nothing to set
}

func TestAdditionalKeysAreValidated(t *testing.T) {
	for name, test := range map[string]struct {
		config *Config
		valid  bool
	}{
		"polling":               {NewConfig("http://isaan.example", clientEvaluatedKey, nil).ActiveRest(0).WithSDKKey("default/two/*key").(*Config), true},
		"streaming":             {NewConfig("http://isaan.example", clientEvaluatedKey, nil).Streaming().WithSDKKey("default/two/*key").(*Config), false},
		"not a key":             {NewConfig("http://isaan.example", clientEvaluatedKey, nil).ActiveRest(0).WithSDKKey("secret*").(*Config), false},
		"empty":                 {NewConfig("http://isaan.example", clientEvaluatedKey, nil).ActiveRest(0).WithSDKKey("").(*Config), false},
		"other evaluation":      {NewConfig("http://isaan.example", clientEvaluatedKey, nil).ActiveRest(0).WithSDKKey("default/two/secret").(*Config), false},
		"both server-evaluated": {NewConfig("http://isaan.example", serverEvaluatedKey, nil).ActiveRest(0).WithSDKKey("default/two/secret").(*Config), true},
	} {
		t.Run(name, func(t *testing.T) {
			err := test.config.Validate()
			if test.valid {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "secret")
		})
	}
}

type (
	level   int
	ratio   float32
	enabled bool
	region  string
)

// Attributes of named types are what they are made of, as strings of a named type always were:
func TestNamedTypesInAContextMatch(t *testing.T) {
	for name, value := range map[string]any{"int": level(5), "float": ratio(5), "duration": time.Duration(5), "list": []level{4, 5}, "mixed list": []any{level(5)}, "status": http.StateActive} {
		t.Run(name, func(t *testing.T) {
			mapped := mapContext(t, "", map[string]any{"score": value})
			want := float64(5)
			if name == "status" {
				want = 1
			}
			strategies := models.Strategies{{ID: "s", Attributes: []*models.StrategyAttribute{{FieldName: "score", Type: "NUMBER", Conditional: "EQUALS", Values: []any{want}}}}}
			assert.NotNil(t, strategies.Match(mapped, "id"))
			assert.NotContains(t, mapped.GenerateHeader(), "ns", "sent as the number it is matched as")
		})
	}
	mapped := mapContext(t, "", map[string]any{"on": enabled(true), "region": region("isaan")})
	assert.Equal(t, "on=true,region=isaan", mapped.GenerateHeader())
}

// Of a well-known attribute given in several cases, the lowercase one wins, else always the same one:
func TestAttributesInSeveralCasesAreReadTheSameEveryTime(t *testing.T) {
	for range 200 {
		exact := mapContext(t, "", map[string]any{"Country": "laos", "country": "thailand", "COUNTRY": "nz", "TargetingKey": "orm", "targetingKey": "ling"})
		require.Equal(t, "country=thailand,userkey=ling", exact.GenerateHeader())
		variants := mapContext(t, "", map[string]any{"Country": "laos", "COUNTRY": "nz", "country": nil})
		require.Equal(t, "country=nz", variants.GenerateHeader())
	}
}
