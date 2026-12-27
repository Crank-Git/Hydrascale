package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"hydrascale/internal/config"
	"hydrascale/internal/secrets"
)

// fakeHeadscaleV0 is a Headscale 0.30 control server. It serves /api/headscale/v0 and it
// records every request, so a test can show that the daemon never calls /api/v1.
// The shapes follow hscontrol/api/headscale/v0/policy.go at commit
// fe18c04eeecdd3caa017ce84e7df20cfa3d09166 of the Headscale source.
type fakeHeadscaleV0 struct {
	server *httptest.Server

	mu       sync.Mutex
	document string
	etag     string
	calls    []string
	ifMatch  string
	filePath string
}

func newFakeHeadscaleV0(t *testing.T, document, etag string) *fakeHeadscaleV0 {
	t.Helper()
	f := &fakeHeadscaleV0{document: document, etag: etag}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeHeadscaleV0) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	w.Header().Set("Headscale-Version", "0.30.0")
	switch {
	case r.URL.Path == "/api/headscale/v0/version":
		fmt.Fprint(w, `{"version":"0.30.0"}`)
	case r.URL.Path == "/api/headscale/v0/policy" && r.Method == http.MethodGet:
		w.Header().Set("ETag", f.etag)
		mode := "database"
		if f.filePath != "" {
			mode = "file"
		}
		body, _ := json.Marshal(map[string]any{"policy": f.document, "mode": mode, "path": f.filePath})
		w.Write(body)
	case r.URL.Path == "/api/headscale/v0/policy" && r.Method == http.MethodPut:
		dry := r.URL.Query().Get("dryRun") == "true"
		var in struct {
			Policy string `json:"policy"`
		}
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &in)
		if !dry {
			f.ifMatch = r.Header.Get("If-Match")
			if f.ifMatch != "" && f.ifMatch != f.etag {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusPreconditionFailed)
				fmt.Fprint(w, `{"status":412,"code":"precondition_failed","detail":"The policy changed since its ETag was read; nothing was written. Read it again."}`)
				return
			}
			f.document = in.Policy
			f.etag = `"v0-written"`
			w.Header().Set("ETag", f.etag)
		}
		body, _ := json.Marshal(map[string]any{"policy": in.Policy, "mode": "database", "path": ""})
		w.Write(body)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeHeadscaleV0) called(substring string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.Contains(c, substring) {
			return true
		}
	}
	return false
}

func TestGetOnePolicyStatesNoWriteWhenHeadscale030ReadsThePolicyFromAFile(t *testing.T) {
	headscale := newFakeHeadscaleV0(t, `{"acls":[]}`, `"v0-etag"`)
	headscale.filePath = "/etc/headscale/acl.hujson"
	fixture := startPolicyServer(t, "http://127.0.0.1:1",
		[]config.Tailnet{{ID: "beta", ControlURL: headscale.server.URL}},
		map[string]secrets.Tailnet{"beta": headscaleCredential(headscale.server.URL)})

	code, payload := callAccess(t, fixture.client, http.MethodGet, "/api/policy/beta", "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body %s", code, http.StatusOK, payload)
	}
	var got PolicyResponse
	decodePolicy(t, payload, &got)
	if got.WriteAvailable {
		t.Error("WriteAvailable is true, and the control server reads its policy from a file")
	}
	if !strings.Contains(got.Reason, headscale.filePath) {
		t.Errorf("Reason = %q, want the path of the policy file", got.Reason)
	}
}

func TestGetOnePolicyReturnsTheETagOfAHeadscale030ControlServer(t *testing.T) {
	headscale := newFakeHeadscaleV0(t, `{"acls":[]}`, `"v0-etag"`)
	fixture := startPolicyServer(t, "http://127.0.0.1:1",
		[]config.Tailnet{{ID: "beta", ControlURL: headscale.server.URL}},
		map[string]secrets.Tailnet{"beta": headscaleCredential(headscale.server.URL)})

	code, payload := callAccess(t, fixture.client, http.MethodGet, "/api/policy/beta", "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body %s", code, http.StatusOK, payload)
	}
	var got wirePolicy
	decodePolicy(t, payload, &got)
	if got.ETag != `"v0-etag"` {
		t.Errorf("etag = %q, want the ETag of the control server", got.ETag)
	}
}

func TestPutOnePolicyWritesThroughTheV0ApiOfAHeadscale030ControlServerWithIfMatch(t *testing.T) {
	headscale := newFakeHeadscaleV0(t, "{}", `"v0-etag"`)
	fixture := startPolicyServer(t, "http://127.0.0.1:1",
		[]config.Tailnet{{ID: "beta", ControlURL: headscale.server.URL}},
		map[string]secrets.Tailnet{"beta": headscaleCredential(headscale.server.URL)})

	code, payload := callAccess(t, fixture.client, http.MethodPut, "/api/policy/beta",
		`{"document":"{\"acls\":[]}","etag":"\"v0-etag\""}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body %s", code, http.StatusOK, payload)
	}
	var got wirePolicy
	decodePolicy(t, payload, &got)
	if got.ETag != `"v0-written"` {
		t.Errorf("etag = %q, want the ETag of the write answer", got.ETag)
	}
	headscale.mu.Lock()
	ifMatch := headscale.ifMatch
	headscale.mu.Unlock()
	if ifMatch != `"v0-etag"` {
		t.Errorf("If-Match = %q, want the ETag of the read", ifMatch)
	}
	if !headscale.called("PUT /api/headscale/v0/policy?dryRun=true") {
		t.Errorf("calls = %v, want the check to use the dry run", headscale.calls)
	}
	if headscale.called("/api/v1/") {
		t.Errorf("calls = %v, want no call to /api/v1", headscale.calls)
	}
}

func TestValidateUsesTheDryRunOfAHeadscale030ControlServer(t *testing.T) {
	headscale := newFakeHeadscaleV0(t, "{}", `"v0-etag"`)
	fixture := startPolicyServer(t, "http://127.0.0.1:1",
		[]config.Tailnet{{ID: "beta", ControlURL: headscale.server.URL}},
		map[string]secrets.Tailnet{"beta": headscaleCredential(headscale.server.URL)})

	code, payload := callAccess(t, fixture.client, http.MethodPost, "/api/policy/beta/validate", `{"document":"{}"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body %s", code, http.StatusOK, payload)
	}
	if !headscale.called("PUT /api/headscale/v0/policy?dryRun=true") || headscale.called("/api/v1/") {
		t.Errorf("calls = %v, want the dry run of v0 and no /api/v1 call", headscale.calls)
	}
}

func TestPutOnePolicyReturnsTheSameConflictForTailscaleAndForHeadscale030(t *testing.T) {
	tailscale := newFakeTailscale(t, "{}", `W/"abc123"`)
	tailscale.mu.Lock()
	tailscale.writeStatus = http.StatusPreconditionFailed
	tailscale.mu.Unlock()
	headscale := newFakeHeadscaleV0(t, "{}", `"current"`)
	fixture := startPolicyServer(t, tailscale.server.URL,
		[]config.Tailnet{{ID: "alpha"}, {ID: "beta", ControlURL: headscale.server.URL}},
		map[string]secrets.Tailnet{
			"alpha": tailscaleCredential(),
			"beta":  headscaleCredential(headscale.server.URL),
		})

	codeAlpha, payloadAlpha := callAccess(t, fixture.client, http.MethodPut, "/api/policy/alpha",
		`{"document":"{\"acls\":[]}","etag":"W/\"stale\""}`)
	codeBeta, payloadBeta := callAccess(t, fixture.client, http.MethodPut, "/api/policy/beta",
		`{"document":"{\"acls\":[]}","etag":"\"stale\""}`)
	if codeAlpha != http.StatusConflict || codeBeta != http.StatusConflict {
		t.Fatalf("statuses = %d and %d, want %d for both; bodies %s and %s",
			codeAlpha, codeBeta, http.StatusConflict, payloadAlpha, payloadBeta)
	}
	var alpha, beta wireError
	decodePolicy(t, payloadAlpha, &alpha)
	decodePolicy(t, payloadBeta, &beta)
	if alpha.Error != beta.Error {
		t.Errorf("the Tailscale message %q differs from the Headscale message %q", alpha.Error, beta.Error)
	}
}
