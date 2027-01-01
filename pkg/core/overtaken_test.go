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

func planContext(plan string) openfeature.EvaluationContext {
	return openfeature.NewEvaluationContext("ling", map[string]any{"plan": plan})
}

const goldHeader = "plan=gold,userkey=ling"

// An Init for the paid plan gives up waiting before it has begun to connect, and the user's plan is then changed to gold. When that
// Init does connect, it doesn't go back to paid (the protocol's requests.changed_by_a_listener).
func TestAnInitThatGaveUpDoesNotBringBackAnOlderPlan(t *testing.T) {
	source := &planSource{}
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source.repository = repository
		return source, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	config.WithWaitForData(50 * time.Millisecond)
	require.Error(t, config.Init(freeContext()))

	config.edgeMu.Lock()
	require.Error(t, config.Init(planContext("paid")))
	gold, err := mapEvaluationContext("ling", map[string]any{"plan": "gold"})
	require.NoError(t, err)
	sent := newSentContext(gold)
	sent.call = config.context.calls.Add(1) // as awaitContext does
	config.changeContext(sent)
	time.Sleep(50 * time.Millisecond)

	assert.Equal(t, goldHeader, config.context.activeHeader())
	source.mu.Lock()
	defer source.mu.Unlock()
	assert.Equal(t, goldHeader, source.asked[len(source.asked)-1])
	assert.NotContains(t, source.asked, paidHeader)
}

// A listener told that the connection has failed changes the plan to gold, while a change to paid is under way: the last context told
// is gold, and its features are read, when the connection fails as it is made too.
func TestAPlanChangedByAListener(t *testing.T) {
	for _, asItIsMade := range []bool{false, true} {
		t.Logf("as it is made: %v", asItIsMade)
		var sources []*planSource
		config := NewConfig("http://isaan.example", serverEvaluatedKey, func(c *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
			source := &planSource{repository: repository}
			sources = append(sources, source)
			if len(sources) == 2 && asItIsMade {
				c.ReportStoppedFrom(repository, errors.ErrKeyRejected, "rejected", nil)
			}
			return source, nil
		}).ActiveRest(time.Hour)
		t.Cleanup(config.Shutdown)
		config.WithWaitForData(500 * time.Millisecond)
		first := make(chan error, 1)
		go func() { first <- config.Init(freeContext()) }()
		require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Millisecond)
		interfaces.ProcessFeaturesFor(sources[0].repository, freeHeader, []*models.FeatureState{pastry(1, "free value")})
		require.NoError(t, <-first)

		read, again, told := make(chan string, 1), make(chan error, 1), make(chan struct{})
		config.AddConnectionEventListener(func(models.ConnectionEvent) {
			go func() { read <- readPastry(config, "gold").Value }()
			close(told)
		})
		if asItIsMade {
			config.ActiveRest(2 * time.Hour)
			go func() { again <- config.Init(planContext("paid")) }()
		} else {
			paid, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			go config.StringEvaluation(paid, "pastry", "none", onPlan("paid"))
			require.Eventually(t, func() bool { return sources[0].requests() == 2 }, time.Second, time.Millisecond)
			config.ReportStoppedFrom(sources[0].repository, errors.ErrKeyRejected, "rejected", nil)
			<-told // (a listener not told before the connection is replaced isn't told at all)
			config.ActiveRest(2 * time.Hour)
			go func() { again <- config.Init(openfeature.EvaluationContext{}) }()
			require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Millisecond)
		}
		require.Eventually(t, func() bool { return config.context.activeHeader() == goldHeader }, 2*time.Second, time.Millisecond)
		last := sources[len(sources)-1]
		require.Eventually(t, func() bool { return asItIsMade || last.requests() > 0 }, time.Second, time.Millisecond)
		interfaces.ProcessFeaturesFor(last.repository, goldHeader, []*models.FeatureState{pastry(1, "gold value")})
		assert.Equal(t, "gold value", <-read)
		assert.NoError(t, <-again)
		assert.Equal(t, goldHeader, config.context.activeHeader())
	}
}

// The other way round: a read for the paid plan is still waiting its turn when Init is called for gold.
func TestAReadDoesNotBringBackAnOlderPlanThanInits(t *testing.T) {
	source := &planSource{}
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source.repository = repository
		return source, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	config.WithWaitForData(300 * time.Millisecond)
	require.Error(t, config.Init(freeContext()))

	config.edgeMu.Lock()
	read := make(chan string, 1)
	before := config.context.calls.Load()
	go func() { read <- readPastry(config, "paid").Value }()
	require.Eventually(t, func() bool { return config.context.calls.Load() > before }, time.Second, time.Millisecond)
	gold, err := mapEvaluationContext("ling", map[string]any{"plan": "gold"})
	require.NoError(t, err)
	sent := newSentContext(gold) // as Init does, which gets edgeMu before the read does
	sent.call = config.context.calls.Add(1)
	config.setActiveContext(sent)
	source.ContextChange(sent.header)
	config.context.activeCall, config.context.initCall = sent.call, sent.call
	config.edgeMu.Unlock()
	assert.Equal(t, "none", <-read)
	assert.Equal(t, goldHeader, config.context.activeHeader())
	source.mu.Lock()
	defer source.mu.Unlock()
	assert.NotContains(t, source.asked, paidHeader)
}

type failedSource struct{ planSource }

func (*failedSource) RequestFailed() error { return errors.ErrServerError }

// A connection of the application's own that brings a full set and then says that its request failed has answered: Init doesn't ask it
// again, though it asks one that brought nothing (the protocol's same_context and initialised_again).
func TestAConnectionThatBroughtFeaturesAndThenFailedHasAnswered(t *testing.T) {
	for _, brings := range []bool{true, false} {
		source := &failedSource{}
		config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
			if brings {
				repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
			}
			return source, nil
		}).ActiveRest(0)
		t.Cleanup(config.Shutdown)
		_ = config.Init(openfeature.EvaluationContext{})
		_ = config.Init(openfeature.EvaluationContext{})
		want := 1
		if brings {
			want = 0
		}
		assert.Equal(t, want, source.requests())
	}
}

// Told that paid's features have changed the provider's, the application starts a read for gold at once: paid's read has paid's value,
// never gold's, and gold's has gold's (the protocol's asynchronous_resolution.overtaken).
func TestAReadForGoldStartedAsPaidsFeaturesArrive(t *testing.T) {
	for range 20 {
		config, source := newPlanProvider(t)
		paid, gold := make(chan string, 1), make(chan string, 1)
		asked := source.requests()
		go func() { paid <- readPastry(config, "paid").Value }()
		require.Eventually(t, func() bool { return source.requests() == asked+1 }, time.Second, time.Millisecond)
		drainEvents(config)
		interfaces.ProcessFeaturesFor(source.repository, paidHeader, []*models.FeatureState{pastry(100, "paid value")})
		go func() { gold <- readPastry(config, "gold").Value }()
		require.Eventually(t, func() bool { return source.requests() == asked+2 }, time.Second, time.Millisecond)
		interfaces.ProcessFeaturesFor(source.repository, goldHeader, []*models.FeatureState{pastry(1, "gold value")})
		assert.Equal(t, "paid value", <-paid)
		assert.Equal(t, "gold value", <-gold)
	}
}

// changingSource is an application's own connection that has something done as it is told of the paid plan:
type changingSource struct {
	planSource
	onPaid func()
}

func (s *changingSource) ContextChange(header string) {
	s.planSource.ContextChange(header)
	if header == paidHeader {
		s.onPaid()
	}
}

// An application's own connection, as it is told of the paid plan, has the plan changed to gold (on another goroutine, which it doesn't
// wait for): gold is the last context it is told, and the active one.
func TestAPlanChangedByTheConnectionItself(t *testing.T) {
	for name, change := range map[string]func(config *Config){
		"read": func(config *Config) { readPastry(config, "gold") },
		"Init": func(config *Config) { _ = config.Init(planContext("gold")) },
	} {
		t.Run(name, func(t *testing.T) {
			source := &changingSource{}
			config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				source.repository = repository
				return source, nil
			}).ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(100 * time.Millisecond)
			changed := make(chan struct{})
			source.onPaid = func() { go func() { defer close(changed); change(config) }() }
			require.Error(t, config.Init(planContext("paid")), "its features never come")
			<-changed
			assert.Equal(t, goldHeader, config.context.activeHeader())
			source.mu.Lock()
			defer source.mu.Unlock()
			assert.Equal(t, goldHeader, source.asked[len(source.asked)-1])
		})
	}
}
