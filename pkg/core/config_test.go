package core

import (
	"bytes"
	"context"
	goerrors "errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/limits"
	"sync"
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

func TestConfig(t *testing.T) {

	var edgeProvider EdgeProviderFunc

	edgeProvider = func(config *Config, internalRepository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return nil, errors.NewErrBadConfig("no edge required in this test")
	}
	// Make sure that our fluent API for NewConfig works as expected:
	newConfig := NewConfig("myserver", "mySDKKey", edgeProvider)
	newConfig.WithLogLevel(logrus.WarnLevel)
	newConfig.WithWaitForData(time.Second)
	assert.Equal(t, "myserver", newConfig.ServerAddress)
	assert.Equal(t, "mySDKKey", newConfig.SDKKey)
	assert.Equal(t, logrus.WarnLevel, newConfig.LogLevel)
	assert.Equal(t, time.Second, *newConfig.WaitForData)

	var repo = NewClientFeatureHubRepository(newConfig.Logger)

	assert.NoError(t, newConfig.SetRepository(repo))

	// Initialising fails, as the edge provider can't make a client:
	assert.Error(t, newConfig.Init(openfeature.EvaluationContext{}))
	assert.Equal(t, ProviderName, newConfig.Metadata().Name)
	assert.Nil(t, newConfig.Hooks())
}

func TestEnvironmentIDThreePart(t *testing.T) {
	config := &Config{SDKKey: "default/env-id-123/my-api-key"}
	assert.Equal(t, "env-id-123", config.EnvironmentID())
}

func TestEnvironmentIDTwoPart(t *testing.T) {
	config := &Config{SDKKey: "env-id-456/my-api-key"}
	assert.Equal(t, "env-id-456", config.EnvironmentID())
}

func TestEnvironmentIDEmptyWhenKeyInvalid(t *testing.T) {
	config := &Config{SDKKey: "notvalid"}
	assert.Equal(t, "", config.EnvironmentID())
}

func TestClientEvaluated(t *testing.T) {
	config := &Config{}

	config.SDKKey = "default/environment-id/my-secret-api-key"
	assert.False(t, config.ClientEvaluated())

	config.SDKKey = "default/environment-id/my-secret-api-key*"
	assert.True(t, config.ClientEvaluated())

	config.SDKKey = "default/environment-id/*my-secret-api-key"
	assert.True(t, config.ClientEvaluated())
}

// mockEdgeClient records Poll and ContextChange calls.
type mockEdgeClient struct {
	pollCalls         atomic.Int32 // Poll is called from the passive poll's goroutine
	connectCalls      int
	contextChangeArgs []string
	stopped           bool
	closed            atomic.Bool // Close runs while connect reads Stopped, as with the real clients
	onConnect         func()      // called from Connect, e.g. to run the fatal error handler as a rejected poll would
	onContextChange   func()      // called from ContextChange once connected, e.g. to deliver the new context's features
	connected         atomic.Bool
}

func (m *mockEdgeClient) Connect() {
	m.connectCalls++
	if m.onConnect != nil {
		m.onConnect()
	}
	m.connected.Store(true)
}
func (m *mockEdgeClient) Poll() error { m.pollCalls.Add(1); return nil }
func (m *mockEdgeClient) ContextChange(h string) {
	m.contextChangeArgs = append(m.contextChangeArgs, h)
	if m.onContextChange != nil && m.connected.Load() {
		m.onContextChange()
	}
}
func (m *mockEdgeClient) Close()        { m.closed.Store(true) }
func (m *mockEdgeClient) Stopped() bool { return m.stopped || m.closed.Load() }
func (m *mockEdgeClient) StopReason() error {
	if m.stopped {
		return errors.NewErrFromAPI("stopped by the test")
	}
	if m.closed.Load() {
		return errors.ErrClientClosed
	}
	return nil
}

func newMockEdgeProvider(client *mockEdgeClient) EdgeProviderFunc {
	return func(_ *Config, _ interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return client, nil
	}
}

func newErrorEdgeProvider(err error) EdgeProviderFunc {
	return func(_ *Config, _ interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return nil, err
	}
}

// passiveConfig returns a config of the given edge type, with a mock edge client and a known feature:
func passiveConfig(t *testing.T, setEdgeType func(*Config)) (*Config, *mockEdgeClient) {
	t.Helper()
	config := NewConfig("http://localhost", "default/env/key", nil)
	setEdgeType(config)
	config.repo().ProcessFeatures([]*models.FeatureState{
		{ID: "id-kwong-pastry", Key: "kwong-pastry", Type: models.TypeBoolean, Value: true, Version: 1},
	})
	mockClient := &mockEdgeClient{}
	config.client = mockClient
	return config, mockClient
}

func TestPassiveRestPollsOnEvaluation(t *testing.T) {
	config, mockClient := passiveConfig(t, func(c *Config) { c.PassiveRest(time.Minute) })

	assert.True(t, config.BooleanEvaluation(context.Background(), "kwong-pastry", false, nil).Value)

	// the poll runs on its own goroutine
	assert.Eventually(t, func() bool { return mockClient.pollCalls.Load() == 1 }, time.Second, time.Millisecond)
}

func TestPassiveRestDoesNotPollWhenClientIsNil(t *testing.T) {
	config, _ := passiveConfig(t, func(c *Config) { c.PassiveRest(time.Minute) })
	config.client = nil

	assert.NotPanics(t, func() {
		config.BooleanEvaluation(context.Background(), "kwong-pastry", false, nil)
	})
}

// a flag that isn't held may have been made since the last poll, and may be the only one the application reads:
func TestPassiveRestPollsForAnUnknownFeature(t *testing.T) {
	config, mockClient := passiveConfig(t, func(c *Config) { c.PassiveRest(time.Minute) })

	assert.Error(t, config.BooleanEvaluation(context.Background(), "ormkorn", false, nil).Error())

	assert.Eventually(t, func() bool { return mockClient.pollCalls.Load() == 1 }, time.Second, time.Millisecond)
}

func TestEvaluationDoesNotPollForActiveRest(t *testing.T) {
	config, mockClient := passiveConfig(t, func(c *Config) { c.ActiveRest(time.Minute) })

	config.BooleanEvaluation(context.Background(), "kwong-pastry", false, nil)

	// Give the goroutine time to run if it were going to
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int32(0), mockClient.pollCalls.Load())
}

func TestEvaluationDoesNotPollForStreaming(t *testing.T) {
	config, mockClient := passiveConfig(t, func(c *Config) { c.Streaming() })

	config.BooleanEvaluation(context.Background(), "kwong-pastry", false, nil)

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int32(0), mockClient.pollCalls.Load())
}

func TestRepositoryReadDoesNotPoll(t *testing.T) {
	config, mockClient := passiveConfig(t, func(c *Config) { c.PassiveRest(time.Minute) })

	getBoolean(config.repo(), "kwong-pastry") //nolint:errcheck

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int32(0), mockClient.pollCalls.Load())
}

// --- Shutdown ---

func TestShutdownClosesTheClientAndNilsReference(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := &Config{client: mockClient}

	config.Shutdown()

	assert.Nil(t, config.client)
}

func TestShutdownIsNoopWhenClientIsNil(t *testing.T) {
	config := &Config{}
	assert.NotPanics(t, func() { config.Shutdown() })
	assert.Nil(t, config.client)
}

func TestShutdownIsIdempotent(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := &Config{client: mockClient}

	config.Shutdown()
	assert.NotPanics(t, func() { config.Shutdown() })
	assert.Nil(t, config.client)
}

// --- Init ---

// readyFeatures is what newReadyMockEdgeProvider's clients send when they connect:
var readyFeatures = []*models.FeatureState{{ID: "id-ling", Key: "ling", Type: models.TypeBoolean, Value: true, Version: 1}}

// newReadyMockEdgeProvider returns client, which sends readyFeatures when it connects (so Init returns):
func newReadyMockEdgeProvider(client *mockEdgeClient) EdgeProviderFunc {
	return func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		client.onConnect = func() { repository.ProcessFeatures(readyFeatures) }
		client.onContextChange = client.onConnect
		return client, nil
	}
}

// isFatal reports whether err is a PROVIDER_FATAL Init error:
func isFatal(err error) bool {
	var initErr *openfeature.ProviderInitError
	return goerrors.As(err, &initErr) && initErr.ErrorCode == openfeature.ProviderFatalCode
}

func TestInitClientEvaluatedConnectsWithoutAHeader(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := NewConfig("http://fh.example.com", "default/env/key*", newReadyMockEdgeProvider(mockClient))

	require.NoError(t, config.Init(openfeature.NewEvaluationContext("alice", nil)))

	assert.Equal(t, 1, mockClient.connectCalls)
	assert.Empty(t, mockClient.contextChangeArgs)
}

func TestInitServerEvaluatedConnectsAndSendsTheEvaluationContext(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := NewConfig("http://fh.example.com", "default/env/key", newReadyMockEdgeProvider(mockClient)).ActiveRest(0)

	require.NoError(t, config.Init(openfeature.NewEvaluationContext("bob", map[string]any{"country": "australia"})))

	assert.Equal(t, 1, mockClient.connectCalls)
	require.Len(t, mockClient.contextChangeArgs, 1)
	assert.Equal(t, (&models.Context{Userkey: "bob", Country: models.ContextCountryAustralia}).GenerateHeader(), mockClient.contextChangeArgs[0])
}

func TestInitServerEvaluatedWithExistingClientOnlySendsTheContext(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := NewConfig("http://fh.example.com", "default/env/key", newMockEdgeProvider(mockClient)).ActiveRest(0)
	config.client = mockClient // already connected
	config.repo().ProcessFeatures(readyFeatures)

	require.NoError(t, config.Init(openfeature.NewEvaluationContext("carol", map[string]any{"device": "desktop"})))

	assert.Equal(t, 0, mockClient.connectCalls, "Connect should not be called again when client already exists")
	require.Len(t, mockClient.contextChangeArgs, 1)
	assert.Equal(t, (&models.Context{Userkey: "carol", Device: models.ContextDeviceDesktop}).GenerateHeader(), mockClient.contextChangeArgs[0])
}

func TestInitEdgeProviderErrorIsFatal(t *testing.T) {
	providerErr := errors.NewErrBadConfig("edge provider failed")
	config := NewConfig("http://fh.example.com", "default/env/key", newErrorEdgeProvider(providerErr)).ActiveRest(0)

	err := config.Init(openfeature.EvaluationContext{})

	assert.True(t, isFatal(err))
	assert.ErrorIs(t, err, providerErr, "the cause can be unwrapped")
	assert.Nil(t, config.client)
}

func TestInitHeaderHasEveryAttribute(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := NewConfig("http://fh.example.com", "default/env/key", newReadyMockEdgeProvider(mockClient)).ActiveRest(0)

	require.NoError(t, config.Init(openfeature.NewEvaluationContext("eve", map[string]any{
		"session": "s42", "device": "mobile", "platform": "ios", "country": "thailand", "version": "3.0.0", "plan": "enterprise",
	})))

	require.Len(t, mockClient.contextChangeArgs, 1)
	assert.Equal(t, (&models.Context{
		Userkey:  "eve",
		Session:  "s42",
		Device:   models.ContextDeviceMobile,
		Platform: models.ContextPlatformIos,
		Country:  models.ContextCountryThailand,
		Version:  "3.0.0",
		Custom:   map[string]interface{}{"plan": "enterprise"},
	}).GenerateHeader(), mockClient.contextChangeArgs[0])
}

// A second Init, after one that failed (its features haven't arrived), sends its context through the client there is:
func TestInitCalledAgainAfterAFailureSendsEachContext(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := NewConfig("http://fh.example.com", "default/env/key", newMockEdgeProvider(mockClient)).ActiveRest(0)
	config.WithWaitForData(20 * time.Millisecond)

	require.Error(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
	require.Error(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "paid"})))

	assert.Equal(t, 1, mockClient.connectCalls)
	assert.Equal(t, []string{freeHeader, paidHeader}, mockClient.contextChangeArgs)
}

func TestPollingFeaturesURLSingleKey(t *testing.T) {
	config := &Config{ServerAddress: "http://fh.example.com", SDKKey: "default/env-1/key-1"}
	assert.Equal(t, "http://fh.example.com/features?apiKey=default%2Fenv-1%2Fkey-1", config.PollingFeaturesURL(), "encoded as encodeURIComponent does")
}

func TestPollingFeaturesURLWithAdditionalKeys(t *testing.T) {
	config := &Config{ServerAddress: "http://fh.example.com", SDKKey: "default/env-1/key-1"}
	config.WithSDKKey("default/env-2/key-2").WithSDKKey("default/env-3/key-3")
	assert.Equal(t,
		"http://fh.example.com/features?apiKey=default%2Fenv-1%2Fkey-1&apiKey=default%2Fenv-2%2Fkey-2&apiKey=default%2Fenv-3%2Fkey-3",
		config.PollingFeaturesURL())
}

// The protocol's query-parameter-order check: a host's own query string comes first, without the SDK's own
// parameters, which follow in their order.
func TestEdgeURLsKeepTheHostQueryFirst(t *testing.T) {
	config := &Config{ServerAddress: "http://kwong-pastry.example/edge/?tenant=isaan&sdk_version=9&contextSha=x", SDKKey: "default/ling/orm*kornaphat"}
	config.WithSDKKey("default/omu/co")
	assert.Equal(t, "http://kwong-pastry.example/edge/features?tenant=isaan&apiKey=default%2Fling%2Form*kornaphat&apiKey=default%2Fomu%2Fco", config.PollingFeaturesURL())
	assert.Equal(t, "http://kwong-pastry.example/edge/features/default/ling/orm*kornaphat?tenant=isaan&contextSha=0&sdk_version=2", config.FeaturesURL())
}

func TestStreamingURLSendsContextShaThenSDKVersion(t *testing.T) {
	config := &Config{ServerAddress: "http://chago.example", SDKKey: "ling/orm*always-wonder"}
	assert.Equal(t, "http://chago.example/features/ling/orm*always-wonder?contextSha=0&sdk_version=2", config.FeaturesURL())
}

func TestWithSDKKeyIsFluentAndAccumulates(t *testing.T) {
	config := &Config{SDKKey: "primary/env/key"}
	result := config.WithSDKKey("extra-1").WithSDKKey("extra-2")
	assert.Same(t, config, result)
	assert.Equal(t, []string{"extra-1", "extra-2"}, config.additionalSDKKeys)
}

func TestConfigValidation(t *testing.T) {

	// Make a new config with nothing set:
	config := &Config{}

	// First thing tested is SDKKey:
	assert.Error(t, config.Validate())
	assert.Contains(t, config.Validate().Error(), "SDKKey is required")
	config.SDKKey = "some SDKKey"

	// Next is the format of the SDKKey:
	assert.Error(t, config.Validate())
	assert.Contains(t, config.Validate().Error(), "Invalid SDKKey format")
	config.SDKKey = "default/environment-id/my-secret-api-key"

	// Next is ServerAddress:
	assert.Error(t, config.Validate())
	assert.Contains(t, config.Validate().Error(), "ServerAddress is required")
	config.ServerAddress = "http://streams.test:8086"

	// Check that we can build the correct Features URL:
	featuresURL := config.FeaturesURL()
	assert.Equal(t, "http://streams.test:8086/features/default/environment-id/my-secret-api-key?contextSha=0&sdk_version=2", featuresURL)

	// Now try a valid config:
	assert.NoError(t, config.Validate())
}

// --- Closed config behaviour ---

func newClosedConfig(t *testing.T) *Config {
	t.Helper()
	ep := EdgeProviderFunc(func(_ *Config, _ interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return nil, errors.NewErrBadConfig("not needed")
	})
	cfg := NewConfig("http://server", "env/key*", ep)
	cfg.SetRepository(NewClientFeatureHubRepository(cfg.Logger))
	cfg.Shutdown()
	return cfg
}

func TestClosedConfigIsClosedTrue(t *testing.T) {
	cfg := newClosedConfig(t)
	assert.True(t, cfg.closed.Load())
}

func TestClosedConfigCloseIsIdempotent(t *testing.T) {
	cfg := newClosedConfig(t)
	assert.NotPanics(t, func() { cfg.Shutdown() })
	assert.True(t, cfg.closed.Load())
}

func TestClosedConfigNilsInternalReferences(t *testing.T) {
	cfg := newClosedConfig(t)
	assert.Nil(t, cfg.currentRepository())
	assert.Nil(t, cfg.state.Load())
	assert.Nil(t, cfg.client)
}

func TestClosedConfigInitIsFatal(t *testing.T) {
	cfg := newClosedConfig(t)
	err := cfg.Init(openfeature.EvaluationContext{})
	assert.True(t, isFatal(err))
	var closed *errors.ErrConfigClosed
	assert.ErrorAs(t, err, &closed)
}

func TestClosedConfigEmitsNoEvents(t *testing.T) {
	cfg := newClosedConfig(t)
	cfg.ReportStopped(errors.NewErrFromAPI("bad"), "stopping", nil)
	cfg.featuresChanged([]string{"ling"})
	assert.Empty(t, cfg.events)
}

func TestClosedConfigAddValueInterceptorIsNoop(t *testing.T) {
	cfg := newClosedConfig(t)
	assert.NotPanics(t, func() {
		cfg.AddValueInterceptor(interfaces.NewInterceptor(func(_ context.Context, _ string, _ interfaces.FeatureRepository, _ *models.FeatureState) (interface{}, bool) {
			return nil, false
		}))
	})
}

func TestOpenConfigIsClosedFalse(t *testing.T) {
	ep := EdgeProviderFunc(func(_ *Config, _ interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return nil, errors.NewErrBadConfig("not needed")
	})
	cfg := NewConfig("http://server", "env/key*", ep)
	assert.False(t, cfg.closed.Load())
}

func TestInitReusesExistingEdgeClient(t *testing.T) {
	var clients []*mockEdgeClient
	providerCalls := 0
	config := NewConfig("http://localhost", "default/env/*key", func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		providerCalls++
		repository.ProcessFeatures(readyFeatures)
		clients = append(clients, &mockEdgeClient{})
		return clients[len(clients)-1], nil
	})

	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))

	// the existing client is kept, and not connected a second time
	assert.Equal(t, 1, providerCalls)
	assert.Equal(t, 1, clients[0].connectCalls)

	// changing the edge type discards the client, so the next Init makes a new one
	config.Streaming()
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	assert.Equal(t, 2, providerCalls)
	assert.True(t, clients[0].closed.Load(), "the discarded client is closed")
}

func TestInitWithStoppedEdgeClientIsFatal(t *testing.T) {
	mockClient := &mockEdgeClient{}
	providerCalls := 0
	config := NewConfig("http://localhost", "default/env/key", func(c *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		providerCalls++
		return mockClient, nil
	}).ActiveRest(0)
	config.WithWaitForData(20 * time.Millisecond)

	require.Error(t, config.Init(openfeature.EvaluationContext{}))

	// e.g. the server rejected the SDK key, after Init had given up waiting for the features
	mockClient.stopped = true

	err := config.Init(openfeature.EvaluationContext{})
	assert.True(t, isFatal(err))
	var stoppedErr *errors.ErrEdgeStopped
	assert.ErrorAs(t, err, &stoppedErr)
	assert.Contains(t, err.Error(), "stopped by the test", "the error says why the client stopped")
	var apiErr *errors.ErrFromAPI
	assert.ErrorAs(t, err, &apiErr, "the cause can be unwrapped")
	assert.Equal(t, 1, providerCalls, "a stopped client is not replaced")
	assert.Equal(t, 1, mockClient.connectCalls, "a stopped client is not connected again")
	assert.Len(t, mockClient.contextChangeArgs, 1, "a stopped client is not sent the new context")
}

func TestInitIsFatalWhenClientStopsStraightAway(t *testing.T) {
	// e.g. the server rejected the SDK key on the first request
	mockClient := &mockEdgeClient{stopped: true}
	config := NewConfig("http://localhost", "default/env/key", newMockEdgeProvider(mockClient)).ActiveRest(0)

	err := config.Init(openfeature.EvaluationContext{})
	assert.True(t, isFatal(err))
	assert.Equal(t, 0, mockClient.connectCalls, "a client that is already stopped is not connected")
}

func TestReportStoppedBeforeTheFirstFeaturesIsFatal(t *testing.T) {
	config := NewConfig("http://localhost", "default/env/key", nil)
	logs := new(bytes.Buffer)
	config.Logger.SetOutput(logs)
	exited := false
	config.Logger.ExitFunc = func(int) { exited = true }

	config.ReportStopped(errors.NewErrFromAPI("bad"), "stopping", map[string]interface{}{"status": 401})

	assert.Contains(t, logs.String(), "stopping")
	assert.False(t, exited, "the SDK never exits the process")
	select {
	case event := <-config.EventChannel():
		assert.Equal(t, openfeature.ProviderError, event.EventType)
		assert.Equal(t, openfeature.ProviderFatalCode, event.ErrorCode)
		assert.Equal(t, ProviderName, event.ProviderName)
		assert.Equal(t, "stopping", event.Message)
		assert.Equal(t, 401, event.EventMetadata["status"])
		assert.Contains(t, event.EventMetadata["error"], "bad")
	default:
		t.Fatal("no event was emitted")
	}
}

func TestReportStoppedAfterTheFirstFeaturesIsStale(t *testing.T) {
	for name, reason := range map[string]error{
		"rejected":         errors.NewStopReason(errors.ErrKeyRejected, "status 401"),
		"server error":     errors.NewStopReason(errors.ErrServerError, "failure"),
		"236 / edge.stale": errors.NewStopReason(errors.ErrServerRequestedStop, "edge.stale"),
	} {
		t.Run(name, func(t *testing.T) {
			config := NewConfig("http://localhost", "default/env/key*", nil)
			logs := new(bytes.Buffer)
			config.Logger.SetOutput(logs)
			config.repo().ProcessFeatures(readyFeatures)

			config.ReportStopped(reason, "stopping", map[string]interface{}{"status": 236})

			select {
			case event := <-config.EventChannel():
				assert.Equal(t, openfeature.ProviderStale, event.EventType)
				assert.Empty(t, event.ErrorCode)
				assert.Equal(t, "stopping", event.Message)
				assert.Equal(t, 236, event.EventMetadata["status"])
				assert.Equal(t, reason.Error(), event.EventMetadata["error"])
			default:
				t.Fatal("no event was emitted")
			}
			assert.Contains(t, logs.String(), "will continue to be served")
			// the features are still served
			assert.True(t, config.BooleanEvaluation(context.Background(), "ling", false, nil).Value)
		})
	}
}

func TestShutdownDuringConnectMakesInitFatal(t *testing.T) {
	// e.g. OpenFeature replaces the provider while Connect waits for data
	mockClient := &mockEdgeClient{}
	config := NewConfig("http://localhost", "default/env/key", newMockEdgeProvider(mockClient)).ActiveRest(0)
	mockClient.onConnect = func() { config.Shutdown() }

	err := config.Init(openfeature.EvaluationContext{})

	assert.True(t, isFatal(err))
	var closedErr *errors.ErrConfigClosed
	assert.ErrorAs(t, err, &closedErr)
	assert.True(t, mockClient.closed.Load())
}

func TestFatalErrorReportedWhileTheClientIsMade(t *testing.T) {
	// e.g. streaming with a rejected key: the client reports while the edge provider makes it, under edgeMu, so
	// reporting must not block or call back into the config
	made := &mockEdgeClient{stopped: true}
	config := NewConfig("http://localhost", "default/env/*key", func(c *Config, _ interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		c.ReportStopped(errors.NewStopReason(errors.ErrKeyRejected, "status 401"), "rejected", nil)
		return made, nil
	})
	config.Logger.SetOutput(new(bytes.Buffer))

	err := config.Init(openfeature.EvaluationContext{})

	assert.True(t, isFatal(err))
	assert.Zero(t, made.connectCalls)
	event := <-config.EventChannel()
	assert.Equal(t, openfeature.ProviderFatalCode, event.ErrorCode)
}

// answeringEdgeClient has the features of each context it is told of at once. (An Init can change the context just before
// another finds the provider running, and waits for its features.)
type answeringEdgeClient struct {
	*mockEdgeClient
	repository interfaces.InternalRepository
}

func (c *answeringEdgeClient) ContextChange(header string) {
	c.mockEdgeClient.ContextChange(header)
	interfaces.ProcessFeaturesFor(c.repository, header, []*models.FeatureState{pastry(1, "value")})
}

// Inits at the same moment make one connection. (Those that find the provider running change nothing.)
func TestConcurrentInitsConnectOnce(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := NewConfig("http://localhost", "default/env/key", func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return &answeringEdgeClient{mockEdgeClient: mockClient, repository: repository}, nil
	}).ActiveRest(0)

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"visits": i}))
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		assert.NoError(t, err)
	}
	assert.Equal(t, 1, mockClient.connectCalls)
	config.edgeMu.Lock()
	defer config.edgeMu.Unlock()
	assert.NotEmpty(t, mockClient.contextChangeArgs)
}

// --- One repository per config ---

func TestSetRepositoryCannotReplaceTheRepository(t *testing.T) {
	cfg := NewConfig("http://server", "env/key*", nil)
	first := NewClientFeatureHubRepository(cfg.Logger)
	require.NoError(t, cfg.SetRepository(first))
	assert.NoError(t, cfg.SetRepository(first), "setting the same repository again is allowed")

	var alreadySet *errors.ErrRepositoryAlreadySet
	assert.ErrorAs(t, cfg.SetRepository(NewClientFeatureHubRepository(cfg.Logger)), &alreadySet)
	assert.Same(t, first, cfg.currentRepository())
}

func TestSetRepositoryAfterTheConfigMadeOneIsRefused(t *testing.T) {
	cfg := NewConfig("http://server", "env/key*", nil)
	cfg.BooleanEvaluation(context.Background(), "ling", false, nil) // makes the repository
	made := cfg.currentRepository()
	require.NotNil(t, made)

	var alreadySet *errors.ErrRepositoryAlreadySet
	assert.ErrorAs(t, cfg.SetRepository(NewClientFeatureHubRepository(cfg.Logger)), &alreadySet)
	assert.Same(t, made, cfg.currentRepository())
}

func TestSetRepositoryOnClosedConfigIsRefused(t *testing.T) {
	cfg := newClosedConfig(t)
	var closed *errors.ErrConfigClosed
	assert.ErrorAs(t, cfg.SetRepository(NewClientFeatureHubRepository(cfg.Logger)), &closed)
	assert.Nil(t, cfg.currentRepository())
}

func TestConcurrentFirstUseMakesOneRepository(t *testing.T) {
	cfg := NewConfig("http://server", "env/key*", nil)
	cfg.Logger.SetOutput(new(bytes.Buffer))

	const n = 20
	repos := make(chan interfaces.FeatureRepository, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			repos <- cfg.repo()
		}()
	}
	wg.Wait()
	close(repos)

	for repo := range repos {
		assert.Same(t, cfg.currentRepository(), repo)
	}
}

func TestEvaluationsRacingShutdownDoNotPanic(t *testing.T) {
	for i := 0; i < 50; i++ {
		cfg := NewConfig("http://server", "env/key*", nil)
		cfg.Logger.SetOutput(new(bytes.Buffer))

		var wg sync.WaitGroup
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				assert.NotPanics(t, func() {
					cfg.BooleanEvaluation(context.Background(), "flag", false, nil)
				})
			}()
		}
		cfg.Shutdown()
		wg.Wait()
	}
}

func TestInterceptorCloseCanCallBackIntoTheConfig(t *testing.T) {
	cfg := NewConfig("http://server", "env/key*", nil)
	closed := false
	cfg.AddValueInterceptor(interfaces.FeatureValueInterceptor{
		Intercept: func(context.Context, string, interfaces.FeatureRepository, *models.FeatureState) (interface{}, bool) {
			return nil, false
		},
		Close: func() {
			cfg.BooleanEvaluation(context.Background(), "ling", false, nil)
			cfg.AddValueInterceptor(interfaces.NewInterceptor(func(context.Context, string, interfaces.FeatureRepository, *models.FeatureState) (interface{}, bool) {
				return nil, false
			}))
			closed = true
		},
	})

	done := make(chan struct{})
	go func() {
		cfg.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown deadlocked on an interceptor calling back into the config")
	}
	assert.True(t, closed)
}

func TestEdgeTypeCanChangeWhileEvaluating(t *testing.T) {
	cfg := NewConfig("http://server", "env/key*", nil)
	cfg.Logger.SetOutput(new(bytes.Buffer))
	cfg.repo().ProcessFeatures([]*models.FeatureState{
		{ID: "id-always-wonder", Key: "always-wonder", Type: models.TypeBoolean, Value: true, Version: 1},
	})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			cfg.PassiveRest(time.Minute)
			cfg.ActiveRest(time.Minute)
		}
	}()
	for i := 0; i < 50; i++ {
		cfg.BooleanEvaluation(context.Background(), "always-wonder", false, nil)
	}
	wg.Wait()
	assert.Equal(t, models.EdgeActiveRest, cfg.EdgeType())
}

// currentRepository returns the repository without creating one, or nil:
func (c *Config) currentRepository() *ClientFeatureHubRepository {
	if state := c.state.Load(); state != nil {
		return state.repository
	}
	return nil
}

// edgeClient returns the current edge client, or nil:
func (c *Config) edgeClient() interfaces.EdgeClient {
	c.edgeMu.Lock()
	defer c.edgeMu.Unlock()
	return c.client
}

func TestSecondShutdownWaitsForTheFirst(t *testing.T) {
	cfg := NewConfig("http://server", "env/key*", nil)
	closing, release := make(chan struct{}), make(chan struct{})
	cfg.AddValueInterceptor(interfaces.FeatureValueInterceptor{
		Intercept: func(context.Context, string, interfaces.FeatureRepository, *models.FeatureState) (interface{}, bool) {
			return nil, false
		},
		Close: func() {
			close(closing)
			<-release
		},
	})

	go cfg.Shutdown()
	<-closing

	second := make(chan struct{})
	go func() {
		cfg.Shutdown()
		close(second)
	}()
	select {
	case <-second:
		t.Fatal("a second Close returned while the first was still closing interceptors")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	select {
	case <-second:
	case <-time.After(time.Second):
		t.Fatal("the second Close did not return once the first finished")
	}
}

func TestPassiveEdgeClientChecksTheEdgeTypeUnderTheLock(t *testing.T) {
	config := NewConfig("http://localhost", "default/env/key", nil)
	mockClient := &mockEdgeClient{}

	// as if the edge type changed to active REST after pollIfPassive's lock-free check passed
	config.ActiveRest(time.Minute)
	config.client = mockClient
	assert.Nil(t, config.passiveEdgeClient(), "an active REST client is never returned")

	config.PassiveRest(time.Minute)
	config.client = mockClient
	assert.Same(t, mockClient, config.passiveEdgeClient())
}

func TestInterceptorCallingShutdownFromCloseDoesNotHang(t *testing.T) {
	cfg := NewConfig("http://server", "env/key*", nil)
	cfg.Logger.SetOutput(new(bytes.Buffer))
	cfg.WithCloseTimeout(50 * time.Millisecond)
	cfg.AddValueInterceptor(interfaces.FeatureValueInterceptor{
		Intercept: func(context.Context, string, interfaces.FeatureRepository, *models.FeatureState) (interface{}, bool) {
			return nil, false
		},
		Close: func() { cfg.Shutdown() },
	})

	done := make(chan struct{})
	go func() {
		cfg.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("an interceptor calling Close from its Close hung Close")
	}
}

func TestCloseTimeoutDefault(t *testing.T) {
	cfg := NewConfig("http://server", "env/key*", nil)
	assert.Equal(t, DefaultCloseTimeout, cfg.CloseTimeout())
	cfg.WithCloseTimeout(-1)
	assert.Equal(t, DefaultCloseTimeout, cfg.CloseTimeout())
	cfg.WithCloseTimeout(time.Second)
	assert.Equal(t, time.Second, cfg.CloseTimeout())
}

// withMinimumPollingInterval restores the applications' minimum polling interval (TestMain lowers it) for a test:
func withMinimumPollingInterval(t *testing.T) {
	lowered := limits.PollingInterval
	limits.PollingInterval = MinPollingInterval
	t.Cleanup(func() { limits.PollingInterval = lowered })
}

func TestPollingIntervalMinimum(t *testing.T) {
	withMinimumPollingInterval(t)
	newConfig := func() *Config { return NewConfig("http://localhost", "default/env/*key", nil) }

	for _, config := range []*Config{newConfig().ActiveRest(4 * time.Second), newConfig().PassiveRest(time.Millisecond),
		newConfig().ActiveRest(-time.Second), snapshotConfig(&SnapshotOptions{URL: "http://my.app/features"}).ActiveRest(time.Second)} {
		assert.Error(t, config.Validate(), config.Timeout())
	}
	assert.ErrorContains(t, newConfig().ActiveRest(time.Second).Validate(), "at least 5s")

	for _, config := range []*Config{newConfig().ActiveRest(5 * time.Second), newConfig().PassiveRest(time.Minute),
		newConfig().ActiveRest(0), newConfig().PassiveRest(0), newConfig().Streaming(),
		snapshotConfig(&SnapshotOptions{URL: "http://my.app/features"}).PassiveRest(5 * time.Second)} {
		assert.NoError(t, config.Validate(), config.Timeout())
	}

	t.Setenv(EnvConnectType, "")
	t.Setenv(EnvConnectInterval, "1s")
	assert.Error(t, newConfig().Validate(), "the environment variable is checked too")
}

// currentEdgeClient is the edge client, or nil if there is none:
func (c *Config) currentEdgeClient() interfaces.EdgeClient {
	c.edgeMu.Lock()
	defer c.edgeMu.Unlock()
	return c.client
}
