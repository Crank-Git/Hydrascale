// Package api provides the Unix socket HTTP API for Hydrascale.
package api

import (
	"encoding/json"
	"time"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/policy"
	"hydrascale/internal/reconciler"
	"hydrascale/internal/session"
)

// DefaultSocketPath is the default Unix socket path for the API server.
const DefaultSocketPath = "/var/lib/hydrascale/api.sock"

// StatusResponse is the JSON response for GET /api/status.
type StatusResponse struct {
	Desired       map[string]config.Tailnet           `json:"desired"`
	Actual        map[string]*reconciler.TailnetState `json:"actual"`
	ErrorStates   map[string]bool                     `json:"error_states"`
	PausedStates  map[string]bool                     `json:"paused_states"`
	FailureCounts map[string]int                      `json:"failure_counts"`
	LastErrors    map[string]string                   `json:"last_errors"`
	ServerVersion string                              `json:"server_version,omitempty"`
	Access        *AccessStatus                       `json:"access,omitempty"`

	// The settings view of the console shows these three values, and the console shows no
	// invented data, so the daemon reports the paths that it holds. ConsoleAddress is an
	// empty string for a daemon that opened no console listener.
	ConfigPath     string `json:"config_path,omitempty"`
	SocketPath     string `json:"socket_path,omitempty"`
	ConsoleAddress string `json:"console_address,omitempty"`
}

// AccessStatus is the access field of GET /api/status. It holds the mode that the daemon
// applies the local rule set in, the count of rules, and the position of the jump rule.
// JumpPosition is the position of the jump rule into HYDRASCALE-FWD in the FORWARD chain,
// as the last tick measured it. It counts from 1. It is 0 before the first tick, and for a
// FORWARD chain that held no jump rule on the last tick. It is null with the backend
// nftables, because the table of the daemon holds no jump rule.
type AccessStatus struct {
	Mode         string `json:"mode"`
	Rules        int    `json:"rules"`
	JumpPosition *int   `json:"jump_position"`
	// Backend is the firewall backend that the daemon read at start: iptables or nftables.
	Backend string `json:"backend"`
}

// AccessNode is one endpoint of the local rule model. Kind holds tailnet, host, or
// internet. Peers and Veth carry a value for a tailnet only.
type AccessNode struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Peers int    `json:"peers,omitempty"`
	Veth  string `json:"veth,omitempty"`
}

// AccessRequest is the request body of PUT /api/access. It replaces the whole rule set.
type AccessRequest struct {
	Mode  string        `json:"mode"`
	Rules []access.Rule `json:"rules"`
}

// AccessResponse is the JSON response for GET /api/access and for PUT /api/access.
// Rules is never null, because the console reads the field as a list.
// ActivePaths holds one entry for each tailnet that carries an active session to the
// host. The console reads it for the warning of FR-editor-28, and it is never null.
type AccessResponse struct {
	Mode        string         `json:"mode"`
	Rules       []access.Rule  `json:"rules"`
	Nodes       []AccessNode   `json:"nodes"`
	ActivePaths []session.Path `json:"active_paths"`
}

// PolicyTailnet is one row of GET /api/policy. It states the control server kind, the
// credential state, and the write availability of one tailnet. Reason names the
// credential that the tailnet needs, and it is empty when the tailnet holds one.
// The row holds no credential value, which FR-policy-4 requires.
type PolicyTailnet struct {
	ID                string `json:"id"`
	Kind              string `json:"kind"`
	CredentialPresent bool   `json:"credential_present"`
	WriteAvailable    bool   `json:"write_available"`
	// CredentialState carries one of CredentialAbsent, CredentialRejected, and
	// CredentialUsable. CredentialPresent and WriteAvailable state the presence of a
	// credential, which FR-policy-5 and FR-policy-11 require, and a credential that exists
	// and works for no request holds both of those the same way a working one does.
	// See issue #276.
	CredentialState string `json:"credential_state"`
	Reason          string `json:"reason,omitempty"`
}

// PolicyListResponse is the JSON response for GET /api/policy.
// Tailnets is never null, because the console reads the field as a list.
type PolicyListResponse struct {
	Tailnets []PolicyTailnet `json:"tailnets"`
}

// PolicyResponse is the JSON response for GET /api/policy/{id} and for
// PUT /api/policy/{id}. Document holds the policy as text, because the document is
// huJSON and the daemon parses it never. ETag carries a value for a Tailscale tailnet
// and for a Headscale tailnet on 0.30 or later. Reason states why no write is available,
// and it is empty when WriteAvailable is true.
type PolicyResponse struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Document       string `json:"document"`
	ETag           string `json:"etag,omitempty"`
	WriteAvailable bool   `json:"write_available"`
	Reason         string `json:"reason,omitempty"`
}

// PolicyWriteRequest is the request body of PUT /api/policy/{id}.
// ETag carries the value of the read, which the daemon sends as If-Match to a Tailscale
// control server or to a Headscale control server on 0.30 or later. See FR-policy-17.
type PolicyWriteRequest struct {
	Document string `json:"document"`
	ETag     string `json:"etag,omitempty"`
}

// PolicyValidateRequest is the request body of POST /api/policy/{id}/validate.
type PolicyValidateRequest struct {
	Document string `json:"document"`
}

// PolicyValidateResponse is the JSON response for POST /api/policy/{id}/validate.
// Result holds the answer of a Tailscale control server verbatim, and it holds one problem
// per line for a Headscale control server. The console shows each error with its line
// number. See FR-policy-26.
// TestsFailed is true when an assertion of the tests section failed, and false when the
// control server refused the document itself. The console states a different reason for
// each, per FR-vadv-16.
// Warning is true when the control server accepted the document and it stated a warning.
// Passed is also true then, and the console keeps Push available, per FR-vadv-18. A
// Headscale control server states no warning, therefore that path leaves this field false.
type PolicyValidateResponse struct {
	Passed      bool   `json:"passed"`
	Result      string `json:"result,omitempty"`
	TestsFailed bool   `json:"tests_failed,omitempty"`
	Warning     bool   `json:"warning,omitempty"`
}

// PolicyCredentialsRequest is the request body of PUT /api/policy/{id}/credentials.
// The daemon writes these values into the secrets file and it returns none of them.
type PolicyCredentialsRequest struct {
	TailscaleOAuthClientID     string `json:"tailscale_oauth_client_id,omitempty"`
	TailscaleOAuthClientSecret string `json:"tailscale_oauth_client_secret,omitempty"`
	HeadscaleAPIKey            string `json:"headscale_api_key,omitempty"`
	HeadscaleAddress           string `json:"headscale_address,omitempty"`
}

// PolicySectionsRequest is the request body of POST /api/policy/{id}/sections.
type PolicySectionsRequest struct {
	Document string `json:"document"`
}

// PolicySectionsResponse is the JSON response for POST /api/policy/{id}/sections. Each
// field holds one section that features/11-policy-document-model.md FR-model-2 names.
// A section absent from the document is an empty map or an empty list, never null, per
// FR-model-6. OpaqueKeys names every top-level key of the document that FR-model-2 does
// not resolve, per FR-vacl-18.
//
// An entry of a list-shaped section is the raw JSON of the document. The console sends a
// changed entry back whole, so a field that the daemon does not name must reach it. A
// posture is raw for the same reason: it is a list of assertions, or an object that holds
// that list beside other fields.
//
// SectionKeys names every top-level key that FR-model-2 resolves and the document holds,
// in the order of sectionNames. An empty section and an absent section decode into the
// same empty map or empty list. SectionKeys alone separates the two.
// FR-vadv-11 needs that separation. It disables Push while a Headscale document holds a
// postures key, whether or not the key holds an entry.
type PolicySectionsResponse struct {
	Groups        map[string][]string        `json:"groups"`
	Hosts         map[string]string          `json:"hosts"`
	TagOwners     map[string][]string        `json:"tagOwners"`
	IPSets        map[string][]string        `json:"ipsets"`
	ACLs          []json.RawMessage          `json:"acls"`
	Grants        []json.RawMessage          `json:"grants"`
	SSH           []json.RawMessage          `json:"ssh"`
	AutoApprovers policy.AutoApprovers       `json:"autoApprovers"`
	NodeAttrs     []json.RawMessage          `json:"nodeAttrs"`
	Postures      map[string]json.RawMessage `json:"postures"`
	Tests         []json.RawMessage          `json:"tests"`
	SSHTests      []json.RawMessage          `json:"sshTests"`
	OpaqueKeys    []string                   `json:"opaque_keys"`
	SectionKeys   []string                   `json:"section_keys"`
}

// PolicySectionsEditRequest is the request body of POST /api/policy/{id}/sections/edit.
//
// Op holds "add", "replace", "remove", or "rename". A list-shaped section (`acls`,
// `grants`, `ssh`, `nodeAttrs`, `tests`, `sshTests`) addresses its entry by
// Index, which "add" omits and "replace"/"remove" require. A map-shaped section
// (`groups`, `hosts`, `tagOwners`, `ipsets`, `postures`) addresses its entry by Key, which
// every op requires; "rename" also requires NewKey and carries no Entry. Entry is required
// for "add" and "replace", and it is omitted for "remove" and "rename".
//
// The section "autoApprovers.routes" addresses one route by Key, the route's CIDR, and
// it takes "add", "replace", or "remove"; it takes no "rename". The section
// "autoApprovers.exitNode" carries no Key: "replace" alone replaces the whole approver
// list, and an empty Entry list clears it. Neither section is a top-level key of the
// document, per docs/specs/features/13-visual-policy-advanced.md's Interfaces section.
type PolicySectionsEditRequest struct {
	Document string          `json:"document"`
	Section  string          `json:"section"`
	Op       string          `json:"op"`
	Index    *int            `json:"index,omitempty"`
	Key      string          `json:"key,omitempty"`
	NewKey   string          `json:"new_key,omitempty"`
	Entry    json.RawMessage `json:"entry,omitempty"`
}

// PolicySectionsEditResponse is the JSON response for POST /api/policy/{id}/sections/edit.
type PolicySectionsEditResponse struct {
	Document string `json:"document"`
}

// EventsResponse is the JSON response for GET /api/events.
type EventsResponse struct {
	Events []reconciler.Event `json:"events"`
}

// ErrorResponse is the JSON body that a route returns when it refuses a request.
type ErrorResponse struct {
	Error string `json:"error"`
}

// ReconcileResponse is the JSON response for POST /api/reconcile.
type ReconcileResponse struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

// TailnetRequest is the request body for tailnet management endpoints.
type TailnetRequest struct {
	ID         string `json:"id"`
	AuthKey    string `json:"auth_key,omitempty"`
	ExitNode   string `json:"exit_node,omitempty"`
	ControlURL string `json:"control_url,omitempty"`
	HostAccess *bool  `json:"host_access,omitempty"`
}

// DNSConfigRequest is the request body for POST /api/config/dns.
type DNSConfigRequest struct {
	Mode        string `json:"mode"`
	BindAddress string `json:"bind_address,omitempty"`
}

// RedactedTailnet is a Tailnet with the auth key hidden.
type RedactedTailnet struct {
	ID         string `json:"id"`
	ExitNode   string `json:"exit_node,omitempty"`
	AuthKey    string `json:"auth_key,omitempty"`
	HostAccess *bool  `json:"host_access,omitempty"`
}

// RedactedConfig mirrors config.Config but with auth keys redacted.
type RedactedConfig struct {
	Version  int               `json:"version"`
	Tailnets []RedactedTailnet `json:"tailnets"`
	Resolver interface{}       `json:"resolver"`
}

// ConfigResponse is the JSON response for GET /api/config.
type ConfigResponse struct {
	Config RedactedConfig `json:"config"`
}

// DNSNamespaceState is the DNS protection state of one namespace.
type DNSNamespaceState struct {
	ID        string `json:"id"`
	Protected bool   `json:"protected"`
	Error     string `json:"error"`
}

// DNSResponse is the JSON response for GET /api/dns.
// Every field is explicit, because an embedded configuration struct returns the auth key
// of a tailnet to the client. HostResolvChangedAt holds an RFC 3339 time, and it holds an
// empty string when the daemon observes no change to the host resolv.conf file.
// AllowUnprotected holds the configuration key dns.allow_unprotected. An unprotected
// namespace is an error state only when the key is false, therefore a reader cannot state
// the state from Protected alone.
type DNSResponse struct {
	BindAddress         string              `json:"bind_address"`
	Mode                string              `json:"mode"`
	Upstreams           []string            `json:"upstreams"`
	AllowUnprotected    bool                `json:"allow_unprotected"`
	HostResolvPath      string              `json:"host_resolv_path"`
	HostResolvSHA256    string              `json:"host_resolv_sha256"`
	HostResolvChangedAt string              `json:"host_resolv_changed_at"`
	Namespaces          []DNSNamespaceState `json:"namespaces"`
	// SplitDNS holds the split DNS domains that the host holds for each tailnet, and the
	// conflict of each. It is never null, because the console reads the field as a list.
	SplitDNS []SplitDNSEntry `json:"split_dns"`
}

// SplitDNSEntry is the split DNS state of one tailnet: the domains that the host holds
// for it, and the conflict that removed a domain from it. Conflict names the two
// tailnets, and it is empty when the tailnet holds no conflict.
type SplitDNSEntry struct {
	Tailnet  string   `json:"tailnet"`
	Domains  []string `json:"domains"`
	Conflict string   `json:"conflict"`
}

// PeerInfo is a single peer within a tailnet, derived from tailscale status --json.
type PeerInfo struct {
	HostName     string    `json:"host_name"`
	DNSName      string    `json:"dns_name,omitempty"`
	OS           string    `json:"os,omitempty"`
	TailscaleIPs []string  `json:"tailscale_ips,omitempty"`
	AllowedIPs   []string  `json:"allowed_ips,omitempty"`
	Online       bool      `json:"online"`
	LastSeen     time.Time `json:"last_seen,omitempty"`
}

// ServiceInfo is one Tailscale service that a tailnet advertises.
//
// A service holds no peer entry in the status, so it reaches the daemon through the
// capability map of the node that collects its endpoints. Name holds the name that the
// control server reported, which carries the prefix `svc:`. HostName holds the name that this
// host gives the service, which is the name in the managed block of the hosts file and the
// name that the alias zone answers for. Addrs holds every address that the service answers
// on, and Ports holds entries of the form `tcp:443`.
type ServiceInfo struct {
	Name string `json:"name"`
	// HostName is empty when the name of the service holds no DNS label, or when another
	// service of the tailnet holds the same host name. The daemon writes no hosts record and
	// no resolver record for such a service.
	HostName string   `json:"host_name,omitempty"`
	Addrs    []string `json:"addrs,omitempty"`
	Ports    []string `json:"ports,omitempty"`
}

// TailnetDetailResponse is the JSON response for GET /api/tailnet/{id}/detail.
// It contains live data fetched from inside the tailnet's network namespace.
// Config fields (ExitNode, HostAccess) and reconciler route state are NOT included
// here — clients assemble those from GET /api/status and GET /api/config.
// Error is set (with HTTP 200) when the live fetch fails; clients render it inline.
// BackendState holds the state word of tailscaled, and LoginURL holds the address that
// authorizes a node that is not logged in. The console shows a warning dot and the login
// URL for that node, therefore it reads both from the daemon.
type TailnetDetailResponse struct {
	TailscaleIPs   []string      `json:"tailscale_ips"`
	MagicDNSName   string        `json:"magic_dns_name,omitempty"`
	MagicDNSSuffix string        `json:"magic_dns_suffix,omitempty"`
	PeerCount      int           `json:"peer_count"`
	OnlinePeers    int           `json:"online_peers"`
	Peers          []PeerInfo    `json:"peers,omitempty"`
	Services       []ServiceInfo `json:"services,omitempty"`
	BackendState   string        `json:"backend_state,omitempty"`
	LoginURL       string        `json:"login_url,omitempty"`
	FetchedAt      time.Time     `json:"fetched_at"`
	Error          string        `json:"error,omitempty"`
}

// TailnetRemovalPlanResponse is the JSON response for GET /api/tailnet/{id}/removal-plan.
// It states what the removal of one tailnet does on this host, so that the console dialog
// of FR-console-29 names every command and repeats no rule of the daemon. The route reads
// state and it runs no command.
type TailnetRemovalPlanResponse struct {
	ID        string   `json:"id"`
	Namespace string   `json:"namespace"`
	HostVeth  string   `json:"host_veth"`
	StateDir  string   `json:"state_dir"`
	RuleCount int      `json:"rule_count"`
	Commands  []string `json:"commands"`
}
