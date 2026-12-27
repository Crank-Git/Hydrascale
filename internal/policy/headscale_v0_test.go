package policy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeHeadscaleV0 is a control server of Headscale 0.30. It serves /api/headscale/v0 and
// it keeps /api/v1 only to record a call that the client must not make.
// The answers follow hscontrol/api/headscale/v0/policy.go at commit
// fe18c04eeecdd3caa017ce84e7df20cfa3d09166 of the Headscale source.
type fakeHeadscaleV0 struct {
	server *httptest.Server

	mu       sync.Mutex
	policy   string
	etag     string
	readOnly bool
	invalid  string
	calls    []string
	headers  []http.Header
	bodies   []string
}

func newFakeHeadscaleV0(t *testing.T, policy, etag string) (*fakeHeadscaleV0, *HeadscaleClient) {
	t.Helper()
	f := &fakeHeadscaleV0{policy: policy, etag: etag}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f, NewHeadscaleClient(f.server.URL, headscaleTestAPIKey)
}

func (f *fakeHeadscaleV0) problem(w http.ResponseWriter, status int, code, detail, details string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	if details == "" {
		details = "{}"
	}
	body, _ := json.Marshal(map[string]any{"status": status, "code": code, "detail": detail, "title": code, "type": "about:blank"})
	// The details object is spliced in as raw JSON.
	out := strings.TrimSuffix(string(body), "}") + `,"details":` + details + "}"
	io.WriteString(w, out)
}

func (f *fakeHeadscaleV0) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	f.headers = append(f.headers, r.Header.Clone())
	f.bodies = append(f.bodies, string(body))
	w.Header().Set("Headscale-Version", "0.30.0")

	switch {
	case r.URL.Path == "/api/headscale/v0/version":
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"version":"0.30.0"}`)
	case r.URL.Path == "/api/headscale/v0/policy" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", f.etag)
		out, _ := json.Marshal(map[string]any{"policy": f.policy, "updated": nil, "mode": "database", "path": ""})
		w.Write(out)
	case r.URL.Path == "/api/headscale/v0/policy" && r.Method == http.MethodPut:
		var in struct {
			Policy string `json:"policy"`
		}
		json.Unmarshal(body, &in)
		dry := r.URL.Query().Get("dryRun") == "true"
		if f.invalid != "" {
			f.problem(w, http.StatusUnprocessableEntity, "policy_invalid", "The policy is not valid. Nothing was changed.",
				`{"policyErrors":[{"message":`+jsonString(f.invalid)+`,"line":3,"column":5}],"policyErrorCount":1,"failedTests":[],"failedTestCount":0,"testsNotRun":0}`)
			return
		}
		if f.readOnly && !dry {
			f.problem(w, http.StatusConflict, "policy_read_only", "The policy is read from /etc/headscale/acl.hujson. Edit that file.", "")
			return
		}
		if match := r.Header.Get("If-Match"); !dry && match != "" && match != "*" && match != f.etag {
			f.problem(w, http.StatusPreconditionFailed, "precondition_failed",
				"The policy changed since its ETag was read; nothing was written. Read it again.", "")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if !dry {
			f.policy = in.Policy
			f.etag = `"` + "written" + `"`
			w.Header().Set("ETag", f.etag)
		}
		out, _ := json.Marshal(map[string]any{"policy": in.Policy, "updated": nil, "mode": "database", "path": ""})
		w.Write(out)
	default:
		w.Header().Del("Headscale-Version")
		f.problem(w, http.StatusNotFound, "not_found", "No such path.", "")
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (f *fakeHeadscaleV0) called(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.Contains(c, prefix) {
			return true
		}
	}
	return false
}

func TestHeadscaleRead_reads_the_policy_and_the_etag_through_the_v0_api_of_a_030_server(t *testing.T) {
	f, client := newFakeHeadscaleV0(t, headscaleTestDocument, `"abc"`)

	read, err := client.Read(context.Background())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if read.Text != headscaleTestDocument {
		t.Errorf("Read returned %q, want %q", read.Text, headscaleTestDocument)
	}
	if read.ETag != `"abc"` {
		t.Errorf("ETag = %q, want the ETag header of the answer", read.ETag)
	}
	if !f.called("GET /api/headscale/v0/policy") {
		t.Errorf("calls = %v, want a read of /api/headscale/v0/policy", f.calls)
	}
	if f.called("/api/v1/") {
		t.Errorf("calls = %v, want no call to the deprecated /api/v1", f.calls)
	}
}

func TestHeadscaleWrite_sends_if_match_through_the_v0_api_of_a_030_server(t *testing.T) {
	f, client := newFakeHeadscaleV0(t, "{}", `"abc"`)

	written, err := client.Write(context.Background(), headscaleTestDocument, `"abc"`)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if written.ETag != `"written"` {
		t.Errorf("ETag = %q, want the ETag of the write answer", written.ETag)
	}
	if !f.called("PUT /api/headscale/v0/policy") {
		t.Fatalf("calls = %v, want a PUT of /api/headscale/v0/policy", f.calls)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	last := len(f.calls) - 1
	if got := f.headers[last].Get("If-Match"); got != `"abc"` {
		t.Errorf("If-Match = %q, want the ETag of the read", got)
	}
	if got := f.headers[last].Get("Authorization"); got != "Bearer "+headscaleTestAPIKey {
		t.Errorf("Authorization = %q, want the bearer token", got)
	}
	var sent struct {
		Policy string `json:"policy"`
	}
	if err := json.Unmarshal([]byte(f.bodies[last]), &sent); err != nil || sent.Policy != headscaleTestDocument {
		t.Errorf("request body = %q, want the document in the policy field", f.bodies[last])
	}
}

func TestHeadscaleWrite_returns_the_conflict_error_of_the_tailscale_client_for_http_412(t *testing.T) {
	_, client := newFakeHeadscaleV0(t, "{}", `"current"`)

	_, err := client.Write(context.Background(), headscaleTestDocument, `"stale"`)
	if !errors.Is(err, ErrPolicyConflict) {
		t.Fatalf("Write returned %v, want an error that wraps ErrPolicyConflict", err)
	}
}

func TestHeadscaleWrite_returns_the_file_mode_error_for_a_read_only_v0_policy(t *testing.T) {
	f, client := newFakeHeadscaleV0(t, "{}", `"abc"`)
	f.readOnly = true

	_, err := client.Write(context.Background(), headscaleTestDocument, "")
	if !errors.Is(err, ErrHeadscaleFileMode) {
		t.Fatalf("Write returned %v, want ErrHeadscaleFileMode", err)
	}
}

func TestHeadscaleCheck_uses_the_dry_run_of_the_v0_api_and_not_the_v1_check_route(t *testing.T) {
	f, client := newFakeHeadscaleV0(t, "{}", `"abc"`)

	if _, err := client.Check(context.Background(), headscaleTestDocument); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !f.called("PUT /api/headscale/v0/policy?dryRun=true") {
		t.Errorf("calls = %v, want PUT /api/headscale/v0/policy?dryRun=true", f.calls)
	}
	if f.called("/api/v1/") {
		t.Errorf("calls = %v, want no call to /api/v1/policy/check", f.calls)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.policy != "{}" {
		t.Errorf("the dry run stored %q, want no change", f.policy)
	}
	if got := f.headers[len(f.calls)-1].Get("If-Match"); got != "" {
		t.Errorf("If-Match = %q, want none on a dry run", got)
	}
}

func TestHeadscaleCheck_returns_the_problems_and_their_lines_of_a_rejected_v0_policy(t *testing.T) {
	f, client := newFakeHeadscaleV0(t, "{}", `"abc"`)
	f.invalid = `unknown field "acl"`

	result, err := client.Check(context.Background(), headscaleTestDocument)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if want := `line 3: unknown field "acl"`; result.Passed || result.TestsFailed || result.Body != want {
		t.Errorf("result = %+v, want the document error %q", result, want)
	}
}

// problemServer is a Headscale 0.30 control server that answers every policy request with
// one problem.
func problemServer(t *testing.T, status int, body string) *HeadscaleClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Headscale-Version", "0.30.0")
		if r.URL.Path != "/api/headscale/v0/version" {
			w.WriteHeader(status)
			io.WriteString(w, body)
		}
	}))
	t.Cleanup(server.Close)
	return NewHeadscaleClient(server.URL, headscaleTestAPIKey)
}

func TestHeadscaleCheck_returns_one_line_for_each_problem_and_the_count_of_the_rest(t *testing.T) {
	client := problemServer(t, http.StatusUnprocessableEntity, `{"code":"policy_invalid","detail":"The policy is not valid. Nothing was changed.",
		"details":{"policyErrorCount":5,"policyErrors":[{"message":"first","line":2,"column":1},{"message":"second","line":null,"column":null}],"failedTests":[],"failedTestCount":0}}`)

	result, err := client.Check(context.Background(), headscaleTestDocument)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if want := "line 2: first\nsecond\nthe control server found 3 more"; result.Body != want {
		t.Errorf("Body = %q, want %q", result.Body, want)
	}
}

func TestHeadscaleCheck_states_a_failed_v0_test_with_its_line(t *testing.T) {
	// The answer of Headscale v0.30.0-beta.1 for one failed assertion, measured on 2026-12-26.
	client := problemServer(t, http.StatusUnprocessableEntity, `{"code":"policy_invalid","detail":"The policy is not valid. Nothing was changed.",
		"details":{"failedTestCount":1,"failedTests":[{"kind":"acl","index":0,"src":"100.64.0.7","dst":"100.64.0.9:80","user":null,"want":"accept","got":"deny","line":3,"column":1}],"policyErrorCount":0,"policyErrors":[],"testsNotRun":0}}`)

	result, err := client.Check(context.Background(), headscaleTestDocument)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if want := "line 3: the acl test from 100.64.0.7 to 100.64.0.9:80 wants accept and gets deny"; !result.TestsFailed || result.Body != want {
		t.Errorf("result = %+v, want the failed test %q", result, want)
	}
}

func TestHeadscaleCheck_returns_an_api_error_when_the_v0_api_checked_nothing(t *testing.T) {
	cases := map[int]string{
		http.StatusUnauthorized:       "unauthorized",
		http.StatusTooManyRequests:    "rate_limited",
		http.StatusServiceUnavailable: "unhealthy",
	}
	for status, code := range cases {
		t.Run(code, func(t *testing.T) {
			client := problemServer(t, status, `{"code":"`+code+`","detail":"The reason.","details":{}}`)

			result, err := client.Check(context.Background(), headscaleTestDocument)
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("Check returned %+v and %v, want an *APIError", result, err)
			}
			if apiErr.StatusCode != status || apiErr.Message != "The reason." {
				t.Errorf("the error holds status %d and message %q, want %d and the detail", apiErr.StatusCode, apiErr.Message, status)
			}
		})
	}
}

func TestHeadscaleRead_states_the_file_policy_mode_and_the_path_of_the_file(t *testing.T) {
	client := problemServer(t, http.StatusOK, `{"policy":"{}","updated":null,"mode":"file","path":"/etc/headscale/acl.hujson"}`)

	read, err := client.Read(context.Background())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if read.Text != "{}" {
		t.Errorf("Text = %q, want the document", read.Text)
	}
	for _, want := range []string{`policy.mode: "database"`, "/etc/headscale/acl.hujson"} {
		if !strings.Contains(read.ReadOnly, want) {
			t.Errorf("ReadOnly = %q, want it to hold %q", read.ReadOnly, want)
		}
	}
}

func TestHeadscaleWrite_rejects_an_etag_for_a_029_server_and_sends_no_write(t *testing.T) {
	var puts int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			puts++
		}
		if r.URL.Path != "/api/v1/policy" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(w, `{"policy":"{}"}`)
	}))
	t.Cleanup(server.Close)
	client := NewHeadscaleClient(server.URL, headscaleTestAPIKey)

	_, err := client.Write(context.Background(), headscaleTestDocument, `"abc"`)
	if !errors.Is(err, ErrHeadscaleETagUnsupported) {
		t.Fatalf("Write returned %v, want ErrHeadscaleETagUnsupported", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if puts != 0 {
		t.Errorf("the client sent %d writes, want none", puts)
	}
}

func TestHeadscaleRead_falls_back_to_the_v1_api_when_the_version_route_is_missing(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/api/v1/policy" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(w, `{"policy":"{}"}`)
	}))
	t.Cleanup(server.Close)
	client := NewHeadscaleClient(server.URL, headscaleTestAPIKey)

	read, err := client.Read(context.Background())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if read.ETag != "" {
		t.Errorf("ETag = %q, want none from a 0.29 server", read.ETag)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) == 0 || paths[len(paths)-1] != "/api/v1/policy" {
		t.Errorf("paths = %v, want the read through /api/v1/policy", paths)
	}
}

// versionProbeServer answers the version probe with the status that the test names and it
// records every other request, so a test can show that no policy request followed.
func versionProbeServer(t *testing.T, status int) (*HeadscaleClient, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var others []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/api/headscale/v0/version" {
			w.WriteHeader(status)
			return
		}
		others = append(others, r.Method+" "+r.URL.RequestURI())
		io.WriteString(w, `{"policy":"{}"}`)
	}))
	t.Cleanup(server.Close)
	return NewHeadscaleClient(server.URL, headscaleTestAPIKey), &others
}

func TestHeadscale_returns_an_error_and_sends_no_policy_request_when_the_version_probe_is_refused_or_fails(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			client, others := versionProbeServer(t, status)

			if _, err := client.Write(context.Background(), headscaleTestDocument, ""); err == nil {
				t.Fatalf("Write returned no error for a version probe that answers %d", status)
			}
			if _, err := client.Read(context.Background()); err == nil {
				t.Errorf("Read returned no error for a version probe that answers %d", status)
			}
			if len(*others) != 0 {
				t.Errorf("the client sent %v after a failed version probe, want no request", *others)
			}
		})
	}
}

func TestHeadscale_selects_the_v1_api_when_the_version_probe_answers_404(t *testing.T) {
	client, others := versionProbeServer(t, http.StatusNotFound)

	if _, err := client.Read(context.Background()); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(*others) != 1 || (*others)[0] != "GET /api/v1/policy" {
		t.Errorf("requests = %v, want one GET /api/v1/policy", *others)
	}
}
