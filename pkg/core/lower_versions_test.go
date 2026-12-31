package core

import (
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The user's plan changes once their connection has stopped for good, or been closed. The connection that replaces it (from an
// application's own edge provider, which returns the same object each time) brings the new plan's features, whose versions are
// lower than those held: they are used, and so are its later ones.
func TestANewConnectionsLowerVersionsForAChangedPlan(t *testing.T) {
	for name, stopFirst := range map[string]bool{"refused, then the plan changes": true, "closed, then the plan changes": false} {
		t.Run(name, func(t *testing.T) {
			config, source := newPlanProvider(t)
			require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
			require.Equal(t, "free value", readPastry(config, "free").Value)
			if stopFirst {
				source.stop(errors.ErrKeyRejected)
				config.ReportStoppedFrom(source.repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
			} else {
				config.ActiveRest(2 * time.Hour)
			}
			require.Error(t, readPastry(config, "paid").Error())
			config.EdgeProvider = func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				source.repository = repository
				source.stop(nil)
				interfaces.ProcessFeaturesFor(repository, paidHeader, []*models.FeatureState{pastry(1, "paid value")})
				return source, nil
			}
			config.ActiveRest(3 * time.Hour)
			require.NoError(t, config.Init(openfeature.EvaluationContext{}))
			assert.Equal(t, "paid value", readPastry(config, "paid").Value)
			source.repository.ProcessFeature(pastry(2, "changed"))
			assert.Equal(t, "changed", readPastry(config, "paid").Value)
		})
	}
}

// The new connection's first features are for the user's context, whether their plan has changed or not and whatever Init is
// given, and are used though they arrive as the connection is being made: the repository knows the context by then.
func TestFeaturesThatArriveAsANewConnectionIsMade(t *testing.T) {
	for name, given := range map[string]openfeature.EvaluationContext{
		"no user key": {}, "the same plan": openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"}),
		"another plan": openfeature.NewEvaluationContext("ling", map[string]any{"plan": "paid"}),
	} {
		t.Run(name, func(t *testing.T) {
			config, source := newPlanProvider(t)
			require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
			plan, header := "free", freeHeader
			if name == "another plan" {
				plan, header = "paid", paidHeader
			}
			config.EdgeProvider = func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				source.repository = repository
				source.stop(nil)
				assert.True(t, interfaces.ReceiverFor(repository, header).ProcessFeatures([]*models.FeatureState{pastry(6, "new value")}))
				return source, nil
			}
			config.ActiveRest(2 * time.Hour)
			require.NoError(t, config.Init(given))
			assert.Equal(t, header, source.asked[len(source.asked)-1])
			assert.Equal(t, "new value", readPastry(config, plan).Value)
		})
	}
}
