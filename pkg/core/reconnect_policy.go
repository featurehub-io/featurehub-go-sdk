package core

import (
	"math"
	"math/rand/v2"
	"time"
)

// The reconnect policy's defaults: the protocol's reference defaults (featurehub_edge.streaming.connection_errors).
const (
	// DefaultReconnectNetworkErrorDelay is the first delay after a network error, a timeout or the stream ending.
	DefaultReconnectNetworkErrorDelay = 3 * time.Second
	// DefaultReconnectStatusDelay is the first delay after a retried status (a 5xx, 1xx or 3xx).
	DefaultReconnectStatusDelay = 30 * time.Second
	// DefaultReconnectMultiplier multiplies the delay after each consecutive failure.
	DefaultReconnectMultiplier = 2.0
	// DefaultSSEMaxRetryDelay is the longest delay before a reconnection attempt.
	DefaultSSEMaxRetryDelay = 5 * time.Minute
	// DefaultReconnectJitter randomly shortens each delay by up to this proportion, so that many clients do not
	// all reconnect at the same moment after an outage.
	DefaultReconnectJitter = 0.5
	// MinReconnectDelay is the shortest wait before any reconnection attempt, whatever the policy or the server
	// says, so that no configuration makes a tight reconnect loop.
	MinReconnectDelay = 100 * time.Millisecond
	// MinServerRetryDelay is the shortest network-error delay a server's SSE retry: field can set: a smaller
	// value (retry: 10 is 10ms) is raised to this.
	MinServerRetryDelay = time.Second
)

// ReconnectPolicy decides how a streaming (SSE) connection to FeatureHub reconnects after it fails or ends. Start
// from DefaultReconnectPolicy and change what you need, then give it to Config.WithReconnectPolicy.
//
// The delay before the n-th consecutive attempt is the base delay (NetworkErrorDelay after a network error, a
// timeout or the stream ending, or a server's SSE retry: field if it sent one, at least MinServerRetryDelay;
// StatusDelay after a retried status) times Multiplier^(n-1), at most MaxDelay, then shortened by a random amount
// of up to Jitter of it, and never less than MinReconnectDelay. The count of consecutive failures resets when a
// connection delivers a FeatureHub event (not merely when it opens, so a server or proxy that answers and then
// drops the connection at once still backs off and, with MaxAttempts, gives up).
type ReconnectPolicy struct {
	// NetworkErrorDelay is the base delay after a network error, a timeout or the stream ending (default 3s). Like
	// every delay, it is at least MinReconnectDelay.
	NetworkErrorDelay time.Duration
	// StatusDelay is the base delay after a status that is retried (default 30s).
	StatusDelay time.Duration
	// Multiplier multiplies the delay after each consecutive failure (default 2; 1 keeps it constant).
	Multiplier float64
	// MaxDelay caps the delay (default 5 minutes).
	MaxDelay time.Duration
	// MaxAttempts, if more than zero, is the most consecutive reconnection attempts made: when they have all
	// failed the client stops for good (errors.ErrReconnectGaveUp), as for a rejection. Zero is unlimited.
	MaxAttempts int
	// Jitter shortens each delay by a random amount of up to this proportion of it, from 0 (none) to 1 (default
	// 0.5).
	Jitter float64
	// ShouldRetryStatus reports whether a connection that got this HTTP status is retried. A status that isn't
	// stops the client for good. Nil (the default) retries every status but a 4xx: a 4xx (429 included) means the
	// SDK key or environment is rejected.
	ShouldRetryStatus func(status int) bool
}

// DefaultReconnectPolicy is the protocol's reference reconnect policy: 3s after a network error, 30s after a
// retried status, doubling up to 5 minutes, unlimited attempts, every status but a 4xx retried, and up to 50%
// jitter.
func DefaultReconnectPolicy() ReconnectPolicy {
	return ReconnectPolicy{
		NetworkErrorDelay: DefaultReconnectNetworkErrorDelay,
		StatusDelay:       DefaultReconnectStatusDelay,
		Multiplier:        DefaultReconnectMultiplier,
		MaxDelay:          DefaultSSEMaxRetryDelay,
		Jitter:            DefaultReconnectJitter,
	}
}

// normalised is the policy with its unset (zero or less) durations and multiplier replaced by the defaults, its
// delays at least MinReconnectDelay, and its jitter kept between 0 and 1:
func (p ReconnectPolicy) normalised() ReconnectPolicy {
	if p.NetworkErrorDelay <= 0 {
		p.NetworkErrorDelay = DefaultReconnectNetworkErrorDelay
	}
	if p.StatusDelay <= 0 {
		p.StatusDelay = DefaultReconnectStatusDelay
	}
	if p.Multiplier < 1 {
		p.Multiplier = DefaultReconnectMultiplier
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = DefaultSSEMaxRetryDelay
	}
	p.NetworkErrorDelay = max(p.NetworkErrorDelay, MinReconnectDelay)
	p.StatusDelay = max(p.StatusDelay, MinReconnectDelay)
	p.MaxDelay = max(p.MaxDelay, MinReconnectDelay)
	p.Jitter = math.Min(math.Max(p.Jitter, 0), 1)
	return p
}

// RetriesStatus reports whether a connection that got status is retried (see ShouldRetryStatus):
func (p ReconnectPolicy) RetriesStatus(status int) bool {
	if p.ShouldRetryStatus != nil {
		return p.ShouldRetryStatus(status)
	}
	return status < 400 || status >= 500
}

// Delay is the delay before the attempt-th consecutive reconnection attempt (from 1), before jitter: after a
// retried status, or else after a network error, a timeout or the stream ending, whose base is serverRetry (at
// least MinServerRetryDelay) instead of NetworkErrorDelay if the server sent one (an SSE retry: field; zero if
// none).
func (p ReconnectPolicy) Delay(attempt int, afterStatus bool, serverRetry time.Duration) time.Duration {
	p = p.normalised()
	base := p.NetworkErrorDelay
	if afterStatus {
		base = p.StatusDelay
	} else if serverRetry > 0 {
		base = max(serverRetry, MinServerRetryDelay)
	}
	delay := float64(base) * math.Pow(p.Multiplier, float64(max(attempt, 1)-1))
	return time.Duration(math.Min(delay, float64(p.MaxDelay)))
}

// Jittered is delay shortened by a random amount of up to the policy's Jitter of it, and at least
// MinReconnectDelay:
func (p ReconnectPolicy) Jittered(delay time.Duration) time.Duration {
	jitter := p.normalised().Jitter
	if span := int64(float64(delay) * jitter); span > 0 {
		delay -= time.Duration(rand.Int64N(span))
	}
	return max(delay, MinReconnectDelay)
}
