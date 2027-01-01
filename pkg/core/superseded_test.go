package core

import (
	"context"
	"sync/atomic"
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

// slowSource is an edge client whose Connect doesn't return until it is told to:
type slowSource struct {
	*planSource
	connecting, finish chan struct{}
	answers            bool // it has its features as soon as it is told a context
}

func newSlowSource(repository interfaces.InternalRepository, answers bool) *slowSource {
	return &slowSource{planSource: &planSource{repository: repository}, connecting: make(chan struct{}), finish: make(chan struct{}), answers: answers}
}

func (s *slowSource) Connect() { close(s.connecting); <-s.finish }
func (s *slowSource) ContextChange(header string) {
	s.planSource.ContextChange(header)
	if s.answers {
		interfaces.ProcessFeaturesFor(s.repository, header, []*models.FeatureState{pastry(1, "value")})
	}
}

func freeContext() openfeature.EvaluationContext {
	return openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})
}

// A connection that finishes being made after a newer one was made changes nothing: the Init that made it waits for the newer
// one's features, rather than failing for good (the protocol's connection_events.superseded).
func TestAnOlderConnectionThatFinishesLateChangesNothing(t *testing.T) {
	var older *slowSource
	var newer *planSource
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		if older == nil {
			older = newSlowSource(repository, false)
			return older, nil
		}
		newer = &planSource{repository: repository}
		return newer, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	config.WithWaitForData(3 * time.Second)

	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- config.Init(freeContext()) }()
	require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Millisecond)
	<-older.connecting
	config.ActiveRest(2 * time.Hour)
	go func() { second <- config.Init(freeContext()) }()
	require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Millisecond)
	close(older.finish)
	time.Sleep(2 * stopCheckInterval)
	interfaces.ProcessFeaturesFor(newer.repository, freeHeader, []*models.FeatureState{pastry(1, "newer value")})
	require.NoError(t, <-second)
	require.NoError(t, <-first)
	assert.Same(t, newer, config.currentEdgeClient())
	assert.False(t, newer.Stopped())
	assert.True(t, older.Stopped())
	assert.Equal(t, "newer value", readPastry(config, "free").Value)
	assert.False(t, config.ConnectionFailed())
}

// ... and if it is only closed, that Init ends with an ordinary error, as another Init may still make a connection. It doesn't
// wait for one for ever:
func TestAConnectionClosedWhileItIsConnecting(t *testing.T) {
	var sources []*slowSource
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source := newSlowSource(repository, len(sources) > 0)
		if len(sources) > 0 {
			close(source.finish)
		}
		sources = append(sources, source)
		return source, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	first := make(chan error, 1)
	go func() { first <- config.Init(freeContext()) }()
	require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Millisecond)
	<-sources[0].connecting
	config.ActiveRest(2 * time.Hour)
	close(sources[0].finish)
	select {
	case err := <-first:
		var initError *openfeature.ProviderInitError
		require.ErrorAs(t, err, &initError)
		assert.Equal(t, openfeature.GeneralCode, initError.ErrorCode)
	case <-time.After(time.Second):
		t.Fatal("Init is still waiting")
	}
	require.NoError(t, config.Init(freeContext()))
	assert.Equal(t, "value", readPastry(config, "free").Value)
}

// An application's own connection isn't told the same context again once it has answered, by an Init that overlaps another (one
// for another domain, say). Until it has, or if it failed, it is:
func TestAConnectionIsNotToldAContextItHasAnswered(t *testing.T) {
	for _, answers := range []bool{true, false} {
		var source atomic.Pointer[slowSource]
		config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
			source.Store(newSlowSource(repository, answers))
			return source.Load(), nil
		}).ActiveRest(time.Hour)
		t.Cleanup(config.Shutdown)
		config.WithWaitForData(300 * time.Millisecond)
		first := make(chan error, 1)
		go func() { first <- config.Init(freeContext()) }()
		require.Eventually(t, func() bool { return source.Load() != nil }, time.Second, time.Millisecond)
		<-source.Load().connecting
		err := config.Init(freeContext())
		if answers {
			require.NoError(t, err)
			assert.Equal(t, 1, source.Load().requests())
		} else {
			require.Error(t, err)
			assert.Equal(t, 2, source.Load().requests())
		}
		close(source.Load().finish)
		<-first
	}
}

// A plan changed by a read while a connection is being made: the connection is told it, last.
func TestAPlanChangedWhileAConnectionIsMade(t *testing.T) {
	making, finish := make(chan struct{}), make(chan struct{})
	source := &planSource{}
	made := 0
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		if made++; made == 1 {
			first := newSlowSource(repository, true)
			close(first.finish)
			return first, nil
		}
		close(making)
		<-finish
		source.repository = repository
		return source, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	config.WithWaitForData(time.Second)
	require.NoError(t, config.Init(freeContext()))
	config.ActiveRest(2 * time.Hour)
	done := make(chan error, 1)
	go func() { done <- config.Init(freeContext()) }()
	<-making
	read := make(chan string, 1)
	go func() { read <- readPastry(config, "paid").Value }()
	time.Sleep(20 * time.Millisecond)
	close(finish)
	require.Eventually(t, func() bool { return source.requests() == 2 }, time.Second, time.Millisecond)
	assert.Equal(t, paidHeader, source.asked[1])
	interfaces.ProcessFeaturesFor(source.repository, paidHeader, []*models.FeatureState{pastry(1, "paid value")})
	assert.Equal(t, "paid value", <-read)
	assert.NoError(t, <-done)
}

// A read for a changed plan before any features have come waits no longer than it may, though the connection is still being made
// (by an application's edge provider that is slow), and nor does an Init:
func TestAReadWhileAConnectionIsStillBeingMade(t *testing.T) {
	finish := make(chan struct{})
	var asked atomic.Int64
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		asked.Add(1)
		<-finish
		return &planSource{repository: repository}, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	t.Cleanup(func() { close(finish) })
	config.WithWaitForData(50 * time.Millisecond)
	within := func(what string, call func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- call() }()
		select {
		case err := <-done:
			assert.Error(t, err)
		case <-time.After(time.Second):
			t.Errorf("%s is still waiting", what)
		}
	}
	within("Init", func() error { return config.Init(freeContext()) })
	within("the read", func() error { return readPastry(config, "paid").Error() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	within("the cancelled read", func() error {
		return config.StringEvaluation(ctx, "pastry", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": "paid"}).Error()
	})
	within("another Init", func() error { return config.Init(freeContext()) })
	assert.EqualValues(t, 1, asked.Load())
	assert.Equal(t, freeHeader, config.context.activeHeader(), "a read that gave up changes nothing")
}

// The first features arrive as a read that waits for them looks: it has the features, never the empty set from before them.
func TestAReadAsTheFirstFeaturesArrive(t *testing.T) {
	for range 3000 {
		repository := NewClientFeatureHubRepository(logrus.New())
		repository.contextChanged(paidHeader)
		looked := make(chan *featureSet)
		go func() {
			for {
				if set := repository.readyFor(paidHeader); set != nil {
					looked <- set
					return
				}
			}
		}()
		interfaces.ProcessFeaturesFor(repository, paidHeader, []*models.FeatureState{pastry(1, "paid value")})
		require.Len(t, (<-looked).features, 1)
	}
}

// A healthy provider's new connection brings features and then can't be made: nothing will update them, so it is STALE. If it
// brought none, nothing has changed.
func TestAHealthyProvidersNewConnectionCannotBeMade(t *testing.T) {
	for _, brings := range []bool{true, false} {
		var sources []*planSource
		config := newReplaceableProvider(t, &sources)
		time.Sleep(2 * afterInitDelay)
		drainEvents(config)
		config.EdgeProvider = func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
			if brings {
				repository.ProcessFeatures([]*models.FeatureState{pastry(2, "new value")})
			}
			return nil, errors.NewErrBadConfig("it can't be made")
		}
		config.ActiveRest(2 * time.Hour)
		require.Error(t, config.Init(openfeature.EvaluationContext{}))
		time.Sleep(2 * afterInitDelay)
		stale := 0
		for _, event := range drainEvents(config) {
			assert.NotEqual(t, openfeature.ProviderReady, event.EventType)
			if event.EventType == openfeature.ProviderStale {
				stale++
			}
		}
		if brings {
			assert.Equal(t, 1, stale)
		} else {
			assert.Zero(t, stale)
		}
	}
}

// An Init of a running provider whose new connection another Init is still making waits no longer than it may either, and leaves
// the provider as it is:
func TestAnInitWhileARunningProvidersConnectionIsBeingMade(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	making, finish := make(chan struct{}), make(chan struct{})
	config.EdgeProvider = func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		close(making)
		<-finish
		return &planSource{repository: repository}, nil
	}
	config.ActiveRest(2 * time.Hour)
	config.WithWaitForData(50 * time.Millisecond)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- config.Init(openfeature.EvaluationContext{}) }()
	<-making
	go func() { second <- config.Init(openfeature.EvaluationContext{}) }()
	select {
	case err := <-second:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Error("it is still waiting")
	}
	assert.Equal(t, "value", config.StringEvaluation(t.Context(), "pastry", "none", nil).Value)
	close(finish)
	assert.NoError(t, <-first)
}
