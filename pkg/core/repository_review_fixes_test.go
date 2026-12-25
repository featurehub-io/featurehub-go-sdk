package core

import (
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/stretchr/testify/assert"
)

func TestListenersCanReadFeatures(t *testing.T) {
	repo := createRepository()

	read := make(chan bool, 2)
	readFeature := func() {
		value, _ := getBoolean(repo, "bool")
		read <- value
	}
	repo.setListener(&repositoryListener{ready: readFeature, changed: func([]string) { readFeature() }})

	go func() {
		repo.ProcessFeatures([]*models.FeatureState{{ID: "1", Key: "bool", Type: models.TypeBoolean, Value: true, Version: 1}})
		repo.ProcessFeature(&models.FeatureState{ID: "1", Key: "bool", Type: models.TypeBoolean, Value: false, Version: 2})
	}()

	for _, want := range []bool{true, false} {
		select {
		case value := <-read:
			assert.Equal(t, want, value)
		case <-time.After(2 * time.Second):
			t.Fatal("deadlocked: a listener could not read features from within ProcessFeatures or ProcessFeature")
		}
	}
}
