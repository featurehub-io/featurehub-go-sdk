package models

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/twmb/murmur3"
)

// goldenFixture is the rollout strategies' conformance suite (featurehub-sdk-docs specs/fixtures/
// typescript_golden.json), when that repository is checked out next to this one; the test is skipped otherwise.
const goldenFixture = "../../../featurehub-sdk-docs/specs/fixtures/typescript_golden.json"

type goldenMatcher struct {
	Type        string        `json:"type"`
	Conditional string        `json:"conditional"`
	Values      []interface{} `json:"values"`
	Supplied    interface{}   `json:"supplied"`
	Result      interface{}   `json:"result"` // true, false, or "throw" (TypeScript throws; it must not match)
}

func TestGoldenFixtureMatchers(t *testing.T) {
	data, err := os.ReadFile(goldenFixture)
	if err != nil {
		t.Skipf("no golden fixture at %s", goldenFixture)
	}
	var fixture struct {
		Matchers []goldenMatcher `json:"matchers"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	silenceLogger(t)
	for _, m := range fixture.Matchers {
		const fieldName = "f"
		want := m.Result == true
		attribute := &StrategyAttribute{ID: "a", FieldName: fieldName, Type: m.Type, Conditional: m.Conditional, Values: m.Values}
		context := &Context{Custom: map[string]interface{}{}}
		if m.Supplied != nil {
			context.Custom[fieldName] = m.Supplied
		}
		matched := Strategies{{ID: "s", Attributes: []*StrategyAttribute{attribute}}}.MatchAt(context, "fv", time.Now()) != nil
		if matched == want {
			continue
		}
		t.Errorf("%s %s %v against %#v: got %v, want %v", m.Type, m.Conditional, m.Values, m.Supplied, matched, m.Result)
	}
}

// silenceLogger discards the SDK's log for the test (the matchers trace every attribute):
func silenceLogger(t *testing.T) {
	output := logger.Out
	logger.SetOutput(io.Discard)
	t.Cleanup(func() { logger.SetOutput(output) })
}

type goldenApply struct {
	Name           string                 `json:"name"`
	Strategies     Strategies             `json:"strategies"`
	FeatureValueID string                 `json:"featureValueId"`
	Context        map[string]interface{} `json:"context"`
	Matched        bool                   `json:"matched"`
	Value          interface{}            `json:"value"`
	StrategyID     *string                `json:"strategyId"`
}

// goldenContext is the fixture's context as FeatureHub's: the well-known attributes in their fields (a list
// joined by ",", and kept as a custom attribute for matching, as the OpenFeature mapping does), the rest custom.
func goldenContext(attributes map[string]interface{}) *Context {
	context := &Context{Custom: map[string]interface{}{}}
	for name, value := range attributes {
		joined := strings.Join(WireValues(value), ",")
		if _, isList := AsList(value); isList && name != "userkey" {
			context.Custom[name] = value
		}
		switch name {
		case "userkey":
			context.Userkey = joined
		case "session":
			context.Session = joined
		case "device":
			context.Device = ContextDevice(joined)
		case "platform":
			context.Platform = ContextPlatform(joined)
		case "country":
			context.Country = ContextCountry(joined)
		case "version":
			context.Version = joined
		default:
			context.Custom[name] = value
		}
	}
	return context
}

func TestGoldenFixtureStrategies(t *testing.T) {
	data, err := os.ReadFile(goldenFixture)
	if err != nil {
		t.Skipf("no golden fixture at %s", goldenFixture)
	}
	var fixture struct {
		Apply []goldenApply `json:"apply"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	silenceLogger(t)
	for i, scenario := range fixture.Apply {
		strategy := scenario.Strategies.MatchAt(goldenContext(scenario.Context), scenario.FeatureValueID, time.Now())
		if scenario.Name == "empty strategy first" {
			// a TypeScript bug the spec says not to reproduce (golden_fixture.known_typescript_bugs): the empty
			// strategy never matches, and the 100% one after it matches anyone with a percentage key
			if _, hasKey := scenario.Context["userkey"]; !hasKey {
				assert.Nil(t, strategy, "%d %s: no percentage key", i, scenario.Name)
			} else if assert.NotNil(t, strategy, "%d %s", i, scenario.Name) {
				assert.Equal(t, "all", strategy.ID)
			}
			continue
		}
		if !scenario.Matched {
			assert.Nil(t, strategy, "%d %s: %v", i, scenario.Name, scenario.Context)
			continue
		}
		if assert.NotNil(t, strategy, "%d %s: %v", i, scenario.Name, scenario.Context) {
			assert.Equal(t, *scenario.StrategyID, strategy.ID, "%d %s: %v", i, scenario.Name, scenario.Context)
			assert.Equal(t, scenario.Value, strategy.Value, "%d %s", i, scenario.Name)
		}
	}
}

func TestGoldenFixturePercentages(t *testing.T) {
	data, err := os.ReadFile(goldenFixture)
	if err != nil {
		t.Skipf("no golden fixture at %s", goldenFixture)
	}
	var fixture struct {
		Murmur []struct {
			Key  string `json:"key"`
			Hash uint32 `json:"hash"`
		} `json:"murmur"`
		Percentage []struct {
			Key   string `json:"key"`
			ID    string `json:"id"`
			Value int32  `json:"value"`
		} `json:"percentage"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, m := range fixture.Murmur {
		assert.Equal(t, m.Hash, murmur3.Sum32([]byte(m.Key)), m.Key)
	}
	silenceLogger(t)
	for _, p := range fixture.Percentage {
		// a strategy of exactly the user's percentage matches (inclusive), one of a smaller one doesn't
		at := Strategies{{ID: "at", Percentage: p.Value}}
		below := Strategies{{ID: "below", Percentage: p.Value - 1}}
		context := &Context{Userkey: p.Key}
		if p.Value > 0 {
			assert.NotNil(t, at.MatchAt(context, p.ID, time.Now()), "%s %s at %d", p.Key, p.ID, p.Value)
			assert.Nil(t, below.MatchAt(context, p.ID, time.Now()), "%s %s below %d", p.Key, p.ID, p.Value)
		}
	}
}
