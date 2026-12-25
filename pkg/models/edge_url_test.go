package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The same encoding as JavaScript's encodeURIComponent, so every SDK sends the same URL:
func TestEncodeURIComponent(t *testing.T) {
	for value, encoded := range map[string]string{
		"default/lingling-kwong/orm*kornaphat": "default%2Flingling-kwong%2Form*kornaphat",
		"keep silent":                          "keep%20silent",
		"omu&co=chago":                         "omu%26co%3Dchago",
		"(always) wonder!'~-._":                "(always)%20wonder!'~-._",
		"หลิงหลิง":                             "%E0%B8%AB%E0%B8%A5%E0%B8%B4%E0%B8%87%E0%B8%AB%E0%B8%A5%E0%B8%B4%E0%B8%87",
	} {
		assert.Equal(t, encoded, EncodeURIComponent(value), value)
	}
}
