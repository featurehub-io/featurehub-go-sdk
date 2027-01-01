// Package safe makes text the SDK may log or give the application in an error or event (the protocol's
// featurehub_edge.request_url.in_logs): never a URL's query, its user and password, or an API key, which other
// libraries' errors often quote, whole or cut short. Such errors are described by their kind; their text is never used.
package safe

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
)

// Err is an error whose text is safe. It matches (errors.Is) whatever the error it describes does, such as
// context.DeadlineExceeded, but never gives the application that error, whose text is not safe.
type Err struct {
	message string
	is      []error
	matches func(target error) bool // whether the error it describes matches (errors.Is)
}

func (e *Err) Error() string { return e.message }

// Unwrap returns the plain errors this one stands for:
func (e *Err) Unwrap() []error { return e.is }

// Is matches what the error it describes does:
func (e *Err) Is(target error) bool {
	return e.matches != nil && e.matches(target)
}

// New makes an error of a message that is known to be safe.
func New(message string, is ...error) *Err {
	return &Err{message: message, is: is}
}

// Error describes an error that came from another library (an HTTP client, a URL parser, a decoder) by what kind it
// is. One that contains an error made by New, or an SDK error with a SafeText method, is that one. nil is nil.
func Error(err error) error {
	if err == nil {
		return nil
	}
	if known, ok := errors.AsType[*Err](err); ok {
		return known
	}
	if known, ok := errors.AsType[interface {
		error
		SafeText()
	}](err); ok {
		return known
	}

	described := describe(err)
	// (in a function, not a field, which an error reporter could write out with everything in it)
	described.matches = func(target error) bool { return errors.Is(err, target) }
	return described
}

// describe says what kind of error another library's is:
func describe(err error) *Err {
	if errors.Is(err, context.DeadlineExceeded) {
		return New("it timed out", context.DeadlineExceeded)
	}
	if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
		return New("it timed out", context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return New("it was cancelled", context.Canceled)
	}
	if number, ok := errors.AsType[syscall.Errno](err); ok {
		return New(number.Error(), number) // a constant text: connection refused, ...
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return New("the host could not be looked up")
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return New("the server's TLS certificate could not be verified")
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return New("it is not valid JSON")
	}
	if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return New("its JSON has the wrong shape")
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return New("the connection ended", io.EOF)
	}
	if parse, ok := errors.AsType[*url.Error](err); ok {
		if parse.Op == "parse" {
			return New("the URL is not valid")
		}
		return New(fmt.Sprintf("the request failed (%T)", parse.Err))
	}
	return New(fmt.Sprintf("it failed (%T)", err))
}

// Status describes an HTTP status by its number and its standard text, never the server's own.
func Status(status int) string {
	if text := http.StatusText(status); text != "" {
		return fmt.Sprintf("status %d: %s", status, text)
	}
	return fmt.Sprintf("status %d", status)
}

// URL is the scheme, host and port of a server's address. Never its path: in http://kwong:1/pa?ss@isaan.example the
// password is 1/pa?ss, and part of it is taken for the path. (In http://kwong:12345/path, with no host name, a password
// that is only digits can't be told from a port: a known limit of the protocol's.)
func URL(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "(an invalid URL)"
	}
	if EscapedHost(raw) {
		return "(an invalid URL)"
	}
	return parsed.Scheme + "://" + parsed.Host
}

// EscapedHost reports whether a URL's host name has a % in it. None does, so it is more likely a password, and Go would
// decode it and look it up: such a URL is refused (the protocol's featurehub_edge.request_url.host_name_escapes). It is found
// after any number and mix of slashes, as many HTTP clients would. An IPv6 address can have one, before its zone.
func EscapedHost(raw string) bool {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	if i := strings.IndexAny(raw, `/\`); i > 0 && raw[i-1] == ':' {
		raw = raw[i:] // after the scheme
	}
	host, _, _ := strings.Cut(strings.TrimLeft(raw, `/\`), "/")
	host = host[strings.LastIndex(host, "@")+1:]
	return strings.Contains(host, "%") && !strings.HasPrefix(host, "[")
}

// Key is a feature's key, if it could be one: a damaged answer can have a URL there.
func Key(key string) string {
	for _, c := range []byte(key) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '.' && c != '-' {
			return "(a key with other characters than letters, digits, _, . and -)"
		}
	}
	return key
}

// FeatureType is a feature's type, if it is one of FeatureHub's:
func FeatureType(name string) string {
	switch name {
	case "BOOLEAN", "STRING", "NUMBER", "JSON":
		return name
	}
	return "an unknown type"
}
