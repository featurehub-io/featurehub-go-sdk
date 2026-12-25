package core

import (
	"context"
	"testing"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

// The protocol's recreated-feature check (repository.update_rule_other_feature): a feature with a held one's key and
// another id is the feature deleted and made again. A full set replaces the held one whatever the versions; a single
// feature may be a late update to the old one, so it goes by the version.
func TestAFeatureDeletedAndMadeAgainIsReplacedByAFullSet(t *testing.T) {
	feature := func(id string, version int64, value string) *models.FeatureState {
		return &models.FeatureState{ID: id, Key: "ling-orm", Type: models.TypeString, Version: version, Value: value}
	}
	var changes [][]string
	repo := NewClientFeatureHubRepository(logrus.New())
	repo.setListener(&repositoryListener{changed: func(keys []string) { changes = append(changes, keys) }})
	value := func() any {
		_, _, value, err := repo.GetFeature(context.Background(), "ling-orm")
		assert.NoError(t, err)
		return value
	}
	repo.ProcessFeatures([]*models.FeatureState{feature("1", 7, "always wonder")})

	repo.ProcessFeature(feature("2", 1, "keep silent"))
	assert.Equal(t, "always wonder", value(), "a single feature doesn't replace it")
	repo.ProcessFeatures([]*models.FeatureState{feature("1", 6, "chago")})
	assert.Equal(t, "always wonder", value(), "nor does an older version of the same feature")
	assert.Empty(t, changes)

	repo.ProcessFeatures([]*models.FeatureState{feature("2", 1, "keep silent")})
	assert.Equal(t, "keep silent", value())
	repo.ProcessFeatures([]*models.FeatureState{feature("3", 1, "fiona")})
	assert.Equal(t, "fiona", value())
	assert.Equal(t, [][]string{{"ling-orm"}, {"ling-orm"}}, changes, "another feature is a change, at the same version too")
}

// Two environments (API keys) with a feature of the same key: the highest version is taken, then the last, so the
// value and the changes reported don't flip on every poll.
func TestAKeyTwiceInAFullSetIsAlwaysTheSameFeature(t *testing.T) {
	set := func(versions ...int64) (features []*models.FeatureState) {
		for i, version := range versions {
			id := []string{"ling", "orm"}[i]
			features = append(features, &models.FeatureState{ID: id, Key: "tofu", Type: models.TypeString, Version: version, Value: id})
		}
		return features
	}
	for _, c := range []struct {
		features []*models.FeatureState
		value    string
	}{{set(3, 1), "ling"}, {set(1, 3), "orm"}, {set(2, 2), "orm"}} {
		var changes [][]string
		repo := NewClientFeatureHubRepository(logrus.New())
		repo.setListener(&repositoryListener{changed: func(keys []string) { changes = append(changes, keys) }})
		for range 3 {
			repo.ProcessFeatures(c.features)
			_, _, value, err := repo.GetFeature(context.Background(), "tofu")
			assert.NoError(t, err)
			assert.Equal(t, c.value, value)
		}
		assert.Empty(t, changes)
	}
}
