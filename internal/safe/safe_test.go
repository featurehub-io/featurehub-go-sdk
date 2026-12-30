package safe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
)

const secretURL = "http://kwong:hunter2@isaan.example/features/default/env/secret*key?token=hunter2"

func TestErrorNeverQuotes(t *testing.T) {
	_, parse := url.Parse("http://kwong:hunter2@isaan.example:hunter2/")
	var number int
	wrongShape := json.Unmarshal([]byte(`"hunter2"`), &number)
	for want, err := range map[string]error{
		"the URL is not valid":                     parse,
		"its JSON has the wrong shape":             wrongShape,
		"it is not valid JSON":                     json.Unmarshal([]byte("hunter2"), &number),
		"it timed out":                             &url.Error{Op: "Get", URL: secretURL, Err: context.DeadlineExceeded},
		"connection refused":                       &url.Error{Op: "Get", URL: secretURL, Err: syscall.ECONNREFUSED},
		"the request failed (*errors.errorString)": &url.Error{Op: "Get", URL: secretURL, Err: http.ErrServerClosed},
		"it failed (*fmt.wrapError)":               fmt.Errorf("hunter2: %w", http.ErrBodyNotAllowed),
		"ours":                                     fmt.Errorf("%s: %w", secretURL, New("ours")),
	} {
		assert.EqualError(t, Error(err), want)
	}
	assert.NoError(t, Error(nil))
	assert.ErrorIs(t, Error(&url.Error{URL: secretURL, Err: context.DeadlineExceeded}), context.DeadlineExceeded)
}

func TestURL(t *testing.T) {
	for raw, want := range map[string]string{
		"http://kwong:hunter2@isaan.example/a?token=hunter2#hunter2": "http://isaan.example",
		"https://isaan.example:8080":                                 "https://isaan.example:8080",
		"isaan.example/hunter2":                                      "(an invalid URL)",
		"http://isaan.example:hunter2/":                              "(an invalid URL)",
		"http://kwong:1/hunter2@isaan.example/a?token=hunter2":       "http://kwong:1",
		"http://kwong:1/hunter2%40isaan.example":                     "http://kwong:1",
		"http://kwong:1/hun?ter2@isaan.example":                      "http://kwong:1",
		"http://kwong:1/hun#ter2@isaan.example":                      "http://kwong:1",
		"HTTPS://isaan.example/a":                                    "https://isaan.example",
		"http://kwong:1/hun?ter2%40isaan.example":                    "http://kwong:1",
		"http://kwong:1/hun#ter2%40isaan.example":                    "http://kwong:1",
		"http://hunter2%40isaan.example/":                            "(an invalid URL)",
		"http://hunter2%C3%A9/":                                      "(an invalid URL)",
		"http://kw%40ong:hunter2@isaan.example/%20":                  "http://isaan.example",
		"http://[fe80::1%25eth0]:80/a":                               "http://[fe80::1%eth0]:80",
		"//hunter2/a":                                                "(an invalid URL)",
		"kwong://hunter2/a":                                          "(an invalid URL)",
		"http:/kwong:hunter2@isaan.example":                          "(an invalid URL)",
		"http:kwong:hunter2@isaan.example":                           "(an invalid URL)",
		"kwong:hunter2":                                              "(an invalid URL)",
	} {
		assert.Equal(t, want, URL(raw))
	}
}

func TestKey(t *testing.T) {
	assert.Equal(t, "Ling-orm_1.x", Key("Ling-orm_1.x"))
	for _, key := range []string{secretURL, "a b", "é"} {
		assert.NotContains(t, Key(key), key)
	}
}
