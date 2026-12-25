package snapshot

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/strategies"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// colour is blue, or green for country nz (the protocol's evaluate-for-context conformance feature); tags is
// "always wonder" for a tag "lingorm":
func serverFeatures(version int64) []*models.FeatureState {
	return []*models.FeatureState{
		{ID: "id-colour", Key: "colour", Type: models.TypeString, Value: "blue", Version: version,
			Strategies: models.Strategies{{ID: "nz", Value: "green", Attributes: []*models.StrategyAttribute{
				{ID: "a1", Conditional: strategies.ConditionalEquals, FieldName: strategies.FieldNameCountry, Type: strategies.TypeString, Values: []interface{}{"nz"}},
			}}}},
		{ID: "id-tags", Key: "tags", Type: models.TypeString, Value: "keep silent", Version: 1,
			Strategies: models.Strategies{{ID: "lingorm", Value: "always wonder", Attributes: []*models.StrategyAttribute{
				{ID: "a2", Conditional: strategies.ConditionalEquals, FieldName: "tags", Type: strategies.TypeString, Values: []interface{}{"lingorm"}},
			}}}},
	}
}

// newServerProvider returns a provider holding features (as one connected to FeatureHub would), and its
// repository; nil features leaves it without any:
func newServerProvider(t *testing.T, features []*models.FeatureState) (*core.Config, *core.ClientFeatureHubRepository) {
	t.Helper()
	provider := core.NewConfig("http://localhost", "default/env/key*", nil)
	provider.Logger.SetOutput(new(bytes.Buffer))
	repository := core.NewClientFeatureHubRepository(provider.Logger)
	require.NoError(t, provider.SetRepository(repository))
	if features != nil {
		repository.ProcessFeatures(features)
	}
	return provider, repository
}

func get(t *testing.T, handler http.Handler, target string, headers map[string]string) (*httptest.ResponseRecorder, *models.FeatureSnapshot) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec, nil
	}
	snapshot, err := models.DecodeFeatureSnapshot(rec.Body.Bytes())
	require.NoError(t, err)
	return rec, snapshot
}

func byKey(snapshot *models.FeatureSnapshot, key string) *models.FeatureState {
	for _, f := range snapshot.Features {
		if f.Key == key {
			return f
		}
	}
	return nil
}

func TestHandlerEvaluatesForTheQueryContext(t *testing.T) {
	provider, _ := newServerProvider(t, serverFeatures(1))
	handler := NewHandler(provider)

	rec, nz := get(t, handler, "/features?country=nz&targetingKey=lingling", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
	context := map[string]any{"country": "nz", "targetingKey": "lingling"}
	etag, _ := provider.SnapshotETag(context, false)
	assert.Equal(t, etag, rec.Header().Get("ETag"), "the snapshot's ETag, for its form and context")
	assert.Equal(t, models.ETag(nz.SHA), rec.Header().Get("ETag"), "the sha in quotes")
	features, _ := provider.FeatureSnapshot(nil, true)
	assert.Equal(t, models.SnapshotSHA(features.Features, true, "country=nz,userkey=lingling"), nz.SHA)

	colour := byKey(nz, "colour")
	assert.Equal(t, "green", colour.Value)
	assert.Equal(t, "nz", *colour.StrategyID)
	assert.Nil(t, colour.Strategies, "an evaluated feature has no strategies")

	_, au := get(t, handler, "/features?country=au", nil)
	assert.Equal(t, "blue", byKey(au, "colour").Value)
	assert.Nil(t, byKey(au, "colour").StrategyID)

	_, empty := get(t, handler, "/features", nil)
	assert.Equal(t, "blue", byKey(empty, "colour").Value, "no query is an empty context")

	// a repeated parameter is a list
	_, tagged := get(t, handler, "/features?tags=ormkorn&tags=lingorm", nil)
	assert.Equal(t, "always wonder", byKey(tagged, "tags").Value)
}

// the protocol's server-empty-query conformance check:
func TestHandlerWithStrategiesWithoutContext(t *testing.T) {
	provider, _ := newServerProvider(t, serverFeatures(1))
	handler := NewHandler(provider, WithStrategiesWithoutContext())

	_, snapshot := get(t, handler, "/features", nil)
	colour := byKey(snapshot, "colour")
	assert.Equal(t, "blue", colour.Value)
	assert.Len(t, colour.Strategies, 1, "no query gets the features with their strategies")

	_, nz := get(t, handler, "/features?country=nz", nil)
	colour = byKey(nz, "colour")
	assert.Equal(t, "green", colour.Value, "a query is still evaluated for its context")
	assert.Equal(t, "nz", *colour.StrategyID)
	assert.Nil(t, colour.Strategies)

	_, empty := get(t, NewHandler(provider), "/features", nil)
	assert.Nil(t, byKey(empty, "colour").Strategies, "by default no query is an empty context")
}

func TestHandlerConditionalRequests(t *testing.T) {
	provider, repository := newServerProvider(t, serverFeatures(1))
	handler := NewHandler(provider)
	etag, _ := provider.SnapshotETag(map[string]any{"country": "nz"}, false)

	for _, header := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		rec, _ := get(t, handler, "/features?country=nz", map[string]string{"If-None-Match": header})
		assert.Equal(t, http.StatusNotModified, rec.Code, header)
		assert.Equal(t, etag, rec.Header().Get("ETag"))
		assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
		assert.Empty(t, rec.Body.String())
	}
	rec, _ := get(t, handler, "/features", map[string]string{"If-None-Match": `"other"`})
	assert.Equal(t, http.StatusOK, rec.Code)

	// a new version is a new SHA
	repository.ProcessFeature(serverFeatures(2)[0])
	rec, _ = get(t, handler, "/features", map[string]string{"If-None-Match": etag})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.NotEqual(t, etag, rec.Header().Get("ETag"))
}

func TestHandlerWithoutFeaturesIsUnavailable(t *testing.T) {
	provider, _ := newServerProvider(t, nil)
	rec, _ := get(t, NewHandler(provider), "/features", nil)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

// invalidSource is a source whose contexts are always invalid:
type invalidSource struct{}

func (invalidSource) FeatureSnapshot(map[string]any, bool) (*models.FeatureSnapshot, error) {
	return nil, errors.NewErrInvalidContext("chago")
}
func (invalidSource) SnapshotETag(map[string]any, bool) (string, error) {
	return "", errors.NewErrInvalidContext("chago")
}
func (invalidSource) ClientEvaluated() bool { return true }

func TestHandlerInvalidContextIsABadRequest(t *testing.T) {
	rec, _ := get(t, NewHandler(invalidSource{}), "/features", nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "chago")
}

func TestHandlerCORS(t *testing.T) {
	provider, _ := newServerProvider(t, serverFeatures(1))
	handler := NewHandler(provider, WithCORS("*"))

	req := httptest.NewRequest(http.MethodOptions, "/features", nil)
	req.Header.Set("Access-Control-Request-Headers", "if-none-match")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "if-none-match", rec.Header().Get("Access-Control-Allow-Headers"))
	assert.Contains(t, rec.Header().Get("Access-Control-Allow-Methods"), "GET")

	rec, _ = get(t, handler, "/features", nil)
	assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "ETag", rec.Header().Get("Access-Control-Expose-Headers"))

	rec, _ = get(t, NewHandler(provider), "/features", nil)
	assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"), "no CORS unless asked for")
}

func TestHandlerOnlyServesGet(t *testing.T) {
	provider, _ := newServerProvider(t, serverFeatures(1))
	rec := httptest.NewRecorder()
	NewHandler(provider).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/features", nil))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func TestHandlerRefusesServerEvaluatedFeatures(t *testing.T) {
	// a server-evaluated key: the features are FeatureHub's evaluation for the provider's own single context
	provider := core.NewConfig("http://localhost", "default/env/key", nil)
	provider.Logger.SetOutput(new(bytes.Buffer))
	repository := core.NewClientFeatureHubRepository(provider.Logger)
	require.NoError(t, provider.SetRepository(repository))
	repository.ProcessFeatures(serverFeatures(1))

	for _, handler := range []http.Handler{NewHandler(provider), NewHandler(provider, WithStrategiesWithoutContext())} {
		rec, _ := get(t, handler, "/features?country=nz", nil)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Contains(t, rec.Body.String(), "client-evaluated")
	}

	// a provider fed by another snapshot server that sends the context has evaluated features too
	sendsContext := core.NewConfig("", "", nil)
	sendsContext.Snapshot = &core.SnapshotOptions{URL: "http://my.app/features", SendContext: true}
	rec, _ := get(t, NewHandler(sendsContext), "/features", nil)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// The ETag has no clock part (feature-snapshot-protocol.yaml 2.1.0 encoding.etag): features whose values depend on
// the time (a DATETIME attribute the context doesn't supply) still have the sha in quotes as their ETag:
func TestHandlerETagHasNoClockPart(t *testing.T) {
	launch := []*models.FeatureState{{ID: "id-pastry", Key: "kwong-pastry", Type: models.TypeBoolean, Value: false, Version: 1,
		Strategies: models.Strategies{{ID: "launch", Value: true, Attributes: []*models.StrategyAttribute{
			{ID: "a1", FieldName: "launch", Type: strategies.TypeDateTime, Conditional: strategies.ConditionalGreaterEquals, Values: []interface{}{"2026-12-01T09:00:00Z"}},
		}}}}}
	provider, _ := newServerProvider(t, launch)
	handler := NewHandler(provider)

	first, snapshot := get(t, handler, "/features?country=thailand", nil)
	require.Equal(t, http.StatusOK, first.Code)
	assert.Equal(t, models.ETag(snapshot.SHA), first.Header().Get("ETag"))
	assert.NotContains(t, first.Header().Get("ETag"), "_t")

	again, _ := get(t, handler, "/features?country=thailand", map[string]string{"If-None-Match": first.Header().Get("ETag")})
	assert.Equal(t, http.StatusNotModified, again.Code)
}
