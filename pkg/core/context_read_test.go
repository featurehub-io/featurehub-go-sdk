package core

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A context's features can be replaced by another's at any moment of a read, which must then still answer from its own:
// checking whose features are held and reading one are a single look at them.
func TestAReadNeverGetsAnotherContextsValue(t *testing.T) {
	config, _ := newContextProvider(t, nil)
	until := time.Now().Add(2 * time.Second)
	var reads sync.WaitGroup
	for i := range 16 {
		evaluationContext, header := thailandContext, thailandHeader
		if i%2 == 1 {
			evaluationContext, header = laosContext, laosHeader
		}
		reads.Go(func() {
			for time.Now().Before(until) {
				result := config.StringEvaluation(context.Background(), "dessert", "none", evaluationContext)
				if result.Error() == nil && !assert.Equal(t, dessertFor(header), result.Value) {
					return
				}
			}
		})
	}
	reads.Wait()
}
