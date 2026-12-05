package client

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewClient(t *testing.T) {
	t.Setenv(EnvEdgeURL, "http://ignored.server")
	t.Setenv(EnvClientAPIKey, "ignored/key")

	newConfig := New("http://some.server", "some/api-key")
	assert.Equal(t, "http://some.server", newConfig.ServerAddress, "an explicit address wins over the environment")
	assert.Equal(t, "some/api-key", newConfig.SDKKey, "an explicit key wins over the environment")
}

func TestNewReadsTheServerAddressAndClientKeyFromTheEnvironment(t *testing.T) {
	t.Setenv(EnvEdgeURL, "http://kwong.pastry:8085")
	t.Setenv(EnvClientAPIKey, "default/lingling/client-key*")
	t.Setenv(EnvServerAPIKey, "default/orm/server-key")

	newConfig := New("", "")
	assert.Equal(t, "http://kwong.pastry:8085", newConfig.ServerAddress)
	assert.Equal(t, "default/lingling/client-key*", newConfig.SDKKey, "the client key is preferred to the server key")
}

func TestNewFallsBackToTheServerKey(t *testing.T) {
	t.Setenv(EnvClientAPIKey, "")
	t.Setenv(EnvServerAPIKey, "default/orm/server-key")

	assert.Equal(t, "default/orm/server-key", New("http://some.server", "").SDKKey)
}

func TestNewWithNothingSetLeavesThemEmpty(t *testing.T) {
	t.Setenv(EnvEdgeURL, "")
	t.Setenv(EnvClientAPIKey, "")
	t.Setenv(EnvServerAPIKey, "")

	newConfig := New("", "")
	assert.Empty(t, newConfig.ServerAddress)
	assert.Empty(t, newConfig.SDKKey)
	assert.Error(t, newConfig.Validate(), "the provider can't connect without them")
}
