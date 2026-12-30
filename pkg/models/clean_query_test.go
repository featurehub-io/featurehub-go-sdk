package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Escapes at the edges, which the protocol's request_urls.json fixture doesn't have:
func TestCleanQuery(t *testing.T) {
	for query, clean := range map[string]string{
		"":            "",
		"%":           "%25",
		"a%4":         "a%254",
		"%41":         "%41",
		"%%41":        "%25%41",
		"%4g":         "%254g",
		"%4\t1":       "%41", // the tab goes first, which leaves an escape
		"100%ลิง":     "100%25%E0%B8%A5%E0%B8%B4%E0%B8%87",
		"a\x00\x7f\n": "a%00%7F",
	} {
		assert.Equal(t, clean, CleanQuery(query), "%q", query)
		assert.Equal(t, clean, CleanQuery(clean), "cleaning again changes nothing")
	}
}
