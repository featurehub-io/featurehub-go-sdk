package core

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
)

// mapEvaluationContext maps an OpenFeature evaluation context (its targeting key, and its attributes, which may
// include the targeting key under "targetingKey") onto FeatureHub's context, as every FeatureHub SDK does:
//   - attributes with a nil value are skipped
//   - the targeting key, or a "targetingKey" or "userkey" attribute (any case), is the user key (as its wire value)
//   - the well-known keys session, device, platform, country and version are recognised in any case; a list
//     value is also kept as a custom attribute of the lowercase name, so strategies match its elements
//   - every other attribute (email included) is a custom one, its key unchanged
//   - of one of those given in several cases, the one written as above is used, else the first in byte order (so it is
//     the same one every time)
//   - a value of a named type (type Level int, or a time.Duration) is the string, number or boolean it is made of
//
// Values must be strings, numbers, booleans, times, or lists of those: anything else (an object, or a list
// containing one) is an ErrInvalidContext.
func mapEvaluationContext(targetingKey string, attributes map[string]any) (*models.Context, error) {
	fhContext := &models.Context{Custom: make(map[string]interface{})}
	targetingAttribute, userkeyAttribute := "", ""
	emptyUserkey := false

	targetingName := strings.ToLower(openfeature.TargetingKey)
	chosen := map[string]string{} // which of the keys that differ only in case is used, by lowercase name
	for _, key := range slices.Sorted(maps.Keys(attributes)) {
		value := attributes[key]
		if value == nil {
			continue
		}
		if !representable(value) {
			return nil, errors.NewErrInvalidContext(key)
		}
		lower := strings.ToLower(key)
		exact := key == lower && lower != targetingName || key == openfeature.TargetingKey
		if _, taken := chosen[lower]; !taken || exact {
			chosen[lower] = key
		}
	}

	for key, value := range attributes {
		if value == nil {
			continue
		}
		lower := strings.ToLower(key)
		if (wellKnown[lower] || lower == "userkey" || lower == targetingName) && chosen[lower] != key {
			continue
		}
		value = plain(value)
		if _, isList := models.AsList(value); isList && wellKnown[lower] {
			// the field holds the list joined by ","; strategies match its elements one by one
			fhContext.Custom[lower] = value
		}
		switch lower {
		case targetingName:
			targetingAttribute = wireString(value)
		case "userkey":
			userkeyAttribute = wireString(value)
			list, isList := models.AsList(value)
			emptyUserkey = isList && len(list) == 0
		case "session":
			fhContext.Session = wireString(value)
		case "device":
			fhContext.Device = models.ContextDevice(wireString(value))
		case "platform":
			fhContext.Platform = models.ContextPlatform(wireString(value))
		case "country":
			fhContext.Country = models.ContextCountry(wireString(value))
		case "version":
			fhContext.Version = wireString(value)
		default:
			fhContext.Custom[key] = value
		}
	}

	switch {
	case targetingKey != "":
		fhContext.Userkey = targetingKey
	case targetingAttribute != "":
		fhContext.Userkey = targetingAttribute
	default:
		fhContext.Userkey = userkeyAttribute
		if emptyUserkey {
			// supplied, though empty: not an absent attribute, which a DATE or DATETIME strategy uses the clock for
			fhContext.Custom["userkey"] = []string{}
		}
	}
	return fhContext, nil
}

// wellKnown are the attributes held in the context's own fields whose lists are kept for matching (not userkey,
// which the targeting key may replace):
var wellKnown = map[string]bool{"session": true, "device": true, "platform": true, "country": true, "version": true}

// wireString is a value as one string: its wire value, or a list's wire values joined by ",":
func wireString(value any) string {
	return strings.Join(models.WireValues(value), ",")
}

// representable reports whether value is a string, number, boolean or time, or a list of those:
func representable(value any) bool {
	rv := reflect.ValueOf(value)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		for i := 0; i < rv.Len(); i++ {
			element := rv.Index(i).Interface()
			if element == nil || !primitive(element) {
				return false
			}
		}
		return true
	}
	return primitive(value)
}

func primitive(value any) bool {
	if _, ok := value.(time.Time); ok {
		return true
	}
	switch reflect.ValueOf(value).Kind() {
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

// plain is a value without its named types: a level (type level int) is an int, as strategies match and contexts are
// sent by the basic types. Times, and values that are plain already, are unchanged.
func plain(value any) any {
	if _, ok := value.(time.Time); ok {
		return value
	}
	if list, ok := models.AsList(value); ok {
		named := false
		plainList := make([]any, len(list))
		for i, element := range list {
			plainList[i] = plain(element)
			named = named || reflect.TypeOf(plainList[i]) != reflect.TypeOf(element)
		}
		if named {
			return plainList
		}
		return value
	}
	rv := reflect.ValueOf(value)
	if basic, ok := basicTypes[rv.Kind()]; ok && rv.Type() != basic {
		return rv.Convert(basic).Interface()
	}
	return value
}

var basicTypes = map[reflect.Kind]reflect.Type{
	reflect.String: reflect.TypeFor[string](), reflect.Bool: reflect.TypeFor[bool](),
	reflect.Int: reflect.TypeFor[int](), reflect.Int8: reflect.TypeFor[int8](), reflect.Int16: reflect.TypeFor[int16](),
	reflect.Int32: reflect.TypeFor[int32](), reflect.Int64: reflect.TypeFor[int64](),
	reflect.Uint: reflect.TypeFor[uint](), reflect.Uint8: reflect.TypeFor[uint8](), reflect.Uint16: reflect.TypeFor[uint16](),
	reflect.Uint32: reflect.TypeFor[uint32](), reflect.Uint64: reflect.TypeFor[uint64](),
	reflect.Float32: reflect.TypeFor[float32](), reflect.Float64: reflect.TypeFor[float64](),
}
