package policy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ErrHeadscaleFileMode reports that the control server runs the file policy mode.
// A write needs the database policy mode. hscontrol/types/config.go:54 of the Headscale
// source at tag v0.29.3 declares the two mode values as PolicyModeDB = "database" and
// PolicyModeFile = "file".
var ErrHeadscaleFileMode = errors.New(`the Headscale control server runs the file policy mode, and a policy write needs policy.mode: "database"`)

// ErrHeadscaleNoPolicyRoute reports that the control server exposes no policy route.
// A control server older than v0.29 does not serve /api/v1/policy.
var ErrHeadscaleNoPolicyRoute = errors.New("the Headscale control server exposes no policy route, and policy access needs Headscale v0.29 or later")

// headscaleFileModeMessage is the text of types.ErrPolicyUpdateIsDisabled, which
// hscontrol/types/policy.go:11 declares at tag v0.29.3. The REST bridge carries the text
// in the message field, and it answers with status 500, so the text is the only signal
// that names the policy mode.
const headscaleFileModeMessage = "update is disabled for modes other than 'database'"

// headscaleNoStoredPolicyMessage is the text that a read returns when the control server
// runs the database policy mode and holds no policy document. The REST bridge answers
// with status 500, so an empty policy reaches the client as an error status rather than
// as an empty document.
const headscaleNoStoredPolicyMessage = "acl policy not found"

// headscaleFileMode is the value of the field mode that a Headscale 0.30 read returns when
// the control server reads its policy from a file.
const headscaleFileMode = "file"

// errHeadscaleNoStoredPolicy reports that the control server holds no policy document.
// Read turns this error into an empty document, because no policy is a state of the
// control server and not a failure.
var errHeadscaleNoStoredPolicy = errors.New("the Headscale control server holds no policy document")

// headscaleMaxResponse limits a response body to 1 megabyte, which is the limit that the
// control API applies to a request body.
const headscaleMaxResponse = 1 << 20

const (
	headscalePolicyPath = "/api/v1/policy"
	headscaleCheckPath  = "/api/v1/policy/check"

	// headscaleV0PolicyPath and headscaleV0VersionPath belong to /api/headscale/v0, which
	// Headscale 0.30 adds. 0.30 deprecates /api/v1 and 0.33 removes it.
	headscaleV0PolicyPath  = "/api/headscale/v0/policy"
	headscaleV0VersionPath = "/api/headscale/v0/version"
)

// ErrHeadscaleETagUnsupported reports that the caller sent an ETag value to a control server
// that cannot honour it. Headscale 0.29 serves /api/v1 only, and /api/v1 holds no ETag.
// The client never drops the value silently, because a dropped If-Match turns a checked
// write into a blind one.
var ErrHeadscaleETagUnsupported = errors.New("the Headscale control server runs a version before 0.30, and it holds no ETag value for a policy write")

// HeadscaleClient reads, checks, and writes the policy document of one Headscale control
// server. Headscale exposes its gRPC service over a grpc-gateway REST bridge, so the
// client uses net/http alone.
//
// Headscale 0.30 and later serve /api/headscale/v0, with an ETag, If-Match, and a dry run.
// Headscale 0.29 serves /api/v1 alone. The client selects the API once per instance. The
// daemon builds one client per request, so the probe runs once per request.
type HeadscaleClient struct {
	address string
	apiKey  string
	http    *http.Client

	versionOnce sync.Once
	useV0       bool
	versionErr  error
}

// NewHeadscaleClient returns a client for the control server that address names.
// address is the value of headscale_address in the credential block, and apiKey is the
// value of headscale_api_key. The client keeps the trust store of the host, because
// version 1.0 adds no certificate override.
func NewHeadscaleClient(address, apiKey string) *HeadscaleClient {
	return &HeadscaleClient{
		address: strings.TrimRight(address, "/"),
		apiKey:  apiKey,
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

// v0 reports whether the control server serves /api/headscale/v0.
// A 0.30 server answers GET /api/headscale/v0/version with status 200 and the header
// Headscale-Version, which the v0 OpenAPI document marks as required on every answer. A
// 0.29 server answers 404, and that answer alone selects /api/v1. The probe sends the API
// key, because a 0.29 server checks the key before it looks for the route, and it answers
// 401 to a probe with no key. Any other status, such as 401, 403, or
// 500, hides the version, so v0 returns an error and never falls back silently. v0 returns
// the transport error unchanged when the request does not reach the control server.
func (c *HeadscaleClient) v0(ctx context.Context) (bool, error) {
	c.versionOnce.Do(func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.address+headscaleV0VersionPath, nil)
		if err != nil {
			c.versionErr = fmt.Errorf("failed to build the request for %s: %w", headscaleV0VersionPath, err)
			return
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		resp, err := c.http.Do(req)
		if err != nil {
			c.versionErr = err
			return
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, headscaleMaxResponse))
		switch {
		case resp.StatusCode == http.StatusNotFound:
			c.useV0 = false
		case resp.StatusCode == http.StatusOK && resp.Header.Get("Headscale-Version") != "":
			c.useV0 = true
		default:
			c.versionErr = fmt.Errorf("failed to detect the Headscale API version: %w", headscaleAPIError(headscaleV0VersionPath, data, resp.StatusCode))
		}
	})
	return c.useV0, c.versionErr
}

// Read returns the policy document of the control server and its ETag value.
// Read works in both policy modes. Headscale 0.30 states its policy mode, and Read then
// sets the field ReadOnly for the file policy mode. Headscale 0.29 states no mode. Read returns an empty document and no error when the
// control server holds no policy document. The ETag value is empty for Headscale 0.29.
// Read returns ErrHeadscaleNoPolicyRoute when the control server exposes no policy route,
// and it returns the transport error unchanged when the request does not reach the
// control server.
func (c *HeadscaleClient) Read(ctx context.Context) (TextDocument, error) {
	v0, err := c.v0(ctx)
	if err != nil {
		return TextDocument{}, err
	}
	path := headscalePolicyPath
	if v0 {
		path = headscaleV0PolicyPath
	}
	data, header, err := c.do(ctx, http.MethodGet, path, nil, "")
	if errors.Is(err, errHeadscaleNoStoredPolicy) {
		return TextDocument{}, nil
	}
	if err != nil {
		return TextDocument{}, err
	}
	var response struct {
		Policy string `json:"policy"`
		Mode   string `json:"mode"`
		Path   string `json:"path"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return TextDocument{}, fmt.Errorf("the answer of the Headscale control server to %s is not valid JSON", path)
	}
	document := TextDocument{Text: response.Policy, ETag: header.Get("ETag")}
	if response.Mode == headscaleFileMode {
		document.ReadOnly = fmt.Sprintf("%v. The control server reads the policy from %s", ErrHeadscaleFileMode, response.Path)
	}
	return document, nil
}

// Check sends document to the control server and stores nothing.
// Headscale 0.30 and later check through PUT /api/headscale/v0/policy?dryRun=true, and
// Headscale 0.29 checks through POST /api/v1/policy/check. The control server checks a
// document in both policy modes.
// The field Body of the result holds one problem per line. Check returns an error, and no
// result, when the control server checked nothing: it refused the API key, it limited the
// request rate, or it failed.
func (c *HeadscaleClient) Check(ctx context.Context, document string) (ValidateResult, error) {
	v0, err := c.v0(ctx)
	if err != nil {
		return ValidateResult{}, err
	}
	method, path := http.MethodPost, headscaleCheckPath
	if v0 {
		method, path = http.MethodPut, headscaleV0PolicyPath+"?dryRun=true"
	}
	_, _, err = c.do(ctx, method, path, document, "")
	var rejection *headscaleRejection
	if errors.As(err, &rejection) {
		return ValidateResult{Body: rejection.message, TestsFailed: rejection.testsFailed}, nil
	}
	if err != nil {
		return ValidateResult{}, err
	}
	return ValidateResult{Passed: true}, nil
}

// headscaleRejection reports that the control server checked the document and rejected it.
// message holds one problem per line. testsFailed is true when the control server took the
// document and an assertion of its tests failed.
type headscaleRejection struct {
	message     string
	testsFailed bool
}

func (e *headscaleRejection) Error() string {
	return "the Headscale control server rejected the document: " + e.message
}

// Write sends document to the policy route of the control server.
// etag is the ETag value of the read. A non-empty etag becomes the If-Match header, and a
// mismatch returns an error that wraps ErrPolicyConflict. An empty etag writes without a
// check. Write returns ErrHeadscaleETagUnsupported, and it sends nothing, when etag is
// non-empty and the control server runs Headscale 0.29.
// Write returns ErrHeadscaleFileMode when the control server runs the file policy mode,
// because a write succeeds only in the database policy mode. Write returns
// ErrHeadscaleNoPolicyRoute when the control server exposes no policy route.
func (c *HeadscaleClient) Write(ctx context.Context, document, etag string) (TextDocument, error) {
	v0, err := c.v0(ctx)
	if err != nil {
		return TextDocument{}, err
	}
	if !v0 {
		if etag != "" {
			return TextDocument{}, ErrHeadscaleETagUnsupported
		}
		_, _, err = c.do(ctx, http.MethodPut, headscalePolicyPath, document, "")
		if err != nil {
			return TextDocument{}, err
		}
		return TextDocument{Text: document}, nil
	}
	_, header, err := c.do(ctx, http.MethodPut, headscaleV0PolicyPath, document, etag)
	if err != nil {
		return TextDocument{}, err
	}
	return TextDocument{Text: document, ETag: header.Get("ETag")}, nil
}

// do sends one request and returns the response body and the response header.
// method and path name the request, and path may hold a query. document is the policy
// document of a request that carries a body, and it is nil for a request that carries
// none. ifMatch is the value of the If-Match header, and an empty value sends no header.
// do returns the error of the transport unchanged, so a TLS failure reaches the operator
// verbatim.
func (c *HeadscaleClient) do(ctx context.Context, method, path string, document any, ifMatch string) ([]byte, http.Header, error) {
	var body io.Reader
	if document != nil {
		encoded, err := json.Marshal(map[string]any{"policy": document})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to encode the policy document for %s: %w", path, err)
		}
		body = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.address+path, body)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to build the request for %s: %w", path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if document != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, headscaleMaxResponse))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read the answer of the Headscale control server to %s: %w", path, err)
	}

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil, ErrHeadscaleNoPolicyRoute
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if strings.HasPrefix(path, headscaleV0PolicyPath) {
			return nil, nil, headscaleV0Error(path, data, resp.StatusCode)
		}
		message := headscaleMessage(data, resp.StatusCode)
		// The check route answers status 400 for a document that it rejects, and status 500
		// for a failure of its own. Measured on Headscale v0.29.9 on 2026-12-26.
		if path == headscaleCheckPath && resp.StatusCode == http.StatusBadRequest {
			return nil, nil, &headscaleRejection{message: message, testsFailed: strings.HasPrefix(message, testsFailedMessage)}
		}
		if strings.Contains(message, headscaleFileModeMessage) {
			return nil, nil, ErrHeadscaleFileMode
		}
		if strings.Contains(message, headscaleNoStoredPolicyMessage) {
			return nil, nil, errHeadscaleNoStoredPolicy
		}
		return nil, nil, headscaleAPIError(path, data, resp.StatusCode)
	}
	return data, resp.Header, nil
}

// headscaleV0Error turns an error answer of /api/headscale/v0 into an error.
// The answer is a problem (RFC 9457) with a stable code. The code precondition_failed
// wraps ErrPolicyConflict, and the code policy_read_only returns ErrHeadscaleFileMode.
// The code policy_invalid returns a headscaleRejection that holds each problem with its
// line. Every other code returns an *APIError. No other field of the answer reaches the
// operator.
func headscaleV0Error(path string, data []byte, status int) error {
	var problem struct {
		Code    string `json:"code"`
		Detail  string `json:"detail"`
		Details struct {
			PolicyErrors []struct {
				Message string `json:"message"`
				Line    *int   `json:"line"`
			} `json:"policyErrors"`
			PolicyErrorCount int `json:"policyErrorCount"`
			FailedTests      []struct {
				Kind string `json:"kind"`
				Src  string `json:"src"`
				Dst  string `json:"dst"`
				Want string `json:"want"`
				Got  string `json:"got"`
				Line *int   `json:"line"`
			} `json:"failedTests"`
			FailedTestCount int `json:"failedTestCount"`
		} `json:"details"`
	}
	// An answer that is not JSON leaves every field empty, and the status then names the
	// failure.
	_ = json.Unmarshal(data, &problem)
	switch {
	case status == http.StatusPreconditionFailed || problem.Code == "precondition_failed":
		return fmt.Errorf("%w: %s", ErrPolicyConflict, problem.Detail)
	case problem.Code == "policy_read_only":
		return ErrHeadscaleFileMode
	case problem.Code != "policy_invalid":
		return headscaleAPIError(path, data, status)
	}

	var lines []string
	add := func(line *int, message string) {
		if line != nil {
			message = fmt.Sprintf("line %d: %s", *line, message)
		}
		lines = append(lines, message)
	}
	details := problem.Details
	for _, e := range details.PolicyErrors {
		add(e.Line, e.Message)
	}
	for _, f := range details.FailedTests {
		add(f.Line, fmt.Sprintf("the %s test from %s to %s wants %s and gets %s", f.Kind, f.Src, f.Dst, f.Want, f.Got))
	}
	// The control server limits each list, and it states the full count beside the list.
	if more := details.PolicyErrorCount + details.FailedTestCount - len(lines); more > 0 {
		add(nil, fmt.Sprintf("the control server found %d more", more))
	}
	if len(lines) == 0 {
		add(nil, headscaleMessage(data, status))
	}
	return &headscaleRejection{message: strings.Join(lines, "\n"), testsFailed: len(details.FailedTests) > 0}
}

// headscaleAPIError returns the *APIError of an answer that is not a success.
// The status 401 of that error marks a refused API key in the console.
func headscaleAPIError(path string, data []byte, status int) error {
	return &APIError{Operation: "the request to " + path, StatusCode: status, Message: headscaleMessage(data, status)}
}

// headscaleMessage returns the message of an error answer: the field message of the REST
// bridge, or the field detail of /api/headscale/v0.
// data is the response body and status is the HTTP status. headscaleMessage returns the
// text of the status when the body holds neither field, because a body of an unknown
// shape can hold a value that the operator must not see in a log line.
func headscaleMessage(data []byte, status int) string {
	var answer struct {
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	_ = json.Unmarshal(data, &answer)
	return cmp.Or(answer.Message, answer.Detail, http.StatusText(status))
}
