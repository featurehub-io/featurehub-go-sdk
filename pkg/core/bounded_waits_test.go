package core

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hangingClient is an edge client whose Connect waits for a server that doesn't answer, until answer is closed (then
// it has the features) or it is closed:
type hangingClient struct {
	contextSource
	answer chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (h *hangingClient) Connect() {
	select {
	case <-h.answer:
		h.repository.ProcessFeatures([]*models.FeatureState{{ID: "1", Key: "tofu", Type: models.TypeBoolean, Version: 1, Value: true}})
	case <-h.closed:
	}
}
func (h *hangingClient) Close() {
	h.stopped.Store(true)
	h.once.Do(func() { close(h.closed) })
}

// The protocol's bounded-waits check (providers.initialisation.covers_start): WaitForData, and Init's own context,
// cover connecting too.
func TestInitDoesNotWaitForAServerThatNeverAnswers(t *testing.T) {
	start := func(t *testing.T, waitForData time.Duration, hangIn string) (*Config, *hangingClient) {
		client := &hangingClient{answer: make(chan struct{}), closed: make(chan struct{})}
		config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
			client.repository = repository
			if hangIn == "making the client" {
				client.Connect() // as the streaming client subscribes when it is made
			}
			return client, nil
		})
		if waitForData > 0 {
			config.WithWaitForData(waitForData)
		}
		t.Cleanup(func() {
			client.Close()
			config.Shutdown()
		})
		return config, client
	}

	for _, hangIn := range []string{"connecting", "making the client"} {
		t.Run(hangIn, func(t *testing.T) {
			config, client := start(t, 100*time.Millisecond, hangIn)
			result := make(chan error, 1)
			go func() { result <- config.Init(openfeature.EvaluationContext{}) }()
			select {
			case err := <-result:
				var initErr *openfeature.ProviderInitError
				require.ErrorAs(t, err, &initErr)
				assert.Equal(t, openfeature.GeneralCode, initErr.ErrorCode)
			case <-time.After(3 * time.Second):
				t.Fatal("Init hung")
			}

			// it carries on connecting, and says when the features arrive
			close(client.answer)
			select {
			case event := <-config.EventChannel():
				assert.Equal(t, openfeature.ProviderReady, event.EventType)
			case <-time.After(3 * time.Second):
				t.Fatal("no PROVIDER_READY")
			}
		})
	}

	t.Run("Init's context", func(t *testing.T) {
		config, _ := start(t, 0, "connecting")
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- config.InitWithContext(ctx, openfeature.EvaluationContext{}) }()
		select {
		case err := <-result:
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(3 * time.Second):
			t.Fatal("Init hung")
		}
	})
}
