package core

import (
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What an edge client brings once it has been replaced is ignored, however late it comes: it may have decided to apply it
// just before it was closed.
func TestLateFeaturesFromAReplacedConnectionAreIgnored(t *testing.T) {
	var sources []*planSource
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source := &planSource{repository: repository}
		sources = append(sources, source)
		repository.ProcessFeatures([]*models.FeatureState{pastry(int64(len(sources)), "from its own connection")})
		return source, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	read := func() any { return config.StringEvaluation(t.Context(), "pastry", "none", nil).Value }
	old := sources[0].repository
	receiver := interfaces.ReceiverFor(old, "")
	assert.True(t, receiver.Current())

	config.ActiveRest(2 * time.Hour)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	require.Len(t, sources, 2)
	drainEvents(config)

	late := []*models.FeatureState{pastry(9, "late")}
	old.ProcessFeatures(late)
	interfaces.ProcessFeaturesFor(old, "", late)
	old.ProcessFeature(late[0])
	old.ProcessDeleteFeature(late[0])
	assert.False(t, receiver.Current())
	assert.False(t, receiver.ProcessFeatures(late))
	assert.False(t, receiver.ProcessFeature(late[0]))
	assert.False(t, receiver.ProcessDeleteFeature(late[0]))
	assert.False(t, interfaces.ReceiverFor(old, "").Current())
	assert.Equal(t, "from its own connection", read())
	assert.Empty(t, drainEvents(config))

	sources[1].repository.ProcessFeature(pastry(3, "new"))
	assert.Equal(t, "new", read())
}
