//go:build e2e

// Package todoservertests is the FeatureHub todo-server end-to-end suite (featurehub-sdk-docs
// specs/todo-server-tests.yaml), written with the Go SDK: it changes features in FeatureHub with the Go feature
// updater, watches for each change with a Go provider, and then calls a todo server (in any language) to check that
// it picked the change up.
//
// Run it against a running todo server with:
//
//	FEATUREHUB_EDGE_URL=http://localhost:8085 FEATUREHUB_CLIENT_API_KEY=<key> \
//	  go test -tags e2e ./examples/todo-server-tests/ -run TestTodoAPI
//
// APP_SERVER_URL is the todo server (http://localhost:8099 by default). FEATUREHUB_CONNECT_INTERVAL, if set, is
// the interval the todo server polls at: the harness then polls too, and waits longer. FEATUREHUB_SNAPSHOT_URL, if
// set, is the todo server's GET /features, which the harness then reads its features from. TestTodoAPI runs the
// todo-api scenarios; TestFeatureHubOnly runs the featurehub-only ones, which check the updater and FeatureHub, never
// the todo server.
package todoservertests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	client "github.com/featurehub-io/featurehub-go-sdk/v2"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/updater"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
)

const (
	uppercase = "FEATURE_TITLE_TO_UPPERCASE"
	str       = "FEATURE_STRING"
	number    = "FEATURE_NUMBER"
	jsonKey   = "FEATURE_JSON"
)

// notSet is a scenario's value for a feature with no value:
var notSet = struct{ name string }{"not set"}

// harness is the test harness: the feature updater, the provider it watches the features with, and the todo server.
type harness struct {
	t        *testing.T
	updater  *updater.FeatureUpdater
	provider *core.Config
	server   string
	interval time.Duration // the todo server's poll interval (0: it streams)
	snapshot bool          // the provider reads the todo server's GET /features
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	edge, key := os.Getenv(client.EnvEdgeURL), os.Getenv(client.EnvClientAPIKey)
	if edge == "" || key == "" {
		t.Skipf("set %s and %s to run the todo-server tests", client.EnvEdgeURL, client.EnvClientAPIKey)
	}
	h := &harness{t: t, server: strings.TrimSuffix(os.Getenv("APP_SERVER_URL"), "/")}
	if h.server == "" {
		h.server = "http://localhost:8099"
	}
	if raw := strings.TrimSpace(os.Getenv(core.EnvConnectInterval)); raw != "" {
		interval, err := core.ParseDuration(raw)
		if err != nil {
			t.Fatalf("%s: %v", core.EnvConnectInterval, err)
		}
		h.interval = interval
	}

	var err error
	if h.updater, err = client.NewFeatureUpdater(edge, key); err != nil {
		t.Fatal(err)
	}

	if snapshotURL := os.Getenv("FEATUREHUB_SNAPSHOT_URL"); snapshotURL != "" {
		h.snapshot = true
		h.provider = client.NewSnapshot(core.SnapshotOptions{URL: snapshotURL}).ActiveRest(h.snapshotInterval())
	} else {
		h.provider = client.New(edge, key)
		if h.interval > 0 {
			h.provider.ActiveRest(h.interval)
		} else {
			h.provider.Streaming()
		}
	}
	h.provider.Logger.SetLevel(logrus.WarnLevel)
	h.provider.WithWaitForData(30 * time.Second)
	if err := openfeature.SetProviderAndWait(h.provider); err != nil {
		t.Fatalf("the harness's provider did not start: %v", err)
	}
	t.Cleanup(openfeature.Shutdown)
	return h
}

// snapshotInterval is how often the harness polls the todo server's GET /features: as often as the todo server polls.
func (h *harness) snapshotInterval() time.Duration {
	if h.interval == 0 {
		return core.MinPollingInterval
	}
	return h.interval
}

// awaitTimeout is how long a change may take to reach the harness's provider:
func (h *harness) awaitTimeout() time.Duration {
	if h.interval == 0 && !h.snapshot {
		return 7 * time.Second
	}
	timeout := h.interval + 4*time.Second
	if h.snapshot {
		timeout += h.snapshotInterval()
	}
	return timeout
}

// feature reads a feature as the harness's provider holds it:
func (h *harness) feature(key string) *models.FeatureState {
	snapshot, err := h.provider.FeatureSnapshot(nil, true)
	if err != nil {
		return nil
	}
	for _, feature := range snapshot.Features {
		if feature.Key == key {
			return feature
		}
	}
	return nil
}

// sameValue reports whether a feature's value is the one a scenario set:
func sameValue(feature *models.FeatureState, want any) bool {
	if want == notSet {
		return feature.Value == nil
	}
	if feature.Value == nil {
		return false
	}
	if feature.Type == models.TypeJSON {
		var got, expected any
		gotText, _ := feature.Value.(string)
		wantText, _ := want.(string)
		return json.Unmarshal([]byte(gotText), &got) == nil && json.Unmarshal([]byte(wantText), &expected) == nil &&
			reflect.DeepEqual(got, expected)
	}
	if wantNumber, ok := toFloat(want); ok {
		gotNumber, ok := toFloat(feature.Value)
		return ok && gotNumber == wantNumber
	}
	return reflect.DeepEqual(feature.Value, want)
}

func toFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case int:
		return float64(v), true
	case float64:
		return v, true
	}
	return 0, false
}

// set changes a feature's value (unlocking it), and waits for the change to arrive (harness.updates and
// awaiting_a_change):
func (h *harness) set(key string, value any) {
	h.t.Helper()
	update := updater.SetValue(value)
	if value == notSet {
		update = updater.Clear()
	}
	if result := h.updater.Update(context.Background(), key, update); !result.Success() {
		h.t.Fatalf("setting %s to %v: %s", key, value, result)
	}
	h.await(key, func(feature *models.FeatureState) bool { return !feature.Locked && sameValue(feature, value) },
		fmt.Sprintf("%s unlocked and %v", key, value), nil)
}

// lock locks a feature, and waits for it to arrive, sending it again if it hasn't after 3 re-reads (lost_updates):
func (h *harness) lock(key string) {
	h.t.Helper()
	send := func() {
		if result := h.updater.Update(context.Background(), key, updater.Lock(true)); !result.Success() {
			h.t.Fatalf("locking %s: %s", key, result)
		}
	}
	send()
	h.await(key, func(feature *models.FeatureState) bool { return feature.Locked }, key+" locked", send)
}

// await re-reads a feature at least every 2 seconds until done says it has arrived; resend (if set) is called
// after every 3 re-reads that haven't seen it:
func (h *harness) await(key string, done func(*models.FeatureState) bool, what string, resend func()) {
	h.t.Helper()
	deadline := time.Now().Add(h.awaitTimeout())
	for reads := 1; ; reads++ {
		if feature := h.feature(key); feature != nil && done(feature) {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s did not arrive within %s", what, h.awaitTimeout())
		}
		if resend != nil && reads%3 == 0 {
			resend()
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// todos is a user's list on the todo server:
func (h *harness) todos(user string) []map[string]any {
	h.t.Helper()
	resp, err := http.Get(h.server + "/todo/" + user)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var todos []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&todos); err != nil {
		h.t.Fatalf("GET /todo/%s: %v", user, err)
	}
	return todos
}

// add makes a fresh list for user (per_scenario) with one todo:
func (h *harness) add(user, title string) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodDelete, h.server+"/todo/"+user, nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode/100 != 2 {
		h.t.Fatalf("DELETE /todo/%s: %v %v", user, resp, err)
	}
	body, _ := json.Marshal(map[string]any{"id": "1", "title": title})
	resp, err := http.Post(h.server+"/todo/"+user, "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode/100 != 2 {
		h.t.Fatalf("POST /todo/%s: %v %v", user, resp, err)
	}
	resp.Body.Close()
}

// listContains waits for one of user's todos to have exactly title (list_contains):
func (h *harness) listContains(user, title string) {
	h.t.Helper()
	var titles []string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		titles = titles[:0]
		for _, todo := range h.todos(user) {
			got, _ := todo["title"].(string)
			if got == title {
				return
			}
			titles = append(titles, got)
		}
	}
	h.t.Fatalf("the list should contain %q, but has %q", title, titles)
}

// awaitReadiness waits for the todo server's provider to be ready:
func (h *harness) awaitReadiness() {
	h.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		if resp, err := http.Get(h.server + "/health/readiness"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
	}
	h.t.Fatalf("the todo server at %s did not become ready", h.server)
}

// The todo-api scenarios: each changes a feature, then checks the todo server applies it to a title.
func TestTodoAPI(t *testing.T) {
	h := newHarness(t)
	h.awaitReadiness()

	scenarios := []struct {
		id    string
		key   string
		value any
		add   string
		want  string
	}{
		{"boolean-on", uppercase, true, "Buy eggs", "BUY EGGS"},
		{"boolean-off", uppercase, false, "Buy eggs", "Buy eggs"},
		{"string-milk", str, "milk", "buy", "buy milk"},
		{"string-bread", str, "bread", "buy", "buy bread"},
		{"string-multiple-words", str, "foo bar baz", "buy", "buy foo bar baz"},
		{"string-empty", str, "", "buy", "buy "},
		{"string-not-set", str, notSet, "buy", "buy"},
		{"number-one", number, 1, "pay", "pay 1"},
		{"number-decimal", number, 507598.258978, "pay", "pay 507598.258978"},
		{"number-zero", number, 0, "pay", "pay 0"},
		{"number-negative", number, -16746.43, "pay", "pay -16746.43"},
		{"number-not-set", number, notSet, "pay", "pay"},
		{"json-bar", jsonKey, `{"foo":"bar"}`, "find", "find bar"},
		{"json-baz", jsonKey, `{"foo":"baz"}`, "find", "find baz"},
		{"json-not-set", jsonKey, notSet, "find", "find"},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.id, func(t *testing.T) {
			h.t = t
			defer func() { h.t = t }()
			if scenario.id == "boolean-on" {
				defer h.set(uppercase, false) // after
			} else {
				h.set(uppercase, false) // background
			}
			h.set(scenario.key, scenario.value)
			user := "fh-" + scenario.id
			h.add(user, scenario.add)
			h.listContains(user, scenario.want)
		})
	}
}

// The featurehub-only scenarios: they check the feature updater, the harness's provider and FeatureHub.
func TestFeatureHubOnly(t *testing.T) {
	h := newHarness(t)

	locked := func(t *testing.T, key string, value, other any) {
		h.t = t
		h.set(uppercase, false) // background
		h.set(key, value)
		h.lock(key)
		result := h.updater.Update(context.Background(), key, updater.Update{Value: other})
		if result.Success() {
			t.Fatalf("changing locked %s succeeded: %s", key, result)
		}
		if result.Outcome != updater.NotPossible {
			t.Logf("changing locked %s: %s (412, notPossible, expected)", key, result)
		}
		if feature := h.feature(key); feature == nil || !feature.Locked || !sameValue(feature, value) {
			t.Fatalf("%s should stay locked and %v", key, value)
		}
	}
	rejects := func(t *testing.T, key string) {
		h.t = t
		h.set(uppercase, false) // background
		result := h.updater.Update(context.Background(), key, updater.SetValue("foo"))
		if result.Success() {
			t.Fatalf("setting %s to foo succeeded: %s", key, result)
		}
		if result.Outcome != updater.Invalid {
			t.Logf("setting %s to foo: %s (400, invalid, expected)", key, result)
		}
	}

	t.Run("boolean-lock", func(t *testing.T) { locked(t, uppercase, true, false) })
	t.Run("boolean-rejects-string", func(t *testing.T) { rejects(t, uppercase) })
	t.Run("number-lock", func(t *testing.T) { locked(t, number, 26, 35) })
	t.Run("number-rejects-string", func(t *testing.T) { rejects(t, number) })
	t.Run("string-lock", func(t *testing.T) { locked(t, str, "ugg-boots", "run") })
	t.Run("json-rejects-non-json", func(t *testing.T) { rejects(t, jsonKey) })
	h.t = t
	h.set(uppercase, false)
}
