package models

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/strategies"
	"github.com/twmb/murmur3"
)

var (
	maxMurmur32Hash = math.Pow(2, 32)
)

// Strategies so we can attach methods:
type Strategies []Strategy

type Applied struct {
	Matched bool
	Value   interface{}
}

// Strategy defines model for Strategy.
type Strategy struct {
	Attributes           []*StrategyAttribute `json:"attributes"`
	ID                   string               `json:"id"`
	Name                 string               `json:"name"`
	Percentage           int32                `json:"percentage"` // percentage is at most 1 million
	PercentageAttributes *[]string            `json:"percentageAttributes"`
	Value                interface{}          `json:"value,omitempty"` // this value is used if it is a simple attribute or percentage. If it is more complex then the pairs are passed
}

// StrategyAttribute defines a more complex strategy than simple percentages:
type StrategyAttribute struct {
	ID          string        `json:"id"`
	Conditional string        `json:"conditional"`
	FieldName   string        `json:"fieldName"`
	Values      []interface{} `json:"values"`
	Type        string        `json:"type"`
}

// percentageKey is the key a strategy places the context by (rollout-strategies.yaml
// algorithm.percentage_key_for): the context's default key (session, else userkey) when the strategy names no
// percentage attributes, otherwise each named attribute's part (see Context.ForPercentage) joined by "$". It is
// only asked for when there is a default key or the strategy names attributes.
func (ss Strategies) percentageKey(cc *Context, percentageAttributes *[]string) string {
	if percentageAttributes == nil || len(*percentageAttributes) == 0 {
		key, _ := cc.UniqueKey()
		return key
	}
	parts := make([]string, len(*percentageAttributes))
	for i, name := range *percentageAttributes {
		parts[i] = cc.ForPercentage(name)
	}
	return strings.Join(parts, "$")
}

// Calculate contains the logic to check each strategy and decide which one applies (if any), at the current time:
func (ss Strategies) Calculate(clientContext *Context, featureId string) (interface{}, bool) {
	if strategy := ss.Match(clientContext, featureId); strategy != nil {
		return strategy.Value, true
	}
	return nil, false
}

// Match returns the first strategy that matches the context (whose Value is the feature's value for it) at the
// current time, or nil if none does:
func (ss Strategies) Match(clientContext *Context, featureId string) *Strategy {
	return ss.MatchAt(clientContext, featureId, time.Now())
}

// MatchAt is Match with now as the current time: the time a DATE or DATETIME attribute uses when the context doesn't
// supply it.
func (ss Strategies) MatchAt(clientContext *Context, featureId string, now time.Time) *Strategy {
	if clientContext == nil || len(ss) == 0 {
		return nil
	}

	var percentage *int32 = nil
	var percentageKey = ""
	basePercentage := map[string]int32{}
	_, hasDefaultPercentageKey := clientContext.UniqueKey()

	// Go through the available strategies (what is logged never names a strategy, or the context's attributes: the
	// protocol's request_url.in_logs)
	// remember each strategy can have a different set of percentage attributes, but the total percentage accumulated
	// must be kept as we walk through.
	for i := range ss {
		strategy := &ss[i]
		hasNoAttributes := strategy.Attributes == nil || len(strategy.Attributes) == 0

		if strategy.Percentage != 0 {
			hasPercentageKeys := strategy.PercentageAttributes != nil && len(*strategy.PercentageAttributes) > 0

			if hasDefaultPercentageKey || hasPercentageKeys {
				newPercentageKey := ss.percentageKey(clientContext, strategy.PercentageAttributes) + featureId

				if _, ok := basePercentage[newPercentageKey]; !ok {
					basePercentage[newPercentageKey] = 0
				}

				basePercentageVal := basePercentage[newPercentageKey]

				if percentage == nil || newPercentageKey != percentageKey {
					percentageKey = newPercentageKey
					percentage = new(int32(float64(murmur3.Sum32([]byte(newPercentageKey))) / maxMurmur32Hash * 1000000))

				}

				var useBasePercentage = int32(0)

				if hasNoAttributes {
					useBasePercentage = basePercentageVal
				}

				if *percentage <= (useBasePercentage + strategy.Percentage) {
					// if we have no attributes, simply being a percentage matched so we return the strategy value
					if hasNoAttributes {
						logger.Trace("Matched a strategy by its percentage")
						return strategy
					}

					// there are attributes, so they have to match as well
					if strategy.proceedWithAttributes(clientContext, now) {
						logger.Trace("Matched a strategy by its percentage and attributes")
						return strategy
					}
				}

				// if we had attributes, and they matched then we would have returned, but as they don't and the whole
				// criteria didn't match, it didn't increase the percentage value. So we only increase the unconditional
				// percentage value when there are no attributes
				if hasNoAttributes {
					basePercentage[percentageKey] += strategy.Percentage
				}
			}
		}

		// a strategy with a percentage only matches its attributes inside the percentage check above,
		// so only attribute-only strategies can match here
		if strategy.Percentage == 0 && !hasNoAttributes {
			if strategy.proceedWithAttributes(clientContext, now) {
				logger.Trace("Matched a strategy by its attributes")
				return strategy
			}
		}
	}

	return nil
}

// proceedWithAttributes reports whether every one of the strategy's attributes matches the context at now
// (rollout-strategies.yaml algorithm.attributes_match):
//   - the context's value of the attribute (Context.Attribute); for a DATE or DATETIME attribute the
//     context doesn't supply (or "now" given as an empty list), today's UTC date or the time now, to the second
//   - absent: no match; otherwise the elements supplied must match (see matchesElements)
func (s Strategy) proceedWithAttributes(clientContext *Context, now time.Time) bool {
	for _, sa := range s.Attributes {
		if sa == nil {
			continue
		}

		supplied, ok := clientContext.Attribute(sa.FieldName)
		list, isList := asList(supplied)
		if (!ok || isList && len(list) == 0 && strings.EqualFold(sa.FieldName, "now")) &&
			(sa.Type == strategies.TypeDate || sa.Type == strategies.TypeDateTime) {
			supplied, ok, isList = strategies.NowFor(sa.Type, now), true, false
		}
		if !ok {
			logger.Trace("A strategy didn't match: the context lacks one of its attributes")
			return false
		}
		if !isList {
			list = []interface{}{supplied}
		}

		if !sa.matchesElements(list) {
			logger.Trace("A strategy didn't match: one of its attributes has another value")
			return false
		}
	}

	return true
}

// matchesElements reports whether the elements the context supplies (a single value is one) match the attribute: ANY
// of them, or for NOT_EQUALS and EXCLUDES EVERY one, so that none of a user's values is excluded. A nil element, or
// one that isn't of the attribute's type (strategies.Converts), is dropped; with none left it doesn't match, whatever
// the conditional.
func (sa *StrategyAttribute) matchesElements(elements []interface{}) bool {
	every := sa.Conditional == strategies.ConditionalNotEquals || sa.Conditional == strategies.ConditionalExcludes
	matched := false
	for _, element := range elements {
		switch {
		case element == nil:
			continue
		case sa.matches(element):
			if !every {
				return true
			}
			matched = true
		case every && strategies.Converts(sa.Type, element):
			return false
		}
	}
	return matched
}

// matches applies the attribute's matcher, for its type, to one supplied value (an unknown type never matches):
func (sa *StrategyAttribute) matches(value interface{}) bool {
	var matched bool
	switch sa.Type {
	case strategies.TypeBoolean:
		matched, _ = strategies.Boolean(sa.Conditional, sa.Values, value)
	case strategies.TypeDate:
		matched, _ = strategies.Date(sa.Conditional, sa.Values, value)
	case strategies.TypeDateTime:
		matched, _ = strategies.DateTime(sa.Conditional, sa.Values, value)
	case strategies.TypeIPAddress:
		matched, _ = strategies.IPAddress(sa.Conditional, sa.Values, value)
	case strategies.TypeNumber:
		matched, _ = strategies.Number(sa.Conditional, sa.Values, value)
	case strategies.TypeSemanticVersion:
		matched, _ = strategies.SemanticVersion(sa.Conditional, sa.Values, value)
	case strategies.TypeString:
		matched, _ = strategies.String(sa.Conditional, sa.Values, value)
	}
	return matched
}

// Equal reports whether two features' strategies are the same: the same content in the same order (absent, null and
// empty lists are all none), whether or not they are the same objects.
func (ss Strategies) Equal(other Strategies) bool {
	return slices.EqualFunc(ss, other, func(a, b Strategy) bool {
		return a.ID == b.ID && a.Name == b.Name && a.Percentage == b.Percentage && reflect.DeepEqual(a.Value, b.Value) &&
			slices.Equal(orNone(a.PercentageAttributes), orNone(b.PercentageAttributes)) &&
			slices.EqualFunc(a.Attributes, b.Attributes, (*StrategyAttribute).equal)
	})
}

func (sa *StrategyAttribute) equal(other *StrategyAttribute) bool {
	if sa == nil || other == nil {
		return sa == other
	}
	return sa.ID == other.ID && sa.Conditional == other.Conditional && sa.FieldName == other.FieldName && sa.Type == other.Type &&
		slices.EqualFunc(sa.Values, other.Values, func(a, b any) bool { return reflect.DeepEqual(a, b) })
}

func orNone(list *[]string) []string {
	if list == nil {
		return nil
	}
	return *list
}
