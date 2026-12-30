package streamingclient

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The protocol's streaming-unreadable-event check (featurehub_edge.streaming.last_event_id.unreadable_events): after
// a feature event that can't be read, no Last-Event-ID is kept, not even a later event's, until the next full set.
func TestNoLastEventIDAfterAnUnreadableEvent(t *testing.T) {
	const good = `{"id":"f1","key":"kwong-pastry","version":%d,"type":"BOOLEAN","value":true}`
	for name, unreadable := range map[string]string{
		"a feature cut off":             "event: feature\ndata: {\"id\":\"f2\",\"key\":\"to",
		"a feature of the wrong kind":   "event: feature\ndata: [1]",
		"a null feature":                "event: feature\ndata: null",
		"an empty feature":              "event: feature\ndata:",
		"a deletion cut off":            "event: delete_feature\ndata: {\"id\":",
		"a null deletion":               "event: delete_feature\ndata: null",
		"a full set cut off":            "event: features\ndata: [{\"id\":",
		"a full set that is null":       "event: features\ndata: null",
		"a full set of the wrong kind":  "event: features\ndata: {}",
		"a features event with no data": "event: features",
	} {
		t.Run(name, func(t *testing.T) {
			server := &sseServer{}
			ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
				switch connection {
				case 1:
					fmt.Fprintf(w, "id: 1\nevent: features\ndata: ["+good+"]\n\n", 1)
					fmt.Fprintf(w, "id: 2\n%s\n\n", unreadable)
					fmt.Fprintf(w, "id: 3\nevent: feature\ndata: "+good+"\n\n", 2)
				case 2:
					fmt.Fprint(w, "id: 4\nevent: ack\ndata: {}\n\n") // not a full set
				case 3:
					fmt.Fprintf(w, "id: 5\nevent: features\ndata: ["+good+"]\n\n", 3)
				default:
					f.Flush()
					<-r.Context().Done()
				}
			})
			_, repo := newSSETestClient(t, ts.URL, func(config *core.Config) { config.WithReconnectPolicy(quickReconnects) })

			require.Eventually(t, func() bool { return len(server.connections()) == 4 }, 5*time.Second, 10*time.Millisecond)
			assert.Equal(t, []string{"", "", "", "5"}, server.connections())
			assert.True(t, boolFeature(repo, "kwong-pastry"), "the features held are kept")
		})
	}
}

// Entries of a full set that aren't features are skipped, and the rest are used (repository.notifications.features):
func TestAFullSetSkipsEntriesThatAreNotFeatures(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	repo := client.repository.(*core.ClientFeatureHubRepository)
	client.handleEvent(&testEvent{event: "features", data: `[null,{"id":"f1","key":"tofu","version":1,"type":"BOOLEAN","value":true},{"id":"f2","version":1},{"id":"f3","key":"juad","type":"BOOLEAN","value":true}]`})
	assert.True(t, boolFeature(repo, "tofu"))
	assert.True(t, repo.IsReady())
	_, _, _, err := repo.GetFeature(context.Background(), "juad")
	assert.Error(t, err, "it has no version")
}

// An event that can be read, but whose feature isn't valid, is skipped, and its id is kept:
func TestAnInvalidFeatureIsSkippedAndItsIDKept(t *testing.T) {
	for _, data := range []string{`{}`, `{"id":"f2","key":"juad","type":"BOOLEAN","value":true}`, `{"id":"f2","key":"juad","type":"BOOLEAN","version":null}`, `{"id":"f2","key":"juad","version":1}`} {
		client, _ := newTestStreamingClient(t)
		repo := client.repository.(*core.ClientFeatureHubRepository)
		client.handleEvent(&testEvent{id: "1", event: "features", data: `[]`})
		client.handleEvent(&testEvent{id: "2", event: "feature", data: data})
		assert.Equal(t, "2", client.eventID.last(), data)
		_, _, _, err := repo.GetFeature(context.Background(), "juad")
		assert.Error(t, err, data)
	}
}
