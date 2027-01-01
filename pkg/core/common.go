package core

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/sirupsen/logrus"
)

// EdgeProviderFunc makes the provider's connection, when Init is called. The provider can't go on without it, and holds a lock
// until it returns: it must not use the config (but for its settings and ReportStopped), nor wait for another goroutine that does
// (one that reads a flag, say), as that one may be waiting for the connection.
type EdgeProviderFunc func(config *Config, internalRepository interfaces.InternalRepository) (interfaces.EdgeClient, error)

// The environment variables the SDK reads its configuration from (the protocol's
// providers.environment_variables), when it is not given in code. Code always wins, setting by setting. A variable
// that is empty (after trimming whitespace) is the same as one that isn't set. FEATUREHUB_EDGE_URL,
// FEATUREHUB_CLIENT_API_KEY and FEATUREHUB_SERVER_API_KEY are read by client.New, and FEATUREHUB_LOCAL_YAML by the
// interceptors package.
const (
	// EnvConnectType chooses the mode when none is set in code: active (ActiveRest), passive (PassiveRest) or
	// streaming (Streaming), in any case. Anything else is a validation error.
	EnvConnectType = "FEATUREHUB_CONNECT_TYPE"
	// EnvConnectInterval is the polling interval of both active and passive polling, when none is set in code: a
	// duration of 0 (poll once) or at least 5s. Set without EnvConnectType, it chooses active polling. Streaming
	// doesn't use it.
	EnvConnectInterval = "FEATUREHUB_CONNECT_INTERVAL"
	// EnvPollingRequestTimeout is how long a polling request may take (default 8s).
	EnvPollingRequestTimeout = "FEATUREHUB_POLLING_REQ_TIMEOUT"
	// EnvSSEConnectTimeout is how long opening a stream may take before the attempt fails (default 30s).
	EnvSSEConnectTimeout = "FEATUREHUB_SSE_CONNECT_TIMEOUT"
	// EnvSSEReadTimeout is how long an open stream may go without data before it is reconnected (default
	// DefaultSSEReadTimeout). It should be more than 5 minutes, as Edge may send nothing for that long.
	EnvSSEReadTimeout = "FEATUREHUB_SSE_READ_TIMEOUT"
	// EnvSSEInitialRetryDelay is the reconnect policy's NetworkErrorDelay, the wait before the first reconnection
	// after a failure (default 3s).
	EnvSSEInitialRetryDelay = "FEATUREHUB_SSE_INITIAL_RETRY_DELAY"
	// EnvSSEMaxRetryDelay is the reconnect policy's MaxDelay, the longest wait between reconnections (default 5m).
	EnvSSEMaxRetryDelay = "FEATUREHUB_SSE_MAX_RETRY_DELAY"
	// EnvSSEBackoffMultiplier is the reconnect policy's Multiplier: a number, at least 1 (default 2).
	EnvSSEBackoffMultiplier = "FEATUREHUB_SSE_BACKOFF_MULTIPLIER"
)

// durationPattern is the one duration format every FeatureHub SDK reads from the environment (the protocol's
// providers.environment_variables.durations): a number, with an optional fraction, and a lowercase unit (ms, s, m
// or h), or 0. Deliberately not time.ParseDuration: there are no compound values (1m30s), signs, spaces or other
// units, and the unit is required ("30" would mean seconds to one SDK and milliseconds to another).
var durationPattern = regexp.MustCompile(`^(0|[0-9]+(\.[0-9]+)?(ms|s|m|h))$`)

// multiplierPattern is the format of EnvSSEBackoffMultiplier, a number rather than a duration:
var multiplierPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// ParseDuration reads a duration in the format every FeatureHub SDK reads from the environment: a number, with an
// optional fraction, followed by ms, s, m or h (such as 30s, 500ms, 1.5m or 1h), or 0. Whitespace around it is
// ignored. Anything else, including Go durations such as 1m30s, is an error.
func ParseDuration(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if !durationPattern.MatchString(value) {
		return 0, fmt.Errorf("%q is not a duration: use a number and a unit, ms, s, m or h (such as 30s or 500ms), or 0", value)
	}
	if value == "0" {
		return 0, nil
	}
	unit := time.Millisecond
	number := strings.TrimSuffix(value, "ms")
	if number == value {
		number = value[:len(value)-1]
		switch value[len(value)-1] {
		case 's':
			unit = time.Second
		case 'm':
			unit = time.Minute
		case 'h':
			unit = time.Hour
		}
	}
	amount, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration: %w", value, err)
	}
	return time.Duration(amount * float64(unit)), nil
}

// envSetting is an environment variable's value, trimmed, and whether it is set (present and not empty):
func envSetting(name string) (string, bool) {
	value := strings.TrimSpace(os.Getenv(name))
	return value, value != ""
}

func EnvOrDefaultStr(env, defaultValue string) string {
	e, ok := envSetting(env)
	if !ok {
		return defaultValue
	}
	return e
}

// EnvOrDefaultDuration reads a duration (see ParseDuration) from an environment variable, or returns defaultValue
// if it isn't set. A value that isn't a duration is logged as a warning, and defaultValue is used.
func EnvOrDefaultDuration(env string, defaultValue time.Duration) time.Duration {
	e, ok := envSetting(env)
	if !ok {
		return defaultValue
	}
	conv, err := ParseDuration(e)
	if err != nil {
		logrus.WithField("variable", env).WithError(err).Warnf("ignored %s, using %s", env, defaultValue)
		return defaultValue
	}
	return conv
}

// envOrDefaultMultiplier reads EnvSSEBackoffMultiplier: a number, at least 1. Anything else is logged as a warning
// and defaultValue is used.
func envOrDefaultMultiplier(env string, defaultValue float64) float64 {
	e, ok := envSetting(env)
	if !ok {
		return defaultValue
	}
	if multiplierPattern.MatchString(e) {
		if multiplier, err := strconv.ParseFloat(e, 64); err == nil && multiplier >= 1 {
			return multiplier
		}
	}
	logrus.WithField("variable", env).Warnf("ignored %s=%q, which must be a number of at least 1, using %v", env, e, defaultValue)
	return defaultValue
}
