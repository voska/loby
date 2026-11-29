package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/voska/loby/internal/errfmt"
)

func TestBulkUS(t *testing.T) {
	tests := []struct {
		name     string
		sizes    []int
		failAt   int
		override string
	}{
		{name: "single request at the limit", sizes: []int{20}, override: "fixture-key"},
		{name: "154 addresses", sizes: []int{20, 20, 20, 20, 20, 20, 20, 14}},
		{name: "later request fails", sizes: []int{20, 20, 1}, failAt: 2},
		{name: "explicit key", sizes: []int{20, 20}, override: "fixture-key"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LOB_API_KEY", "test_fixture")
			total := 0
			for _, size := range tc.sizes {
				total += size
			}
			addresses := make([]map[string]string, total)
			for i := range addresses {
				addresses[i] = map[string]string{"primary_line": fmt.Sprintf("fixture-%d", i)}
			}
			path := filepath.Join(t.TempDir(), "addresses.json")
			data, err := json.Marshal(addresses)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}

			var requests atomic.Int32
			keys := make(chan string, 2*len(tc.sizes))
			serveLobFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestIndex := int(requests.Add(1)) - 1
				batch := requestIndex % len(tc.sizes)
				if requestIndex >= len(tc.sizes) {
					w.Header().Set("Idempotent-Replayed", "true")
				}
				key := r.Header.Get("Idempotency-Key")
				select {
				case keys <- key:
				default:
					t.Error("too many requests")
				}
				if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/bulk/us_verifications?case=proper" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
				}
				var body struct {
					Addresses []map[string]string `json:"addresses"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if len(body.Addresses) != tc.sizes[batch] {
					t.Errorf("batch %d sent %d addresses, want %d", batch+1, len(body.Addresses), tc.sizes[batch])
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = fmt.Fprint(w, `{"error":{"message":"addresses must contain less than or equal to 20 items"}}`)
					return
				}
				if batch+1 == tc.failAt {
					w.Header().Set("X-Request-ID", "fixture")
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprint(w, `{"error":{"message":"Forbidden"}}`)
					return
				}
				results := make([]map[string]string, len(body.Addresses))
				hasErrors := false
				for i, address := range body.Addresses {
					results[i] = map[string]string{"id": address["primary_line"], "object": "us_verification"}
					if address["primary_line"] == "fixture-20" {
						results[i] = map[string]string{"code": "invalid_address", "message": "fixture error"}
						hasErrors = true
					}
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"addresses": results, "errors": hasErrors}); err != nil {
					t.Errorf("encode response: %v", err)
				}
			}))

			args := []string{"bulk", "us", "--addresses=@" + path, "--case=proper", "--json"}
			if tc.override != "" {
				args = append(args, "--idempotency-key", tc.override)
			}
			var stdout, stderr bytes.Buffer
			exit := Run(t.Context(), args, &stdout, &stderr)
			if tc.failAt != 0 {
				if exit != errfmt.Forbidden || stdout.Len() != 0 || !strings.Contains(stderr.String(), "addresses 21-40") ||
					!strings.Contains(stderr.String(), "lob 403: Forbidden (request fixture)") {
					t.Errorf("exit=%d stdout=%q stderr=%q", exit, &stdout, &stderr)
				}
				if got := int(requests.Load()); got != tc.failAt {
					t.Errorf("requests = %d, want %d", got, tc.failAt)
				}
				return
			}
			if exit != errfmt.Success || stderr.Len() != 0 {
				t.Fatalf("exit=%d stderr=%q", exit, &stderr)
			}
			var result struct {
				Addresses []map[string]string `json:"addresses"`
				Errors    bool                `json:"errors"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Addresses) != total || result.Errors != (total > 20) {
				t.Fatalf("got %d results with errors=%t", len(result.Addresses), result.Errors)
			}
			for i, address := range result.Addresses {
				if i == 20 {
					if address["code"] != "invalid_address" || address["message"] != "fixture error" {
						t.Errorf("result %d lost the per-address error: %v", i, address)
					}
				} else if address["id"] != addresses[i]["primary_line"] || address["object"] != "us_verification" {
					t.Errorf("result %d = %v", i, address)
				}
			}

			if got := int(requests.Load()); got != len(tc.sizes) {
				t.Fatalf("requests = %d, want %d", got, len(tc.sizes))
			}
			var firstKeys []string
			for range tc.sizes {
				key := <-keys
				if key == "" || slices.Contains(firstKeys, key) {
					t.Fatalf("missing or reused batch key: %q", key)
				}
				firstKeys = append(firstKeys, key)
			}
			if len(tc.sizes) == 1 {
				if firstKeys[0] != tc.override {
					t.Errorf("single-request key = %q, want %q", firstKeys[0], tc.override)
				}
				return
			}
			stdout.Reset()
			stderr.Reset()
			if exit := Run(t.Context(), args, &stdout, &stderr); exit != errfmt.Success {
				t.Fatalf("second run exit=%d stderr=%q", exit, &stderr)
			}
			if strings.Count(stderr.String(), "idempotent replay") != 1 {
				t.Errorf("second run stderr = %q, want one replay notice", &stderr)
			}
			if got := int(requests.Load()); got != 2*len(tc.sizes) {
				t.Fatalf("requests after rerun = %d, want %d", got, 2*len(tc.sizes))
			}
			for _, want := range firstKeys {
				if got := <-keys; got != want {
					t.Errorf("rerun key = %q, want %q", got, want)
				}
			}
		})
	}
}

func TestBulkUSDryRun(t *testing.T) {
	serveLobFixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("dry run sent a request")
		w.WriteHeader(http.StatusBadRequest)
	}))
	for _, size := range []int{1, 21} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			input := "[" + strings.Repeat(`{"primary_line":"fixture"},`, size-1) + `{"primary_line":"fixture"}]`
			var stdout, stderr bytes.Buffer
			exit := Run(t.Context(), []string{"bulk", "us", "--addresses", input, "--dry-run", "--json"}, &stdout, &stderr)
			if exit != errfmt.Success || stderr.Len() != 0 {
				t.Fatalf("exit=%d stderr=%q", exit, &stderr)
			}
			preview := stdout.Bytes()
			if size == 1 {
				preview = []byte("[" + stdout.String() + "]")
			}
			var requests []struct {
				Method string `json:"method"`
				Path   string `json:"path"`
				Body   struct {
					Addresses []map[string]string `json:"addresses"`
				} `json:"body"`
			}
			if err := json.Unmarshal(preview, &requests); err != nil {
				t.Fatal(err)
			}
			sizes := make([]int, 0, len(requests))
			for _, req := range requests {
				if req.Method != http.MethodPost || req.Path != "/bulk/us_verifications" {
					t.Errorf("previewed %s %s", req.Method, req.Path)
				}
				sizes = append(sizes, len(req.Body.Addresses))
			}
			want := []int{1}
			if size > 1 {
				want = []int{20, 1}
			}
			if !slices.Equal(sizes, want) {
				t.Errorf("preview batch sizes = %v, want %v", sizes, want)
			}
		})
	}
}
