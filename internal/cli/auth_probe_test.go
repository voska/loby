package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/voska/loby/internal/errfmt"
)

func TestAuthAndAccountEndpoints(t *testing.T) {
	const key = "live_fixture_for_cli_tests"
	const rejected = `{"error":{"status_code":401,"code":"invalid_api_key","message":"Your API key is not valid"}}`
	tests := []struct {
		name           string
		args           []string
		path           string
		httpStatus     int
		response       string
		exit           int
		wantOutput     string
		wantError      string
		forbiddenError string
	}{
		{
			name: "offline status",
			args: []string{"auth", "status", "--json"},
			// Kong binds LOB_API_KEY to the API key flag.
			wantOutput: `{"profile":"default","source":"flag","environment":"live","key_prefix":"live_fix…","configured":true}`,
		},
		{
			name:       "live key accepted with an empty address book",
			args:       []string{"auth", "status", "--check", "--json"},
			path:       "/v1/addresses?limit=1",
			httpStatus: http.StatusOK,
			response:   `{"object":"list","count":0,"data":[]}`,
			wantOutput: `{"profile":"default","source":"flag","environment":"live","key_prefix":"live_fix…","configured":true,"verified":true}`,
		},
		{
			name:       "key rejected by addresses",
			args:       []string{"auth", "status", "--check", "--json"},
			path:       "/v1/addresses?limit=1",
			httpStatus: http.StatusUnauthorized,
			response:   rejected,
			exit:       errfmt.AuthRequired,
			wantError:  "invalid_api_key",
		},
		{
			name:       "rate limit returns exit 7 after one request",
			args:       []string{"auth", "status", "--check", "--json"},
			path:       "/v1/addresses?limit=1",
			httpStatus: http.StatusTooManyRequests,
			response:   `{"error":{"message":"rate limited"}}`,
			exit:       errfmt.RateLimited,
			wantError:  "rate limited",
		},
		{
			name:       "service unavailable returns exit 8 after one request",
			args:       []string{"auth", "status", "--check", "--json"},
			path:       "/v1/addresses?limit=1",
			httpStatus: http.StatusServiceUnavailable,
			response:   `{"error":{"message":"service unavailable"}}`,
			exit:       errfmt.Retryable,
			wantError:  "service unavailable",
		},
		{
			name:           "key rejected by credits balance",
			args:           []string{"account", "--json"},
			path:           "/v1/accounts/credits_balance",
			httpStatus:     http.StatusUnauthorized,
			response:       rejected,
			exit:           errfmt.AuthRequired,
			wantError:      "credits balance requires credentials with access to this endpoint. Run `loby auth status --check`",
			forbiddenError: "invalid_api_key",
		},
		{
			name:       "credits balance permission error keeps its exit code and request ID",
			args:       []string{"account", "--json"},
			path:       "/v1/accounts/credits_balance",
			httpStatus: http.StatusForbidden,
			response:   `{"error":{"message":"Forbidden"}}`,
			exit:       errfmt.Forbidden,
			wantError:  "to verify access to the mailing API (request fixture)",
		},
		{
			name:       "credits balance still renders when authorized",
			args:       []string{"account", "--json"},
			path:       "/v1/accounts/credits_balance",
			httpStatus: http.StatusOK,
			response:   `{"balance":0}`,
			wantOutput: `{"balance":0}`,
		},
	}
	t.Setenv("LOB_API_KEY", key)
	// A key supplied in the environment must work without opening the keyring.
	configFile, err := os.CreateTemp(t.TempDir(), "config")
	if err != nil {
		t.Fatal(err)
	}
	if err := configFile.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", configFile.Name())
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			serveLobFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if tc.path == "" {
					t.Error("offline status attempted a request")
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if r.Method != http.MethodGet || r.URL.RequestURI() != tc.path {
					t.Errorf("request = %s %s, want GET %s", r.Method, r.URL.RequestURI(), tc.path)
				}
				if user, password, ok := r.BasicAuth(); !ok || user != key || password != "" {
					t.Error("request did not use the active key as Basic auth")
				}
				w.Header().Set("X-Request-Id", "fixture")
				w.WriteHeader(tc.httpStatus)
				_, _ = fmt.Fprint(w, tc.response)
			}))

			var stdout, stderr bytes.Buffer
			if got := Run(t.Context(), tc.args, &stdout, &stderr); got != tc.exit {
				t.Errorf("exit = %d, want %d (stderr: %q)", got, tc.exit, stderr.String())
			}
			var compact bytes.Buffer
			if stdout.Len() > 0 {
				if err := json.Compact(&compact, stdout.Bytes()); err != nil {
					t.Errorf("stdout was not JSON: %v", err)
				}
			}
			if got := compact.String(); got != tc.wantOutput {
				t.Errorf("stdout = %q, want %q", stdout.String(), tc.wantOutput)
			}
			got := stderr.String()
			if (tc.wantError == "" && got != "") || !strings.Contains(got, tc.wantError) {
				t.Errorf("stderr = %q, want %q", got, tc.wantError)
			}
			if tc.forbiddenError != "" && strings.Contains(got, tc.forbiddenError) {
				t.Errorf("stderr contains misleading error %q", tc.forbiddenError)
			}
			if strings.Contains(got, key) {
				t.Error("stderr contains the API key")
			}
			var wantRequests int32
			if tc.path != "" {
				wantRequests = 1
			}
			if got := requests.Load(); got != wantRequests {
				t.Errorf("requests = %d, want %d", got, wantRequests)
			}
		})
	}
}

func serveLobFixture(t *testing.T, handler http.Handler) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	previous := http.DefaultTransport
	http.DefaultTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "api.lob.com" {
			return nil, fmt.Errorf("unexpected request destination: %v", req.URL)
		}
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host = target.Scheme, target.Host
		return previous.RoundTrip(req)
	})
	t.Cleanup(func() { http.DefaultTransport = previous })
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
