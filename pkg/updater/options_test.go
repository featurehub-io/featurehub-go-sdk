package updater

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An option's timeout is the updater's own, in whichever order the options are given: the application's client may be
// used for other things.
func TestTheTimeoutDoesNotChangeTheApplicationsClient(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(300 * time.Millisecond) }))
	defer slow.Close()
	for name, options := range map[string]func(*http.Client) []Option{
		"client first":  func(c *http.Client) []Option { return []Option{WithHTTPClient(c), WithTimeout(20 * time.Millisecond)} },
		"timeout first": func(c *http.Client) []Option { return []Option{WithTimeout(20 * time.Millisecond), WithHTTPClient(c)} },
	} {
		t.Run(name, func(t *testing.T) {
			client := &http.Client{Timeout: time.Minute}
			u, err := New(slow.URL, "default/env/key", options(client)...)
			require.NoError(t, err)
			assert.Equal(t, time.Minute, client.Timeout)
			start := time.Now()
			assert.Equal(t, Failed, u.Update(t.Context(), "tofu", SetValue(true)).Outcome)
			assert.Less(t, time.Since(start), 250*time.Millisecond)
		})
	}
	shared := *http.DefaultClient
	_, err := New(slow.URL, "default/env/key", WithHTTPClient(http.DefaultClient), WithTimeout(time.Second))
	require.NoError(t, err)
	assert.Equal(t, shared.Timeout, http.DefaultClient.Timeout)
}

func TestANilClientIsTheDefaultOne(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	u, err := New(server.URL, "default/env/key", WithHTTPClient(nil))
	require.NoError(t, err)
	assert.Equal(t, Applied, u.Update(t.Context(), "tofu", SetValue(true)).Outcome)
}

// An update's URL has the API key in it, which its error must not:
func TestAFailedUpdatesErrorHasNoURL(t *testing.T) {
	for _, host := range []string{"http://kwong:hunter2@127.0.0.1:1/?token=hunter2", "http://kwong:hunter2@bad host"} {
		u, err := New(host, "default/env/hunter2")
		require.NoError(t, err)
		result := u.Update(t.Context(), "tofu", SetValue(true))
		require.Error(t, result.Err)
		assert.NotContains(t, result.String(), "hunter2")
	}
}

// The protocol's errors-in-logs: nor does it have the status's own text, or the Content-Type.
func TestAnUpdatesResultHasNoneOfTheServersText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, _, _ := w.(http.Hijacker).Hijack()
		_, _ = io.WriteString(connection, "HTTP/1.1 503 "+r.URL.String()+" hunter2\r\nContent-Type: text/hunter2\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		_ = connection.Close()
	}))
	defer server.Close()
	u, err := New(server.URL, "default/env/hunter2")
	require.NoError(t, err)
	result := u.Update(t.Context(), "tofu", SetValue(true))
	assert.Equal(t, http.StatusServiceUnavailable, result.Status)
	assert.Contains(t, result.String(), "503")
	assert.NotContains(t, result.String(), "hunter2")
}
