package safe

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// written is a value with everything it refers to, private fields included, as an error reporter can write it:
func written(value reflect.Value, seen map[uintptr]bool, out *strings.Builder) {
	switch value.Kind() {
	case reflect.Pointer:
		if value.IsNil() || seen[value.Pointer()] {
			return
		}
		seen[value.Pointer()] = true
		written(value.Elem(), seen, out)
	case reflect.Interface:
		if !value.IsNil() {
			written(value.Elem(), seen, out)
		}
	case reflect.Struct:
		for i := range value.NumField() {
			fmt.Fprintf(out, " %s:", value.Type().Field(i).Name)
			written(value.Field(i), seen, out)
		}
	case reflect.Slice, reflect.Array:
		for i := range value.Len() {
			written(value.Index(i), seen, out)
		}
	case reflect.String:
		out.WriteString(value.String())
	}
}

// The protocol's stack-traces: Go records no arguments with an error, but error reporters write out an error's fields and
// what it wraps. What the application is given has nothing of the error it describes, though it still matches it.
func TestAnErrorWrittenOutInFullHasNoURL(t *testing.T) {
	_, refused := http.Get("http://ling:hunter2@127.0.0.1:1/features?apiKey=hunter2")
	_, invalid := url.Parse("http://isaan/%zz?apiKey=hunter2")
	for name, original := range map[string]error{"refused": refused, "invalid": invalid} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			written(reflect.ValueOf(original), map[uintptr]bool{}, &out)
			assert.Contains(t, out.String(), "hunter2", "the test finds it")

			err := fmt.Errorf("fetching: %w", Error(original))
			out.Reset()
			written(reflect.ValueOf(err), map[uintptr]bool{}, &out)
			assert.NotContains(t, out.String()+fmt.Sprintf("%+v %#v", err, err), "hunter2")
			var quoting *url.Error
			assert.False(t, errors.As(err, &quoting))
		})
	}
	assert.ErrorIs(t, Error(fmt.Errorf("wrapped: %w", net.ErrClosed)), net.ErrClosed)
}
