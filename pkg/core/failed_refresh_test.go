package core

import (
	"bytes"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingRefresh is a custom edge client whose Poll fails:
type failingRefresh struct{ mockEdgeClient }

func (f *failingRefresh) Poll() error {
	f.pollCalls.Add(1)
	return errors.New("no char-siu today")
}

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}

// The protocol's failed-refresh check (polling_transport.failed_refresh): it is logged, and the features held are used.
func TestAFailedPassiveRefreshIsLoggedAndNeverFailsTheRead(t *testing.T) {
	client := &failingRefresh{}
	logs := &lockedBuffer{}
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(*Config, interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return client, nil
	}).PassiveRest(MinPollingInterval)
	config.Logger.SetOutput(logs)
	t.Cleanup(config.Shutdown)
	config.repo().ProcessFeatures([]*models.FeatureState{{ID: "1", Key: "tofu", Type: models.TypeBoolean, Version: 1, Value: true}})
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))

	detail := config.BooleanEvaluation(t.Context(), "tofu", false, nil)
	assert.True(t, detail.Value)
	assert.NoError(t, detail.Error())
	assert.Equal(t, openfeature.StaticReason, detail.Reason)
	assert.Eventually(t, func() bool { return bytes.Contains([]byte(logs.String()), []byte("no char-siu today")) }, 2*time.Second, 5*time.Millisecond)
}
