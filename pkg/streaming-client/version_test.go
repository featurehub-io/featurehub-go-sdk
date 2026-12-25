package streamingclient

import (
	"context"
	"testing"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
)

// The protocol's version-not-a-number, streaming. A delete only needs the feature's id or key.
func TestAnEventWithAVersionThatIsNotANumber(t *testing.T) {
	for _, version := range []string{`"kwong"`, `"5"`} {
		t.Run(version, func(t *testing.T) {
			logger, _ := test.NewNullLogger()
			repository := core.NewClientFeatureHubRepository(logger)
			client := &StreamingClient{config: core.NewConfig("http://localhost", "default/env/key*", nil), logger: logger, repository: repository}
			value := func(key string) any {
				_, _, value, _ := repository.GetFeature(context.Background(), key)
				return value
			}
			orm := `{"id":"f2","key":"orm","type":"STRING","value":"kwong","version":` + version + `}`

			assert.True(t, client.applyEvent(&testEvent{event: "features", data: `[` + orm + `,{"id":"f1","key":"ling","type":"STRING","value":"orm","version":2}]`}))
			assert.Equal(t, "orm", value("ling"))
			assert.Nil(t, value("orm"))

			assert.True(t, client.applyEvent(&testEvent{event: "feature", data: orm}))
			assert.Nil(t, value("orm"))

			assert.True(t, client.applyEvent(&testEvent{event: "delete_feature", data: `{"id":"f1","key":"ling","version":` + version + `}`}))
			assert.Nil(t, value("ling"))
		})
	}
}
