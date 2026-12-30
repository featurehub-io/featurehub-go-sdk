package core

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/strategies"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/isolated"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var TestFeature1States = []*models.FeatureState{
	{
		ID:    "TestFeature1",
		Key:   "TestFeature1",
		Type:  models.TypeString,
		Value: "this is the default value",
		Strategies: []models.Strategy{
			{
				ID:    "s1",
				Name:  "country-thailand",
				Value: "this is for the thais",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a1",
						Conditional: strategies.ConditionalEquals,
						FieldName:   strategies.FieldNameCountry,
						Values:      []interface{}{"thailand"},
						Type:        strategies.TypeString,
					},
				},
			},
			{
				ID:    "s2",
				Name:  "platform-unix",
				Value: "this is for unix users",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a2",
						Conditional: strategies.ConditionalEquals,
						FieldName:   strategies.FieldNamePlatform,
						Values:      []interface{}{string(models.ContextPlatformLinux), string(models.ContextPlatformMacos)},
						Type:        strategies.TypeString,
					},
				},
			},
			{
				ID:    "s3",
				Name:  "device-notmobile",
				Value: "this is not for mobile users",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a3",
						Conditional: strategies.ConditionalNotEquals,
						FieldName:   strategies.FieldNameDevice,
						Values:      []interface{}{string(models.ContextDeviceMobile), string(models.ContextDeviceWatch)},
						Type:        strategies.TypeString,
					},
				},
			},
			{
				ID:    "s3.1",
				Name:  "userkey",
				Value: "this is for userkey ออม",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a3.1",
						Conditional: strategies.ConditionalEquals,
						FieldName:   strategies.FieldNameUserkey,
						Values:      []interface{}{"ออม"}, // ensure international characters work
						Type:        strategies.TypeString,
					},
				},
			},
			{
				ID:    "s4",
				Name:  "version-less",
				Value: "version less than 15.23.4",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a4",
						Conditional: strategies.ConditionalLess,
						FieldName:   strategies.FieldNameVersion,
						Values:      []interface{}{"15.23.4"},
						Type:        strategies.TypeSemanticVersion,
					},
				},
			},
			{
				ID:    "s5",
				Name:  "version-lessequals",
				Value: "version less than or equal to 15.23.4",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a5",
						Conditional: strategies.ConditionalLessEquals,
						FieldName:   strategies.FieldNameVersion,
						Values:      []interface{}{"15.23.4"},
						Type:        strategies.TypeSemanticVersion,
					},
				},
			},
			{
				ID:    "s6",
				Name:  "version-greater",
				Value: "version greater than 16.0.0",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a6",
						Conditional: strategies.ConditionalGreater,
						FieldName:   strategies.FieldNameVersion,
						Values:      []interface{}{"16.0.0"},
						Type:        strategies.TypeSemanticVersion,
					},
				},
			},
			{
				ID:    "s7",
				Name:  "version-greaterequals",
				Value: "version greater than or equal to 16.0.0",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a7",
						Conditional: strategies.ConditionalGreaterEquals,
						FieldName:   strategies.FieldNameVersion,
						Values:      []interface{}{"16.0.0"},
						Type:        strategies.TypeSemanticVersion,
					},
				},
			},
			{
				ID:    "s8",
				Name:  "custom-bool",
				Value: "you have the custom bool",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a8",
						Conditional: strategies.ConditionalEquals,
						FieldName:   "custom-bool",
						Values:      []interface{}{true},
						Type:        strategies.TypeBoolean,
					},
				},
			},
			{
				ID:    "s9",
				Name:  "custom-string",
				Value: "you have the custom string",
				Attributes: []*models.StrategyAttribute{
					{
						ID:          "a9",
						Conditional: strategies.ConditionalEquals,
						FieldName:   "custom-string",
						Values:      []interface{}{"this is it"},
						Type:        strategies.TypeString,
					},
				},
			},
		},
	},
	{
		ID:    "p'Korn",
		Key:   "TestFeature2",
		Type:  models.TypeString,
		Value: "this is the default value",
		Strategies: []models.Strategy{
			{
				ID:         "33",
				Name:       "33Percent",
				Percentage: 330000,
				Value:      "this is for the 33 percent",
			},
			{
				ID:         "66",
				Name:       "66Percent",
				Percentage: 660000,
				Value:      "this is for the 66 percent",
			},
		},
	},

	{
		ID:    "TestFeature3",
		Key:   "TestBoolean",
		Type:  models.TypeBoolean,
		Value: true,
	},
	{
		ID:    "TestFeature4",
		Key:   "TestJSON",
		Type:  models.TypeJSON,
		Value: `{"test": "something"}`,
	},
	{
		ID:    "TestFeature5",
		Key:   "TestNumber",
		Type:  models.TypeNumber,
		Value: float64(54321),
	},
	{
		ID:    "TestFeature6",
		Key:   "TestString",
		Type:  models.TypeString,
		Value: "this is another string",
	},
}

// newTestProvider returns a client-evaluated provider whose repository has the features given (so it is ready,
// unless features is nil), with no edge client:
func newTestProvider(t *testing.T, features []*models.FeatureState) (*Config, *ClientFeatureHubRepository) {
	t.Helper()
	config := NewConfig("http://localhost", "default/env/key*", nil)
	config.Logger.SetOutput(new(bytes.Buffer))
	repository := config.repo()
	if features != nil {
		repository.ProcessFeatures(features)
	}
	return config, repository
}

// evalContext is the flattened evaluation context OpenFeature passes the provider:
func evalContext(targetingKey string, attributes map[string]any) openfeature.FlattenedContext {
	flat := openfeature.FlattenedContext{}
	for k, v := range attributes {
		flat[k] = v
	}
	if targetingKey != "" {
		flat[openfeature.TargetingKey] = targetingKey
	}
	return flat
}

// errorCode is the error code of a resolution, or "" if it has none:
func errorCode(detail openfeature.ProviderResolutionDetail) openfeature.ErrorCode {
	return detail.ResolutionDetail().ErrorCode
}

func TestStrategiesAreEvaluatedForTheEvaluationContext(t *testing.T) {
	provider, _ := newTestProvider(t, TestFeature1States)
	ctx := context.Background()

	for _, tc := range []struct {
		name         string
		targetingKey string
		attributes   map[string]any
		value        string
		variant      string
		reason       openfeature.Reason
	}{
		{"country", "", map[string]any{"country": "thailand"}, "this is for the thais", "s1", openfeature.TargetingMatchReason},
		{"platform", "", map[string]any{"platform": "macos"}, "this is for unix users", "s2", openfeature.TargetingMatchReason},
		{"device", "", map[string]any{"device": "server"}, "this is not for mobile users", "s3", openfeature.TargetingMatchReason},
		{"targeting key is the user key", "ออม", map[string]any{"device": "mobile"}, "this is for userkey ออม", "s3.1", openfeature.TargetingMatchReason},
		{"userkey attribute", "", map[string]any{"userkey": "ออม", "device": "mobile"}, "this is for userkey ออม", "s3.1", openfeature.TargetingMatchReason},
		{"version less", "", map[string]any{"version": "5.6.7", "device": "mobile"}, "version less than 15.23.4", "s4", openfeature.TargetingMatchReason},
		{"version less or equal", "", map[string]any{"version": "15.23.4", "device": "mobile"}, "version less than or equal to 15.23.4", "s5", openfeature.TargetingMatchReason},
		{"version greater", "", map[string]any{"version": "16.0.1", "device": "mobile"}, "version greater than 16.0.0", "s6", openfeature.TargetingMatchReason},
		{"version greater or equal", "", map[string]any{"version": "16.0.0", "device": "mobile"}, "version greater than or equal to 16.0.0", "s7", openfeature.TargetingMatchReason},
		{"custom bool", "", map[string]any{"custom-bool": true, "device": "mobile"}, "you have the custom bool", "s8", openfeature.TargetingMatchReason},
		{"custom string", "", map[string]any{"custom-string": "this is it", "device": "mobile"}, "you have the custom string", "s9", openfeature.TargetingMatchReason},
		{"no strategy matches", "kwong", map[string]any{"device": "mobile"}, "this is the default value", "", openfeature.StaticReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := provider.StringEvaluation(ctx, "TestFeature1", "caller default", evalContext(tc.targetingKey, tc.attributes))
			require.NoError(t, result.Error())
			assert.Equal(t, tc.value, result.Value)
			assert.Equal(t, tc.variant, result.Variant)
			assert.Equal(t, tc.reason, result.Reason)
		})
	}
}

func TestPercentageStrategiesAreSplits(t *testing.T) {
	provider, _ := newTestProvider(t, TestFeature1States)
	ctx := context.Background()

	// the percentages are pre-calculated hashes
	result := provider.StringEvaluation(ctx, "TestFeature2", "", evalContext("อ้วม", nil))
	assert.Equal(t, "this is for the 33 percent", result.Value)
	assert.Equal(t, "33", result.Variant, "the variant is the strategy id")
	assert.Equal(t, openfeature.SplitReason, result.Reason)

	result = provider.StringEvaluation(ctx, "TestFeature2", "", evalContext("1111111111", map[string]any{"session": "ศิริลักษณ์"}))
	assert.Equal(t, "this is for the 66 percent", result.Value)
	assert.Equal(t, "66", result.Variant)
}

func TestFeaturesWithoutStrategiesAreStatic(t *testing.T) {
	provider, _ := newTestProvider(t, TestFeature1States)
	ctx := context.Background()
	user := evalContext("lingling kwong", nil)

	boolean := provider.BooleanEvaluation(ctx, "TestBoolean", false, user)
	assert.True(t, boolean.Value)
	assert.Equal(t, openfeature.StaticReason, boolean.Reason)

	number := provider.FloatEvaluation(ctx, "TestNumber", 0, user)
	assert.Equal(t, float64(54321), number.Value)
	assert.Equal(t, openfeature.StaticReason, number.Reason)

	whole := provider.IntEvaluation(ctx, "TestNumber", 0, user)
	assert.Equal(t, int64(54321), whole.Value)

	str := provider.StringEvaluation(ctx, "TestString", "", user)
	assert.Equal(t, "this is another string", str.Value)

	raw := provider.StringEvaluation(ctx, "TestJSON", "", user)
	assert.Equal(t, openfeature.TypeMismatchCode, errorCode(raw.ProviderResolutionDetail), "a JSON feature is not a string")

	object := provider.ObjectEvaluation(ctx, "TestJSON", nil, user)
	assert.Equal(t, map[string]any{"test": "something"}, object.Value)
	assert.Equal(t, openfeature.StaticReason, object.Reason)
}

func TestUnknownFeatureIsFlagNotFound(t *testing.T) {
	provider, _ := newTestProvider(t, TestFeature1States)

	result := provider.BooleanEvaluation(context.Background(), "ormkorn", true, nil)

	assert.True(t, result.Value, "the default is returned")
	assert.Equal(t, openfeature.FlagNotFoundCode, errorCode(result.ProviderResolutionDetail))
	assert.Equal(t, openfeature.ErrorReason, result.Reason)
}

func TestWrongFeatureTypeIsTypeMismatch(t *testing.T) {
	provider, _ := newTestProvider(t, TestFeature1States)
	ctx := context.Background()

	boolean := provider.BooleanEvaluation(ctx, "TestString", true, nil)
	assert.True(t, boolean.Value)
	assert.Equal(t, openfeature.TypeMismatchCode, errorCode(boolean.ProviderResolutionDetail))

	number := provider.FloatEvaluation(ctx, "TestBoolean", 7, nil)
	assert.Equal(t, float64(7), number.Value)
	assert.Equal(t, openfeature.TypeMismatchCode, errorCode(number.ProviderResolutionDetail))

	object := provider.ObjectEvaluation(ctx, "TestString", "default", nil)
	assert.Equal(t, "default", object.Value)
	assert.Equal(t, openfeature.TypeMismatchCode, errorCode(object.ProviderResolutionDetail))
}

func TestFractionalNumberIsNotAnInt(t *testing.T) {
	provider, _ := newTestProvider(t, []*models.FeatureState{
		{ID: "id-chago", Key: "chago", Type: models.TypeNumber, Value: 1.5, Version: 1},
	})

	result := provider.IntEvaluation(context.Background(), "chago", 3, nil)

	assert.Equal(t, int64(3), result.Value)
	assert.Equal(t, openfeature.TypeMismatchCode, errorCode(result.ProviderResolutionDetail))
	assert.Equal(t, 1.5, provider.FloatEvaluation(context.Background(), "chago", 3, nil).Value)
}

func TestInvalidJSONIsAParseError(t *testing.T) {
	provider, _ := newTestProvider(t, []*models.FeatureState{
		{ID: "id-omu", Key: "omu-co", Type: models.TypeJSON, Value: `{"keep": "silent"`, Version: 1, Properties: map[string]string{"shop": "omu&co"}},
	})

	result := provider.ObjectEvaluation(context.Background(), "omu-co", "default", nil)

	assert.Equal(t, "default", result.Value)
	assert.Equal(t, openfeature.ParseErrorCode, errorCode(result.ProviderResolutionDetail))
	assert.Equal(t, openfeature.FlagMetadata{"shop": "omu&co", "featureVersion": int64(1), "featureType": "JSON"}, result.FlagMetadata)
}

func TestFeatureWithNoValueIsDisabled(t *testing.T) {
	provider, _ := newTestProvider(t, []*models.FeatureState{
		{ID: "id-keep-silent", Key: "keep-silent", Type: models.TypeString, Version: 1},
	})

	result := provider.StringEvaluation(context.Background(), "keep-silent", "always wonder", nil)

	require.NoError(t, result.Error())
	assert.Equal(t, "always wonder", result.Value)
	assert.Equal(t, openfeature.DisabledReason, result.Reason)
}

func TestPropertiesAreFlagMetadata(t *testing.T) {
	provider, _ := newTestProvider(t, []*models.FeatureState{
		{ID: "id-pastry", Key: "kwong-pastry", Type: models.TypeBoolean, Value: true, Version: 1, Properties: map[string]string{"owner": "หลิงหลิง ศิริลักษณ์ คอง"}},
		{ID: "id-plain", Key: "plain", Type: models.TypeBoolean, Value: true, Version: 1},
	})

	assert.Equal(t, openfeature.FlagMetadata{"owner": "หลิงหลิง ศิริลักษณ์ คอง", "featureVersion": int64(1), "featureType": "BOOLEAN"},
		provider.BooleanEvaluation(context.Background(), "kwong-pastry", false, nil).FlagMetadata)
	assert.Equal(t, openfeature.FlagMetadata{"featureVersion": int64(1), "featureType": "BOOLEAN"},
		provider.BooleanEvaluation(context.Background(), "plain", false, nil).FlagMetadata)
	assert.Nil(t, provider.BooleanEvaluation(context.Background(), "ormkorn", false, nil).FlagMetadata, "an unknown flag has none")
}

func TestNotReadyBeforeTheFirstFeatures(t *testing.T) {
	provider, _ := newTestProvider(t, nil)

	result := provider.BooleanEvaluation(context.Background(), "kwong-pastry", true, nil)

	assert.True(t, result.Value)
	assert.Equal(t, openfeature.ProviderNotReadyCode, errorCode(result.ProviderResolutionDetail))
}

func TestShutDownProviderIsFatal(t *testing.T) {
	provider, _ := newTestProvider(t, TestFeature1States)
	provider.Shutdown()

	result := provider.BooleanEvaluation(context.Background(), "TestBoolean", false, nil)

	assert.False(t, result.Value)
	assert.Equal(t, openfeature.ProviderFatalCode, errorCode(result.ProviderResolutionDetail))
}

func TestServerEvaluatedFeaturesUseTheServersStrategy(t *testing.T) {
	provider := NewConfig("http://localhost", "default/env/key", nil)
	provider.Logger.SetOutput(new(bytes.Buffer))
	provider.repo().ProcessFeatures([]*models.FeatureState{
		{ID: "id-flag", Key: "flag", Type: models.TypeBoolean, Value: true, Version: 1, StrategyID: new("nz")},
		{ID: "id-plain", Key: "plain", Type: models.TypeBoolean, Value: true, Version: 1},
		{ID: "id-empty", Key: "keep-silent", Type: models.TypeString, Version: 1, StrategyID: new("au")},
	})
	ctx := context.Background()

	result := provider.BooleanEvaluation(ctx, "flag", false, nil)
	assert.True(t, result.Value)
	assert.Equal(t, openfeature.TargetingMatchReason, result.Reason, "the server applied strategy v")
	assert.Equal(t, "nz", result.Variant)

	assert.Equal(t, openfeature.StaticReason, provider.BooleanEvaluation(ctx, "plain", false, nil).Reason)

	disabled := provider.StringEvaluation(ctx, "keep-silent", "chago", nil)
	assert.Equal(t, "chago", disabled.Value)
	assert.Equal(t, openfeature.DisabledReason, disabled.Reason)
	assert.Equal(t, "au", disabled.Variant, "a strategy with no value is DISABLED, with the strategy as the variant")
}

func TestObjectEvaluationNeedsAJSONObject(t *testing.T) {
	provider, _ := newTestProvider(t, []*models.FeatureState{
		{ID: "id-list", Key: "list", Type: models.TypeJSON, Value: `["a"]`, Version: 1},
	})

	result := provider.ObjectEvaluation(context.Background(), "list", "default", nil)

	assert.Equal(t, "default", result.Value)
	assert.Equal(t, openfeature.TypeMismatchCode, errorCode(result.ProviderResolutionDetail))
}

func TestInterceptorOverridesAreStatic(t *testing.T) {
	provider, _ := newTestProvider(t, TestFeature1States)
	provider.AddValueInterceptor(interfaces.NewInterceptor(func(_ context.Context, key string, _ interfaces.FeatureRepository, _ *models.FeatureState) (interface{}, bool) {
		switch key {
		case "TestFeature1":
			return "overridden", true
		case "always-wonder":
			return float64(42), true
		case "TestBoolean":
			return "not a boolean", true
		}
		return nil, false
	}))
	ctx := context.Background()

	result := provider.StringEvaluation(ctx, "TestFeature1", "", evalContext("", map[string]any{"country": "thailand"}))
	assert.Equal(t, "overridden", result.Value, "an interceptor wins over the strategies")
	assert.Equal(t, openfeature.StaticReason, result.Reason)

	unknown := provider.IntEvaluation(ctx, "always-wonder", 7, nil)
	assert.Equal(t, int64(7), unknown.Value)
	assert.Equal(t, openfeature.FlagNotFoundCode, errorCode(unknown.ProviderResolutionDetail), "an interceptor never creates a flag")

	mismatch := provider.BooleanEvaluation(ctx, "TestBoolean", false, nil)
	assert.Equal(t, openfeature.TypeMismatchCode, errorCode(mismatch.ProviderResolutionDetail))
}

func TestNothingResolvesBeforeTheFirstFeatures(t *testing.T) {
	provider, _ := newTestProvider(t, nil)
	provider.AddValueInterceptor(interceptorThatMatches(true))

	result := provider.BooleanEvaluation(context.Background(), "kwong-pastry", false, nil)

	assert.False(t, result.Value)
	assert.Equal(t, openfeature.ProviderNotReadyCode, errorCode(result.ProviderResolutionDetail), "not even an interceptor's value")
}

func TestRejectedBeforeTheFirstFeaturesIsFatal(t *testing.T) {
	provider, _ := newTestProvider(t, nil)
	provider.ReportStopped(errors.NewStopReason(errors.ErrKeyRejected, "status 401"), "rejected", nil)

	result := provider.BooleanEvaluation(context.Background(), "kwong-pastry", true, nil)

	assert.True(t, result.Value)
	assert.Equal(t, openfeature.ProviderFatalCode, errorCode(result.ProviderResolutionDetail))
}

// stringFeature is a STRING feature for the resolution test vectors:
func stringFeature(value any, strategyID string) *models.FeatureState {
	feature := &models.FeatureState{ID: "id-flag", Key: "flag", Type: models.TypeString, Value: value, Version: 4}
	if strategyID != "" {
		feature.StrategyID = new(strategyID)
	}
	return feature
}

// the test vectors of the openfeature-resolution specification:
func TestResolutionSpecificationVectors(t *testing.T) {
	ctx := context.Background()
	intercepting := func(value any) interfaces.FeatureValueInterceptor {
		return interfaces.NewInterceptor(func(context.Context, string, interfaces.FeatureRepository, *models.FeatureState) (interface{}, bool) {
			return value, true
		})
	}

	t.Run("an interceptor matching a key the repository does not have", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{})
		provider.AddValueInterceptor(intercepting("kwong pastry"))
		result := provider.StringEvaluation(ctx, "flag", "always wonder", nil)
		assert.Equal(t, "always wonder", result.Value)
		assert.Equal(t, openfeature.ErrorReason, result.Reason)
		assert.Equal(t, openfeature.FlagNotFoundCode, errorCode(result.ProviderResolutionDetail))
		assert.Nil(t, result.FlagMetadata)
	})
	t.Run("no value", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{stringFeature(nil, "")})
		result := provider.StringEvaluation(ctx, "flag", "always wonder", nil)
		assert.Equal(t, "always wonder", result.Value)
		assert.Equal(t, openfeature.DisabledReason, result.Reason)
		assert.Empty(t, result.Variant)
	})
	t.Run("no value from a strategy", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{stringFeature(nil, "ormkorn")})
		result := provider.StringEvaluation(ctx, "flag", "always wonder", nil)
		assert.Equal(t, openfeature.DisabledReason, result.Reason)
		assert.Equal(t, "ormkorn", result.Variant)
	})
	t.Run("wrong type", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{stringFeature("x", "")})
		result := provider.BooleanEvaluation(ctx, "flag", false, nil)
		assert.False(t, result.Value)
		assert.Equal(t, openfeature.TypeMismatchCode, errorCode(result.ProviderResolutionDetail))
		assert.Equal(t, openfeature.FlagMetadata{"featureVersion": int64(4), "featureType": "STRING"}, result.FlagMetadata)
	})
	t.Run("an intercepted boolean string", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{{ID: "id-flag", Key: "flag", Type: models.TypeBoolean, Value: false, Version: 1}})
		provider.AddValueInterceptor(intercepting("true"))
		result := provider.BooleanEvaluation(ctx, "flag", false, nil)
		assert.True(t, result.Value)
		assert.Equal(t, openfeature.StaticReason, result.Reason)
	})
	t.Run("an intercepted number string", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{{ID: "id-flag", Key: "flag", Type: models.TypeNumber, Value: float64(1), Version: 1}})
		provider.AddValueInterceptor(intercepting("7"))
		result := provider.IntEvaluation(ctx, "flag", 0, nil)
		assert.Equal(t, int64(7), result.Value)
		assert.Equal(t, openfeature.StaticReason, result.Reason)
	})
	t.Run("a fraction is not an integer", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{{ID: "id-flag", Key: "flag", Type: models.TypeNumber, Value: 1.5, Version: 1}})
		result := provider.IntEvaluation(ctx, "flag", 0, nil)
		assert.Equal(t, int64(0), result.Value)
		assert.Equal(t, openfeature.TypeMismatchCode, errorCode(result.ProviderResolutionDetail))
	})
	t.Run("invalid JSON", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{{ID: "id-flag", Key: "flag", Type: models.TypeJSON, Value: "{not json", Version: 1}})
		result := provider.ObjectEvaluation(ctx, "flag", map[string]any{}, nil)
		assert.Equal(t, openfeature.ErrorReason, result.Reason)
		assert.Equal(t, openfeature.ParseErrorCode, errorCode(result.ProviderResolutionDetail))
	})
	t.Run("v from the server", func(t *testing.T) {
		provider, _ := newTestProvider(t, []*models.FeatureState{stringFeature("durian", "omu-co")})
		result := provider.StringEvaluation(ctx, "flag", "", nil)
		assert.Equal(t, "durian", result.Value)
		assert.Equal(t, openfeature.TargetingMatchReason, result.Reason)
		assert.Equal(t, "omu-co", result.Variant)
	})
	t.Run("local strategies", func(t *testing.T) {
		feature := stringFeature("plain", "")
		feature.Strategies = models.Strategies{
			{ID: "chago", Value: "mango", Attributes: []*models.StrategyAttribute{
				{Conditional: strategies.ConditionalNotEquals, FieldName: strategies.FieldNameCountry, Values: []interface{}{"thailand"}, Type: strategies.TypeString},
			}},
			{ID: "omu-co", Value: "durian", Percentage: 1000000},
		}
		provider, _ := newTestProvider(t, []*models.FeatureState{feature})

		split := provider.StringEvaluation(ctx, "flag", "", evalContext("", map[string]any{"userkey": "lingling", "country": "thailand"}))
		assert.Equal(t, "durian", split.Value)
		assert.Equal(t, openfeature.SplitReason, split.Reason)
		assert.Equal(t, "omu-co", split.Variant)

		targeted := provider.StringEvaluation(ctx, "flag", "", evalContext("", map[string]any{"userkey": "orm", "country": "new_zealand"}))
		assert.Equal(t, "mango", targeted.Value)
		assert.Equal(t, openfeature.TargetingMatchReason, targeted.Reason)
		assert.Equal(t, "chago", targeted.Variant)
	})
}

// the flag metadata test vectors of the openfeature-resolution specification:
func TestFlagMetadataSpecificationVectors(t *testing.T) {
	for _, tc := range []struct {
		properties map[string]string
		expect     openfeature.FlagMetadata
	}{
		{nil, openfeature.FlagMetadata{"featureVersion": int64(4), "featureType": "STRING"}},
		{map[string]string{"shop": "omu&co", "owner": "kwong"}, openfeature.FlagMetadata{"shop": "omu&co", "owner": "kwong", "featureVersion": int64(4), "featureType": "STRING"}},
		{map[string]string{"featureVersion": "99", "shop": "omu&co"}, openfeature.FlagMetadata{"shop": "omu&co", "featureVersion": int64(4), "featureType": "STRING"}},
	} {
		feature := stringFeature("x", "")
		feature.Properties = tc.properties
		provider, _ := newTestProvider(t, []*models.FeatureState{feature})
		assert.Equal(t, tc.expect, provider.StringEvaluation(context.Background(), "flag", "", nil).FlagMetadata)
	}
}

// mapContext maps an evaluation context, failing the test if it is invalid:
func mapContext(t *testing.T, targetingKey string, attributes map[string]any) *models.Context {
	t.Helper()
	fhContext, err := mapEvaluationContext(targetingKey, attributes)
	require.NoError(t, err)
	return fhContext
}

func TestMapEvaluationContextMapsTheFeatureHubFields(t *testing.T) {
	fhContext := mapContext(t, "orm", map[string]any{
		openfeature.TargetingKey: "ignored, as the targeting key is given",
		"Session":                "session-1",
		"DEVICE":                 "mobile",
		"platform":               "ios",
		"Country":                "thailand",
		"version":                "1.2.3",
		"Email":                  "orm@omu.co", // not a well-known key
		"Name":                   "กรณ์นภัส เศรษฐรัตนพงศ์",
		"age":                    int64(28),
		"tags":                   []string{"always", "wonder"},
		"skipped":                nil,
	})

	assert.Equal(t, &models.Context{
		Userkey:  "orm",
		Session:  "session-1",
		Device:   models.ContextDeviceMobile,
		Platform: models.ContextPlatformIos,
		Country:  models.ContextCountryThailand,
		Version:  "1.2.3",
		Custom: map[string]interface{}{
			"Email": "orm@omu.co",             // its case is kept
			"Name":  "กรณ์นภัส เศรษฐรัตนพงศ์", // any other key keeps its case
			"age":   int64(28),
			"tags":  []string{"always", "wonder"},
		},
	}, fhContext, "null values are skipped")
}

func TestMapEvaluationContextUserKey(t *testing.T) {
	assert.Equal(t, "kornaphat", mapContext(t, "", map[string]any{"TargetingKey": "kornaphat", "userkey": "sirilak"}).Userkey,
		"a targetingKey attribute (any case) wins over a userkey attribute")
	assert.Equal(t, "sirilak", mapContext(t, "", map[string]any{"UserKey": "sirilak"}).Userkey)
	assert.Equal(t, "42", mapContext(t, "", map[string]any{"userkey": float64(42)}).Userkey, "the user key is its wire value")
}

// fhubWhenActive was withdrawn (featurehub-protocol.yaml 1.3.0): a context key of that name passes through
// unchanged, case preserved, like any other key:
func TestMapEvaluationContextKeepsFhubWhenActive(t *testing.T) {
	fhContext := mapContext(t, "orm", map[string]any{"fhubWhenActive": "2026-12-01T09:00:00Z"})
	assert.Equal(t, map[string]interface{}{"fhubWhenActive": "2026-12-01T09:00:00Z"}, fhContext.Custom)
	assert.Equal(t, "fhubWhenActive=2026-12-01T09%3A00%3A00Z,userkey=orm", fhContext.GenerateHeader())
}

// A list for a well-known attribute is joined by "," in its field (as it is sent), and kept as a custom attribute
// of the lowercase name so a strategy matches its elements one by one (rollout-strategies.yaml
// algorithm.attributes_match):
func TestMapEvaluationContextKeepsWellKnownListsForMatching(t *testing.T) {
	fhContext := mapContext(t, "ling", map[string]any{"Country": []string{"nz", "thailand"}, "userkey": []string{"orm"}})

	assert.Equal(t, models.ContextCountry("nz,thailand"), fhContext.Country)
	assert.Equal(t, map[string]interface{}{"country": []string{"nz", "thailand"}}, fhContext.Custom, "not the user key")
	assert.Equal(t, "country=nz%2Cthailand,userkey=ling", fhContext.GenerateHeader(), "sent as the field is")

	inThailand := models.Strategies{{ID: "th", Attributes: []*models.StrategyAttribute{
		{ID: "a", FieldName: "country", Type: "STRING", Conditional: "EQUALS", Values: []interface{}{"thailand"}},
	}}}
	assert.NotNil(t, inThailand.Match(fhContext, "fv"))
}

func TestMapEvaluationContextRejectsObjects(t *testing.T) {
	for name, value := range map[string]any{
		"a map":                 map[string]any{"shop": "omu&co"},
		"a list with an object": []any{"ling", map[string]any{"orm": true}},
		"a struct":              struct{ Name string }{"ling"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := mapEvaluationContext("", map[string]any{"keep-silent": value})
			var invalid *errors.ErrInvalidContext
			require.ErrorAs(t, err, &invalid)
			assert.Equal(t, "keep-silent", invalid.Key)
		})
	}
	_, err := mapEvaluationContext("", map[string]any{"when": time.Now(), "list": []any{1, true, "x"}})
	assert.NoError(t, err, "times and lists of primitives are allowed")
}

func TestInvalidContextIsAnInvalidContextError(t *testing.T) {
	provider, _ := newTestProvider(t, TestFeature1States)

	result := provider.StringEvaluation(context.Background(), "TestFeature1", "default", evalContext("", map[string]any{"chago": map[string]any{"a": 1}}))

	assert.Equal(t, "default", result.Value)
	assert.Equal(t, openfeature.InvalidContextCode, errorCode(result.ProviderResolutionDetail))
}

func TestProviderWithTheOpenFeatureAPI(t *testing.T) {
	features := []*models.FeatureState{
		{ID: "id-pastry", Key: "kwong-pastry", Type: models.TypeBoolean, Value: false, Version: 1, Strategies: []models.Strategy{{
			ID: "s1", Name: "lingling", Value: true,
			Attributes: []*models.StrategyAttribute{{ID: "a1", Conditional: strategies.ConditionalEquals, FieldName: strategies.FieldNameUserkey, Values: []interface{}{"lingling"}, Type: strategies.TypeString}},
		}}},
	}
	edge := &mockEdgeClient{}
	provider := NewConfig("http://localhost", "default/env/key*", nil)
	provider.Logger.SetOutput(new(bytes.Buffer))
	provider.EdgeProvider = func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		edge.onConnect = func() { repository.ProcessFeatures(features) }
		return edge, nil
	}

	api := isolated.NewAPI()
	var changed atomic.Pointer[[]string]
	onChange := func(details openfeature.EventDetails) { changed.Store(&details.FlagChanges) }
	api.AddHandler(openfeature.ProviderConfigChange, &onChange)
	require.NoError(t, api.SetProviderAndWait(context.Background(), provider))
	t.Cleanup(func() { api.Shutdown(context.Background()) }) //nolint:errcheck

	client := api.NewClient()
	ctx := context.Background()
	assert.Equal(t, openfeature.ReadyState, client.State())

	value, err := client.BooleanValue(ctx, "kwong-pastry", false, openfeature.NewEvaluationContext("lingling", nil))
	require.NoError(t, err)
	assert.True(t, value)

	// the transaction context is used for evaluation too
	ctx = openfeature.WithTransactionContext(ctx, openfeature.NewEvaluationContext("orm", nil))
	details, err := client.BooleanValueDetails(ctx, "kwong-pastry", true, openfeature.EvaluationContext{})
	require.NoError(t, err)
	assert.False(t, details.Value)
	assert.Equal(t, openfeature.StaticReason, details.Reason, "no strategy matched")

	// an update is a configuration change event with the feature's key
	provider.repo().ProcessFeature(&models.FeatureState{ID: "id-pastry", Key: "kwong-pastry", Type: models.TypeBoolean, Value: true, Version: 2})
	require.Eventually(t, func() bool { c := changed.Load(); return c != nil && len(*c) == 1 }, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"kwong-pastry"}, *changed.Load())

	_, err = client.BooleanValue(ctx, "ormkorn", false, openfeature.EvaluationContext{})
	assert.Error(t, err, "an unknown feature is an error")
}
