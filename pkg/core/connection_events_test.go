package core

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The protocol's repository.connection_events: public flags and a subscription, each event once, late listeners
// told at once, and a failing listener doesn't stop the others.
func TestConnectionEvents(t *testing.T) {
	config := NewConfig("http://kohn-kaen.example", clientEvaluatedKey, nil)
	config.Logger.SetOutput(new(bytes.Buffer))
	config.repo().ProcessFeatures(readyFeatures)

	var mu sync.Mutex
	var early []models.ConnectionEvent
	config.AddConnectionEventListener(func(models.ConnectionEvent) { panic("tofu") })
	config.AddConnectionEventListener(func(event models.ConnectionEvent) {
		mu.Lock()
		early = append(early, event)
		mu.Unlock()
	})
	assert.False(t, config.EnvironmentStale())
	assert.False(t, config.ConnectionFailed())

	config.ReportStopped(errors.NewStopReason(errors.ErrServerRequestedStop, "status 236"), "stale", nil)
	config.ReportStopped(errors.NewStopReason(errors.ErrServerRequestedStop, "status 236"), "stale again", nil)
	config.ReportStopped(errors.NewStopReason(errors.ErrKeyRejected, "status 401"), "rejected", nil)

	assert.True(t, config.EnvironmentStale())
	assert.True(t, config.ConnectionFailed())
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(early) == 2 }, time.Second, time.Millisecond)
	mu.Lock()
	assert.Equal(t, []models.ConnectionEvent{models.EnvironmentStale, models.ConnectionFailed}, early, "each once, despite the panicking listener")
	mu.Unlock()

	var late []models.ConnectionEvent
	remove := config.AddConnectionEventListener(func(event models.ConnectionEvent) { late = append(late, event) })
	assert.Equal(t, []models.ConnectionEvent{models.ConnectionFailed, models.EnvironmentStale}, late, "told at once, connection_failed first")
	remove()
}

// The provider's own event comes first, then the connection event:
func TestTheConnectionEventFollowsTheProviderEvent(t *testing.T) {
	config := NewConfig("http://kohn-kaen.example", clientEvaluatedKey, nil)
	config.Logger.SetOutput(new(bytes.Buffer))
	config.repo().ProcessFeatures(readyFeatures)

	sawProviderEvent := make(chan bool, 1)
	config.AddConnectionEventListener(func(models.ConnectionEvent) {
		select {
		case <-config.EventChannel():
			sawProviderEvent <- true
		default:
			sawProviderEvent <- false
		}
	})
	config.ReportStopped(errors.NewStopReason(errors.ErrServerRequestedStop, "edge.stale"), "stale", nil)

	assert.True(t, <-sawProviderEvent, "PROVIDER_STALE was already emitted")
}
