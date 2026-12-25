package models

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The protocol's encoding.evaluation_context.context_sha examples: the canonical x-featurehub header and its
// contextSha.
func TestContextSHAVectors(t *testing.T) {
	attributes := func(raw map[string][]any) map[string][]string {
		result := map[string][]string{}
		for name, values := range raw {
			result[name] = WireValues(values)
		}
		return result
	}
	for _, vector := range []struct {
		attributes map[string][]any
		header     string
		sha        string
	}{
		{map[string][]any{}, "", "0"},
		{map[string][]any{"userkey": {"fred"}, "country": {"nz"}}, "country=nz,userkey=fred", "bbaf44b81bc349603f38ece814e9b741fea50e58990db3bd24988ee69eec0603"},
		{map[string][]any{"shop": {"a&b", "c d"}}, "shop=a%26b%2Cc%20d", "5f2930219932130037f572be9de4ae5cea89983dba663d9400437a63c1dea22c"},
		{map[string][]any{"my key": {"x"}, "a,b=c": {"y"}}, "a%2Cb%3Dc=y,my%20key=x", "a9d1b1707b4d38824da99d1daf06a1b9b24f7d1397d0e138153a946f1575d40a"},
		{map[string][]any{"name": {"Mary Jane+O'Neil ~*()!"}}, "name=Mary%20Jane%2BO'Neil%20~*()!", "ff5b8c6d2cc3bbebfc3285b9106b3b300082ecfc5db6d1e4e37e685d0dbbe653"},
		{map[string][]any{"city": {"Zürich"}, "greeting": {"สวัสดี"}}, "city=Z%C3%BCrich,greeting=%E0%B8%AA%E0%B8%A7%E0%B8%B1%E0%B8%AA%E0%B8%94%E0%B8%B5", "d0f83f10b3e4f06cc9e3d57736c75f91dce1f16ed6035f0b430ccd7f37a50dce"},
		{map[string][]any{"a!": {"1"}, "a ": {"2"}}, "a!=1,a%20=2", "16cab394e891c04ba620debb77279050b6a88e4b58da3bffeb286c4428289e72"},
		{map[string][]any{"userkey": {"fred"}, "empty": {}, "gone": {nil}}, "userkey=fred", "6a1d1fa42d1c1917552a255a940792205cb62cc2efd6613ab5a3f75d0038518b"},
		{map[string][]any{"version": {3.0}, "beta": {true}, "ratio": {0.5}}, "beta=true,ratio=0.5,version=3", "b8ec246368e079b0f2b84682231065d867c943e964b5d5acfb557c86cb45b0fb"},
	} {
		header := HeaderFromAttributes(attributes(vector.attributes))
		assert.Equal(t, vector.header, header)
		assert.Equal(t, vector.sha, ContextSHA(header), vector.header)
	}
}

// fhubWhenActive was withdrawn (featurehub-protocol.yaml 1.3.0): a context key of that name is sent like any other
func TestTheHeaderKeepsFhubWhenActive(t *testing.T) {
	context := &Context{Userkey: "lingling", Custom: map[string]interface{}{"FHUBWHENACTIVE": "2020-01-01T00:00:00Z", "uni": "kohn kaen"}}
	assert.Equal(t, "FHUBWHENACTIVE=2020-01-01T00%3A00%3A00Z,uni=kohn%20kaen,userkey=lingling", context.GenerateHeader())
}

// A date-time is sent in UTC, to the second (the protocol's encoding.evaluation_context.wire_value):
func TestADateTimeIsSentToTheSecond(t *testing.T) {
	bangkok := time.FixedZone("ICT", 7*3600)
	assert.Equal(t, "2026-12-01T02:00:05Z", WireValue(time.Date(2026, 12, 1, 9, 0, 5, 999_000_000, bangkok)))
}
