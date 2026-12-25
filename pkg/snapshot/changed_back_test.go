package snapshot

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pausingRepository calls before as each full set is about to be applied, after the client has decided to use it:
type pausingRepository struct {
	interfaces.InternalRepository
	before func()
}

func (r *pausingRepository) ReceiverFor(header string) interfaces.ContextReceiver {
	return &pausingReceiver{ContextReceiver: interfaces.ReceiverFor(r.InternalRepository, header), before: r.before}
}

type pausingReceiver struct {
	interfaces.ContextReceiver
	before func()
}

func (r *pausingReceiver) ProcessFeatures(features []*models.FeatureState) bool {
	r.before()
	return r.ContextReceiver.ProcessFeatures(features)
}

// The protocol's transport.context_of_features.changed_back: Ling's plan goes from free to paid and back just as the
// answer for the first free is applied. It is for an earlier context, though its header is the same.
func TestAnAnswerFromBeforeTheContextChangedAndBackIsNotUsed(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	recorder := &recordingServer{}
	ts := recorder.start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		requests++
		value := map[bool]string{true: "old", false: "new"}[requests == 1]
		mu.Unlock()
		_, _ = w.Write([]byte(`[{"id":"f1","key":"colour","type":"STRING","version":1,"value":"` + value + `"}]`))
	}))
	onPlan := func(plan string) map[string]any {
		return map[string]any{openfeature.TargetingKey: "ling", "plan": plan}
	}

	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features", SendContext: true}, true, time.Hour)
	provider.WithWaitForData(3 * time.Second)
	var once sync.Once
	provider.EdgeProvider = func(config *core.Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		pausing := &pausingRepository{InternalRepository: repository}
		pausing.before = func() {
			once.Do(func() {
				for _, plan := range []string{"paid", "free"} {
					go func() { _ = provider.init(t, "ling", map[string]any{"plan": plan}) }()
					require.Eventually(t, func() bool {
						sent := provider.ContextAttributes()["plan"]
						return len(sent) == 1 && sent[0] == plan
					}, time.Second, time.Millisecond)
					time.Sleep(20 * time.Millisecond) // for the client to have been told
				}
			})
		}
		return NewClient(config, pausing)
	}

	require.NoError(t, provider.init(t, "ling", map[string]any{"plan": "free"}))
	assert.Equal(t, "new", provider.colour(onPlan("free")))
	assert.Len(t, recorder.seen(), 2)
}
