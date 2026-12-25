package core

import (
	"context"
	"testing"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

// recordedChanges is a repository, and the keys of each change it reports:
func recordedChanges() (*ClientFeatureHubRepository, *[][]string) {
	changes := &[][]string{}
	repo := NewClientFeatureHubRepository(logrus.New())
	repo.setListener(&repositoryListener{changed: func(keys []string) { *changes = append(*changes, keys) }})
	return repo, changes
}

// The protocol's value-changes-without-version check (providers.events): any applied change is reported, whatever the
// version, unless it is only that a context change's features have arrived.
func TestAChangeAtTheSameVersionIsReported(t *testing.T) {
	feature := func(key string, change func(*models.FeatureState)) *models.FeatureState {
		f := &models.FeatureState{ID: "id-" + key, Key: key, Type: models.TypeString, Version: 3, Value: "always wonder"}
		if change != nil {
			change(f)
		}
		return f
	}
	value := func(f *models.FeatureState) { f.Value = "keep silent" }
	lock := func(f *models.FeatureState) { f.Locked = true }
	first := []*models.FeatureState{feature("ling", nil), feature("orm", nil), feature("tofu", nil)}
	second := []*models.FeatureState{feature("ling", value), feature("orm", lock), feature("tofu", nil)}

	deliveries := map[string]func(*ClientFeatureHubRepository, []*models.FeatureState){
		"streaming": func(r *ClientFeatureHubRepository, f []*models.FeatureState) { r.ProcessFeatures(f) },
		"the same context": func(r *ClientFeatureHubRepository, f []*models.FeatureState) {
			r.ProcessFeaturesForContext("userkey=ling", f)
		},
	}
	for name, deliver := range deliveries {
		t.Run(name, func(t *testing.T) {
			repo, changes := recordedChanges()
			deliver(repo, first)
			deliver(repo, second)
			deliver(repo, second)
			if assert.Len(t, *changes, 1, "once, and not again for the same set") {
				assert.ElementsMatch(t, []string{"ling", "orm"}, (*changes)[0])
			}
			held, _, _, err := repo.GetFeature(context.Background(), "orm")
			assert.NoError(t, err)
			assert.True(t, held.Locked)
		})
	}

	for name, change := range map[string]func(*models.FeatureState){
		"value": value, "lock": lock,
		"strategy": func(f *models.FeatureState) { f.StrategyID = new("isaan") },
		"type":     func(f *models.FeatureState) { f.Type = models.TypeJSON },
		"id":       func(f *models.FeatureState) { f.ID = "another" },
	} {
		t.Run("a single feature's "+name, func(t *testing.T) {
			repo, changes := recordedChanges()
			repo.ProcessFeatures(first)
			repo.ProcessFeature(feature("ling", change))
			repo.ProcessFeature(feature("ling", change))
			assert.Equal(t, [][]string{{"ling"}}, *changes)
		})
	}

	t.Run("a context change", func(t *testing.T) {
		repo, changes := recordedChanges()
		repo.ProcessFeaturesForContext("userkey=ling", first)
		repo.ProcessFeaturesForContext("userkey=orm", second)
		assert.Empty(t, *changes, "the new context's values are not a change")

		newVersion := feature("tofu", func(f *models.FeatureState) { f.Version = 4 })
		repo.ProcessFeaturesForContext("userkey=ling", []*models.FeatureState{first[0], newVersion})
		if assert.Len(t, *changes, 1) {
			assert.ElementsMatch(t, []string{"orm", "tofu"}, (*changes)[0], "a new version, or one that has gone, is")
		}
	})
}

// The protocol's late-delete check (repository.notifications.deleteFeature.which).
func TestADeleteIsOfTheFeatureWithItsID(t *testing.T) {
	for _, c := range []struct {
		name    string
		heldID  string
		delete  models.FeatureState
		deleted bool
	}{
		{"another id with the same key", "2", models.FeatureState{ID: "1", Key: "ling-orm"}, false},
		{"its id", "2", models.FeatureState{ID: "2", Key: "ling-orm"}, true},
		{"its id, under an old key", "2", models.FeatureState{ID: "2", Key: "kwong"}, true},
		{"only its key", "2", models.FeatureState{Key: "ling-orm"}, true},
		{"only another key", "2", models.FeatureState{Key: "kwong"}, false},
		{"its key, and the feature held has no id", "", models.FeatureState{ID: "1", Key: "ling-orm"}, true},
		{"neither", "2", models.FeatureState{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, changes := recordedChanges()
			repo.ProcessFeatures([]*models.FeatureState{{ID: c.heldID, Key: "ling-orm", Type: models.TypeString, Version: 1, Value: "uni"}})
			repo.ProcessDeleteFeature(&c.delete)
			_, _, _, err := repo.GetFeature(context.Background(), "ling-orm")
			if c.deleted {
				assert.Error(t, err)
				assert.Equal(t, [][]string{{"ling-orm"}}, *changes)
			} else {
				assert.NoError(t, err)
				assert.Empty(t, *changes)
			}
		})
	}
}
