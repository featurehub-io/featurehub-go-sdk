package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestDefaultReconnectPolicyDelays(t *testing.T) {
	policy := DefaultReconnectPolicy()

	// the protocol's reference defaults: 3s after a network error, 30s after a status, doubling up to 5 minutes
	for attempt, want := range map[int]time.Duration{1: 3 * time.Second, 2: 6 * time.Second, 3: 12 * time.Second, 7: 192 * time.Second, 8: 5 * time.Minute, 1000: 5 * time.Minute} {
		assert.Equal(t, want, policy.Delay(attempt, false, 0), "network error, attempt %d", attempt)
	}
	for attempt, want := range map[int]time.Duration{1: 30 * time.Second, 2: time.Minute, 4: 4 * time.Minute, 5: 5 * time.Minute} {
		assert.Equal(t, want, policy.Delay(attempt, true, 0), "status, attempt %d", attempt)
	}

	// a server's retry: replaces the network-error delay only, and is at least a second
	assert.Equal(t, 4*time.Second, policy.Delay(2, false, 2*time.Second))
	assert.Equal(t, time.Minute, policy.Delay(2, true, 2*time.Second))
	assert.Equal(t, MinServerRetryDelay, policy.Delay(1, false, 10*time.Millisecond), "retry: 10 is raised to a second")

	assert.Equal(t, 0, policy.MaxAttempts, "unlimited attempts")
}

func TestReconnectPolicyRetriesEveryStatusButA4xx(t *testing.T) {
	policy := DefaultReconnectPolicy()
	for _, status := range []int{100, 101, 204, 301, 302, 500, 502, 503} {
		assert.True(t, policy.RetriesStatus(status), status)
	}
	for _, status := range []int{400, 401, 403, 404, 408, 429} {
		assert.False(t, policy.RetriesStatus(status), status)
	}

	policy.ShouldRetryStatus = func(status int) bool { return status == 503 }
	assert.True(t, policy.RetriesStatus(503))
	assert.False(t, policy.RetriesStatus(500))
}

func TestReconnectPolicyIsConfigurable(t *testing.T) {
	policy := ReconnectPolicy{NetworkErrorDelay: time.Second, StatusDelay: 10 * time.Second, Multiplier: 1.5, MaxDelay: 20 * time.Second}
	assert.Equal(t, time.Second, policy.Delay(1, false, 0))
	assert.Equal(t, 2250*time.Millisecond, policy.Delay(3, false, 0))
	assert.Equal(t, 15*time.Second, policy.Delay(2, true, 0))
	assert.Equal(t, 20*time.Second, policy.Delay(3, true, 0))

	constant := ReconnectPolicy{NetworkErrorDelay: time.Second, Multiplier: 1}
	assert.Equal(t, time.Second, constant.Delay(10, false, 0))

	// unset values are the defaults
	assert.Equal(t, DefaultReconnectPolicy().Delay(2, true, 0), ReconnectPolicy{}.Delay(2, true, 0))
}

func TestReconnectPolicyJitter(t *testing.T) {
	policy := ReconnectPolicy{Jitter: 0.5}
	for range 100 {
		delay := policy.Jittered(time.Second)
		assert.True(t, delay > 500*time.Millisecond && delay <= time.Second, delay)
	}
	assert.Equal(t, time.Second, ReconnectPolicy{}.Jittered(time.Second), "no jitter")
	assert.Equal(t, MinReconnectDelay, policy.Jittered(0), "never less than the minimum")
	for range 100 {
		assert.GreaterOrEqual(t, ReconnectPolicy{Jitter: 1}.Jittered(MinReconnectDelay), MinReconnectDelay)
	}
}

func TestReconnectPolicyDelaysHaveAMinimum(t *testing.T) {
	tiny := ReconnectPolicy{NetworkErrorDelay: time.Nanosecond, StatusDelay: time.Nanosecond, Multiplier: 1, MaxDelay: time.Nanosecond}
	assert.Equal(t, MinReconnectDelay, tiny.Delay(1, false, 0))
	assert.Equal(t, MinReconnectDelay, tiny.Delay(5, true, 0))
	assert.Equal(t, MinReconnectDelay, tiny.Delay(1, false, time.Millisecond), "the cap is raised to the minimum too")
}

func TestConfigReconnectPolicy(t *testing.T) {
	t.Setenv("FEATUREHUB_SSE_MAX_RETRY_DELAY", "")
	config := NewConfig("http://localhost", "default/env/key", nil)
	assert.Equal(t, DefaultReconnectPolicy().MaxDelay, config.ReconnectPolicy().MaxDelay)
	assert.Equal(t, DefaultReconnectJitter, config.ReconnectPolicy().Jitter)

	config.WithReconnectPolicy(ReconnectPolicy{StatusDelay: time.Second, MaxAttempts: 3})
	assert.Equal(t, time.Second, config.ReconnectPolicy().StatusDelay)
	assert.Equal(t, 3, config.ReconnectPolicy().MaxAttempts)
	assert.Equal(t, DefaultReconnectNetworkErrorDelay, config.ReconnectPolicy().NetworkErrorDelay)

	config.WithSSEMaxRetryDelay(time.Minute)
	assert.Equal(t, time.Minute, config.ReconnectPolicy().MaxDelay)
	assert.Equal(t, time.Minute, config.SSEMaxRetryDelay())
}

func TestConfigHeaders(t *testing.T) {
	config := NewConfig("http://localhost", "default/env/key", nil)
	assert.Empty(t, config.Headers())

	config.WithHeader("X-Gateway-Key", "kwong pastry").WithHeader("traceparent", "ling")
	assert.Equal(t, map[string]string{"X-Gateway-Key": "kwong pastry", "traceparent": "ling"}, config.Headers())

	config.Headers()["X-Gateway-Key"] = "changed"
	assert.Equal(t, "kwong pastry", config.Headers()["X-Gateway-Key"], "Headers is a copy")
}
