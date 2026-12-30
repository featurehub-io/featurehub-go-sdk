package core

import (
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	clientEvaluatedKey = "default/lingling-kwong/orm*kornaphat"
	serverEvaluatedKey = "default/lingling-kwong/kornaphat"
)

// clearModeEnvironment makes sure no mode variable from the test's own environment is used:
func clearModeEnvironment(t *testing.T) {
	t.Setenv(EnvConnectType, "")
	t.Setenv(EnvConnectInterval, "")
}

// The protocol's environment-durations check:
func TestParseDurationAcceptsTheSharedGrammar(t *testing.T) {
	for value, expected := range map[string]time.Duration{
		"0":     0,
		"0s":    0,
		"30s":   30 * time.Second,
		"500ms": 500 * time.Millisecond,
		"1.5m":  90 * time.Second,
		"1h":    time.Hour,
		" 30s ": 30 * time.Second,
	} {
		parsed, err := ParseDuration(value)
		require.NoError(t, err, value)
		assert.Equal(t, expected, parsed, value)
	}
	for _, value := range []string{"30", "1.5", "1m30s", "-30s", "+30s", "30 s", "30S", "1us", ".5s", "ten", ""} {
		_, err := ParseDuration(value)
		assert.Error(t, err, "%q is not a duration", value)
	}
}

func TestEnvOrDefaultDurationIgnoresGoDurations(t *testing.T) {
	t.Setenv("FEATUREHUB_KWONG_PASTRY_TIMEOUT", "1m30s")
	assert.Equal(t, 5*time.Second, EnvOrDefaultDuration("FEATUREHUB_KWONG_PASTRY_TIMEOUT", 5*time.Second))
}

func TestBackoffMultiplierFromTheEnvironment(t *testing.T) {
	for value, expected := range map[string]float64{"1": 1, "1.5": 1.5, "0.5": DefaultReconnectMultiplier, "2x": DefaultReconnectMultiplier, "-1": DefaultReconnectMultiplier} {
		t.Setenv(EnvSSEBackoffMultiplier, value)
		assert.Equal(t, expected, envOrDefaultMultiplier(EnvSSEBackoffMultiplier, DefaultReconnectMultiplier), value)
	}
}

func TestStreamingSettingsFromTheEnvironment(t *testing.T) {
	clearModeEnvironment(t)
	t.Setenv(EnvSSEConnectTimeout, "12s")
	t.Setenv(EnvSSEReadTimeout, "10m")
	t.Setenv(EnvSSEInitialRetryDelay, "1500ms")
	t.Setenv(EnvSSEMaxRetryDelay, "2m")
	t.Setenv(EnvSSEBackoffMultiplier, "1.5")

	config := NewConfig("http://chago.example", clientEvaluatedKey, nil)

	assert.Equal(t, 12*time.Second, config.SSEConnectTimeout())
	assert.Equal(t, 10*time.Minute, config.SSEReadTimeout())
	policy := config.ReconnectPolicy()
	assert.Equal(t, 1500*time.Millisecond, policy.NetworkErrorDelay)
	assert.Equal(t, 2*time.Minute, policy.MaxDelay)
	assert.Equal(t, 1.5, policy.Multiplier)
}

func TestDefaultReadTimeoutIsLongerThanAQuietConnection(t *testing.T) {
	assert.Greater(t, DefaultSSEReadTimeout, QuietConnectionLimit)
}

// The protocol's environment-mode-selection check:
func TestModeFromTheEnvironment(t *testing.T) {
	cases := []struct {
		name, connectType, interval, key string
		edgeType                         models.EdgeType
		timeout                          time.Duration
		invalid                          bool
	}{
		{name: "active", connectType: "active", interval: "30s", key: clientEvaluatedKey, edgeType: models.EdgeActiveRest, timeout: 30 * time.Second},
		{name: "passive", connectType: "passive", interval: "1.5m", key: serverEvaluatedKey, edgeType: models.EdgePassiveRest, timeout: 90 * time.Second},
		{name: "upper case", connectType: "ACTIVE", interval: "5s", key: clientEvaluatedKey, edgeType: models.EdgeActiveRest, timeout: 5 * time.Second},
		{name: "trimmed", connectType: " passive ", interval: " 0 ", key: clientEvaluatedKey, edgeType: models.EdgePassiveRest, timeout: 0},
		{name: "active without an interval", connectType: "active", key: clientEvaluatedKey, invalid: true},
		{name: "passive without an interval", connectType: "passive", key: clientEvaluatedKey, invalid: true},
		{name: "streaming ignores the interval", connectType: "streaming", interval: "30s", key: clientEvaluatedKey, edgeType: models.EdgeStreaming},
		{name: "streaming a server-evaluated key", connectType: "streaming", key: serverEvaluatedKey, edgeType: models.EdgeStreaming, invalid: true},
		{name: "unknown type", connectType: "fwend", interval: "30s", key: clientEvaluatedKey, invalid: true},
		{name: "interval alone polls actively", interval: "1h", key: clientEvaluatedKey, edgeType: models.EdgeActiveRest, timeout: time.Hour},
		{name: "neither streams a client-evaluated key", key: clientEvaluatedKey, edgeType: models.EdgeStreaming},
		{name: "neither can't stream a server-evaluated key", key: serverEvaluatedKey, edgeType: models.EdgeStreaming, invalid: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(EnvConnectType, c.connectType)
			t.Setenv(EnvConnectInterval, c.interval)

			config := NewConfig("http://chago.example", c.key, nil)

			err := config.Validate()
			if c.invalid {
				var badConfig *errors.ErrBadConfig
				assert.ErrorAs(t, err, &badConfig)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, c.edgeType, config.EdgeType())
			assert.Equal(t, c.timeout, config.Timeout())
		})
	}
}

// The protocol's environment-connect-interval check (5s is the minimum, which this package's tests lower, so it is
// restored here):
func TestConnectIntervalFromTheEnvironment(t *testing.T) {
	withMinimumPollingInterval(t)
	t.Setenv(EnvConnectType, "")
	for _, valid := range []string{"0", "0s", "5s", "30s", "5000ms", "1.5m", "1h"} {
		t.Setenv(EnvConnectInterval, valid)
		assert.NoError(t, NewConfig("http://chago.example", clientEvaluatedKey, nil).Validate(), valid)
	}
	for _, invalid := range []string{"30", "3s", "500ms", "1m30s", "-30s", "30 s", "ten"} {
		t.Setenv(EnvConnectInterval, invalid)
		assert.Error(t, NewConfig("http://chago.example", clientEvaluatedKey, nil).Validate(), invalid)
	}
}

func TestAModeInCodeWinsOverTheEnvironment(t *testing.T) {
	t.Setenv(EnvConnectType, "fwend")
	t.Setenv(EnvConnectInterval, "ten")

	config := NewConfig("http://chago.example", clientEvaluatedKey, nil)
	require.Error(t, config.Validate())

	config.PassiveRest(time.Minute)
	require.NoError(t, config.Validate())
	assert.Equal(t, models.EdgePassiveRest, config.EdgeType())
	assert.Equal(t, time.Minute, config.Timeout())

	config.Streaming()
	require.NoError(t, config.Validate())
}

// A new SDK reads none of the legacy names (the protocol's providers.environment_variables.legacy_names):
func TestLegacyPollingVariablesAreNotRead(t *testing.T) {
	clearModeEnvironment(t)
	t.Setenv("FEATUREHUB_POLLING_INTERVAL", "30s")
	t.Setenv("FEATUREHUB_POLLING_PASSIVE", "true")

	config := NewConfig("http://chago.example", clientEvaluatedKey, nil)
	assert.Equal(t, models.EdgeStreaming, config.EdgeType())
}

func TestASnapshotIsPolledByDefaultFromTheEnvironment(t *testing.T) {
	t.Setenv(EnvConnectType, "")
	t.Setenv(EnvConnectInterval, "30s")
	config := NewConfig("", "", nil)
	config.Snapshot = &SnapshotOptions{URL: "http://omu-and-co.example/features"}
	require.NoError(t, config.Validate())
	assert.Equal(t, models.EdgeActiveRest, config.EdgeType())

	t.Setenv(EnvConnectType, "streaming")
	config = NewConfig("", "", nil)
	config.Snapshot = &SnapshotOptions{URL: "http://omu-and-co.example/features"}
	assert.Error(t, config.Validate())

	clearModeEnvironment(t)
	config = NewConfig("", "", nil)
	config.Snapshot = &SnapshotOptions{URL: "http://omu-and-co.example/features"}
	assert.Error(t, config.Validate(), "a snapshot has no default interval")
}
