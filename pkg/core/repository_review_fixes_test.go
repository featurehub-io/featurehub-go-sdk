package core

import (
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/pkg/models"
	"github.com/stretchr/testify/assert"
)

func TestReadyListenerCanReadFeaturesOnSingleFeatureUpdate(t *testing.T) {
	repo := createRepository()

	done := make(chan bool, 1)
	repo.setListener(&repositoryListener{ready: func() {
		value, _ := getBoolean(repo, "bool")
		done <- value
	}})

	go repo.ProcessFeature(&models.FeatureState{ID: "1", Key: "bool", Type: models.TypeBoolean, Value: true, Version: 1})

	select {
	case value := <-done:
		assert.True(t, value)
	case <-time.After(2 * time.Second):
		t.Fatal("deadlocked: readiness listener could not read features from within ProcessFeature")
	}
}
