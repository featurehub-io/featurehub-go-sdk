package client

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/updater"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// edgeRequest is a request as the server got it, its URL exactly as sent:
type edgeRequest struct {
	method, uri string
	header      http.Header
}

// newRecordingEdge answers polls with body, streams with the features in stream, and updates with a 200. It gives each
// request to the channel.
func newRecordingEdge(t *testing.T, poll, stream string) (*httptest.Server, <-chan edgeRequest) {
	requests := make(chan edgeRequest, 100)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- edgeRequest{r.Method, r.RequestURI, r.Header.Clone()}
		switch {
		case r.Method == http.MethodPut:
		case strings.HasSuffix(r.URL.Path, "/features"):
			_, _ = io.WriteString(w, poll)
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: features\ndata: %s\n\n", stream)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return server, requests
}

func started(t *testing.T, config *core.Config) *core.Config {
	config.Logger.SetOutput(io.Discard)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	return config
}

// Every API key reaches the server, in order, and the features of every environment are held:
func TestPollingSendsEveryKeyAndHoldsEveryEnvironmentsFeatures(t *testing.T) {
	server, requests := newRecordingEdge(t, `[
		{"id":"ling","features":[{"id":"1","key":"pastry","version":1,"type":"STRING","value":"kwong"}]},
		{"id":"orm","features":[{"id":"2","key":"tofu","version":1,"type":"STRING","value":"char-siu"}]},
		{"id":"fiona","features":[{"id":"3","key":"chicken","version":1,"type":"STRING","value":"abu"}]}]`, "")
	for name, start := range map[string]func(*core.Config) *core.Config{
		"active":  func(c *core.Config) *core.Config { return c.ActiveRest(0) },
		"passive": func(c *core.Config) *core.Config { return c.PassiveRest(outageInterval) },
	} {
		t.Run(name, func(t *testing.T) {
			config := start(New(server.URL, "default/ling/key*1"))
			config.WithSDKKey("default/orm/key*2").WithSDKKey("default/fiona/key*3")
			started(t, config)
			assert.Equal(t, "/features?apiKey=default%2Fling%2Fkey*1&apiKey=default%2Form%2Fkey*2&apiKey=default%2Ffiona%2Fkey*3&contextSha=0&sdk_version=2",
				(<-requests).uri)
			for key, value := range map[string]string{"pastry": "kwong", "tofu": "char-siu", "chicken": "abu"} {
				result := config.StringEvaluation(t.Context(), key, "none", nil)
				require.NoError(t, result.Error(), key)
				assert.Equal(t, value, result.Value)
			}
		})
	}
}

// A server address with a query: the path goes before it, and it comes first, unchanged, with the SDK's own parameters
// once each (the protocol's request-urls check, and its escapes: they are sent byte for byte).
func TestAServerAddressWithAQuery(t *testing.T) {
	const features = `[{"id":"1","key":"pastry","version":1,"type":"STRING","value":"kwong"}]`
	server, requests := newRecordingEdge(t, `[{"id":"ling","features":`+features+`}]`, features)
	type address struct{ given, own string }
	var addresses []address
	for _, own := range []string{"?tenant=omu%20co&z=1&a=2&Shop=a%2Fb+c&empty=", "?t=%7e%7E%41%2d%e0+x%20&flag&t=2"} {
		addresses = append(addresses, address{"/edge/" + own, own}, address{"/edge" + own, own},
			address{"/edge/" + own + "&sdk_version=1&contextSha=x&apiKey=other&xfeaturehub=y", own})
	}
	for _, test := range addresses {
		t.Run(test.given, func(t *testing.T) {
			address, own := test.given, test.own
			started(t, New(server.URL+address, "default/ling/key*1").ActiveRest(0))
			assert.Equal(t, "/edge/features"+own+"&apiKey=default%2Fling%2Fkey*1&contextSha=0&sdk_version=2", (<-requests).uri)

			started(t, New(server.URL+address, "default/ling/key*1").Streaming())
			assert.Equal(t, "/edge/features/default/ling/key*1"+own+"&contextSha=0&sdk_version=2", (<-requests).uri)

			update, err := NewFeatureUpdater(server.URL+address, "default/ling/key*1", updater.WithHeader("X-Gateway", "keep-silent"))
			require.NoError(t, err)
			result := update.Update(t.Context(), "always wonder/ling?#%é", updater.SetValue(true))
			require.Equal(t, updater.Applied, result.Outcome, result.String())
			request := <-requests
			assert.Equal(t, http.MethodPut, request.method)
			assert.Equal(t, "/edge/features/default/ling/key*1/always%20wonder%2Fling%3F%23%25%C3%A9"+own, request.uri)
			assert.Equal(t, "keep-silent", request.header.Get("X-Gateway"))
			assert.Empty(t, request.header.Get("x-featurehub"))
		})
	}
}

// An attribute given as an empty list is supplied, so a DATE or DATETIME rule doesn't use the clock for it and never
// matches; only an absent one does (rollout-strategies.yaml algorithm.attributes_match).
func TestAnEmptyListIsNotAnAbsentDate(t *testing.T) {
	for _, field := range []string{"concert", "session", "version", "country", "device", "platform", "userkey"} {
		for ruleType, value := range map[string]string{"DATE": "2020-01-01", "DATETIME": "2020-01-01T00:00:00Z"} {
			for _, conditional := range []string{"GREATER", "NOT_EQUALS", "EXCLUDES"} {
				t.Run(strings.Join([]string{field, ruleType, conditional}, " "), func(t *testing.T) {
					server, _ := newRecordingEdge(t, fmt.Sprintf(`[{"id":"ling","features":[{"id":"1","key":"pastry","version":1,"type":"STRING",
						"value":"own","strategies":[{"id":"s","value":"matched","attributes":[
						{"id":"a","fieldName":%q,"type":%q,"conditional":%q,"values":[%q]}]}]}]}]`, field, ruleType, conditional, value), "")
					config := New(server.URL, "default/ling/key*1").ActiveRest(0)
					config.Logger.SetOutput(io.Discard)
					require.NoError(t, openfeature.SetNamedProviderAndWait(t.Name(), config))
					t.Cleanup(config.Shutdown)
					client := openfeature.NewClient(t.Name())

					read := func(attributes map[string]any) string {
						value, err := client.StringValue(t.Context(), "pastry", "none", openfeature.NewTargetlessEvaluationContext(attributes))
						require.NoError(t, err)
						return value
					}
					assert.Equal(t, "matched", read(nil), "absent")
					assert.Equal(t, "own", read(map[string]any{field: []string{}}), "an empty list")
					assert.Equal(t, "own", read(map[string]any{field: []any{}}), "an empty list of any")
					assert.Equal(t, "own", read(map[string]any{field: []string(nil)}), "a nil slice, which is an empty list")
				})
			}
		}
	}
}
