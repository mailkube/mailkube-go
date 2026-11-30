package mailkube_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	mailkube "github.com/mailkube/mailkube-go"
)

// unsendable lists caller values that can never travel as an HTTP header value: non-ASCII at
// the Latin-1 edge (net/http would send it as obs-text), a code point past the BMP, and both
// line-break characters.
var unsendable = map[string]string{
	"e-acute":     "mk_café",
	"y-diaeresis": "mk_ÿ",
	"emoji":       "mk_\U0001F600",
	"carriage":    "mk_a\rb",
	"newline":     "mk_a\nb",
}

// countingClient builds a client over a stub transport that records how many requests reached
// it, so a test can prove a refusal happened before any request.
func countingClient(t *testing.T, calls *atomic.Int64, opts ...mailkube.Option) *mailkube.Client {
	t.Helper()
	httpClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"id":"abc123"}`)),
			Header:     http.Header{},
		}, nil
	})}
	opts = append([]mailkube.Option{mailkube.WithHTTPClient(httpClient)}, opts...)
	client, err := mailkube.New(opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

// assertHeaderRefusal checks the three properties every refusal shares: it is the SDK's base
// error, it is not the retryable connection class, and its message names the parameter without
// quoting the value.
func assertHeaderRefusal(t *testing.T, err error, param, value string) {
	t.Helper()
	if err == nil {
		t.Fatal("err = nil, want the base error")
	}
	if !errors.Is(err, mailkube.ErrMailkube) {
		t.Errorf("err = %v, want it to match ErrMailkube", err)
	}
	if errors.Is(err, mailkube.ErrConnection) {
		t.Errorf("err = %v, must not match ErrConnection: a retry can never succeed", err)
	}
	var apiErr *mailkube.APIError
	if errors.As(err, &apiErr) {
		t.Errorf("err = %v, must not be an APIError: no request was made", err)
	}
	if !strings.Contains(err.Error(), param) {
		t.Errorf("err = %q, want it to name %q", err, param)
	}
	if strings.Contains(err.Error(), value) {
		t.Errorf("err = %q, must not contain the value", err)
	}
}

func TestAUserAgentSuffixThatCannotBeSentIsDropped(t *testing.T) {
	cases := map[string]string{
		"e-acute":     "cli/1.0 café",
		"y-diaeresis": "cli/ÿ",
		"emoji":       "cli/\U0001F600",
		"carriage":    "cli/1.0\rx",
		"newline":     "cli/1.0\nx",
	}
	for name, suffix := range cases {
		t.Run(name, func(t *testing.T) {
			seen := &capture{}
			httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				seen.req = r
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"id":"abc123"}`)),
					Header:     http.Header{},
				}, nil
			})}
			client, err := mailkube.New(mailkube.WithAPIKey("mk_test"), mailkube.WithHTTPClient(httpClient),
				mailkube.WithUserAgentSuffix(suffix))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if _, err := client.Emails.Send(context.Background(), minimal()); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if got, want := seen.req.Header.Get("User-Agent"), "mailkube-go/"+mailkube.Version(); got != want {
				t.Errorf("User-Agent = %q, want the bare SDK token %q", got, want)
			}
		})
	}
}

func TestAnAPIKeyThatCannotBeSentIsRefusedAtConstruction(t *testing.T) {
	for name, key := range unsendable {
		t.Run("option/"+name, func(t *testing.T) {
			t.Setenv("MAILKUBE_API_KEY", "")
			_, err := mailkube.New(mailkube.WithAPIKey(key))
			assertHeaderRefusal(t, err, "WithAPIKey", key)
		})
		t.Run("environment/"+name, func(t *testing.T) {
			t.Setenv("MAILKUBE_API_KEY", key)
			_, err := mailkube.New()
			assertHeaderRefusal(t, err, "MAILKUBE_API_KEY", key)
		})
	}
}

func TestAnExplicitKeyThatCanBeSentIgnoresABadEnvironmentKey(t *testing.T) {
	// The environment is a fallback: it is only read, and so only checked, when no option set a key.
	t.Setenv("MAILKUBE_API_KEY", "mk_café")
	if _, err := mailkube.New(mailkube.WithAPIKey("mk_explicit")); err != nil {
		t.Fatalf("New: %v", err)
	}
}

func TestAnIdempotencyKeyThatCannotBeSentIsRefusedBeforeAnyRequest(t *testing.T) {
	for name, key := range unsendable {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			client := countingClient(t, &calls, mailkube.WithAPIKey("mk_test"))

			params := minimal()
			params.IdempotencyKey = key
			_, err := client.Emails.Send(context.Background(), params)

			assertHeaderRefusal(t, err, "IdempotencyKey", key)
			if got := calls.Load(); got != 0 {
				t.Errorf("the transport was called %d time(s), want 0", got)
			}
		})
	}
}

func TestAnASCIIIdempotencyKeyStillTravels(t *testing.T) {
	var calls atomic.Int64
	client := countingClient(t, &calls, mailkube.WithAPIKey("mk_test"))

	params := minimal()
	params.IdempotencyKey = "order #42 ~ tab\there"
	if _, err := client.Emails.Send(context.Background(), params); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("the transport was called %d time(s), want 1", got)
	}
}
