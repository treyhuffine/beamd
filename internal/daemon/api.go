// Package daemon implements the local HTTP API the beamd agent
// exposes over a unix domain socket (PRD §10).
package daemon

// OpenRequest is the body of POST /open.
type OpenRequest struct {
	Port int    `json:"port"`
	Name string `json:"name,omitempty"`
	// Host is the loopback address the app is on, when the caller found out.
	Host string `json:"host,omitempty"`
	// Scope is the org the CLI resolved for this open (flag/project/account).
	// The agent's session is pinned to ONE scope at spawn; if this doesn't
	// match, the agent must refuse rather than silently register the tunnel in
	// whatever org it happens to be connected to. Empty = no pin, accept.
	Scope string `json:"scope,omitempty"`
}

// OpenResponse is the success response from POST /open. It carries the
// full resolved identity of the tunnel so a caller can build URLs or
// reconcile state without re-deriving anything.
type OpenResponse struct {
	URL        string `json:"url"`
	Name       string `json:"name"`
	Port       int    `json:"port"`
	Slug       string `json:"slug"`
	BaseDomain string `json:"baseDomain"`
	// LatestVersion is the newest beamd the edge knows of, "" if it doesn't say.
	LatestVersion string `json:"latestVersion,omitempty"`
	// Notice is what the edge wants the user to know, such as that their data
	// runs low.
	Notice string `json:"notice,omitempty"`
}

// CloseRequest is the body of POST /close.
type CloseRequest struct {
	Name string `json:"name"`
}

// CloseResponse is the success response from POST /close. Removed reports
// whether a tunnel by that name was actually present (false = nothing to
// remove; the call is still a success).
type CloseResponse struct {
	Removed bool `json:"removed"`
}

// ListItem describes one active (or intended) tunnel.
type ListItem struct {
	Name    string `json:"name"`
	Port    int    `json:"port"`
	URL     string `json:"url"`
	Healthy bool   `json:"healthy"`
	// Host is the loopback address the app is on, left out when it isn't known.
	Host string `json:"host,omitempty"`
	// Foreground is true for a tunnel held by `beamd open` or `beamd run` in
	// its own process, and left out for the agent's detached tunnels.
	Foreground bool `json:"foreground,omitempty"`
	// Slug is the organization a foreground tunnel is in.
	Slug string `json:"slug,omitempty"`
}

// HealthzResponse is what GET /healthz returns.
type HealthzResponse struct {
	Status string `json:"status"`
	// Version is the agent's own version. It is empty before 0.0.14.
	Version             string `json:"version,omitempty"`
	Slug                string `json:"slug"`
	Healthy             bool   `json:"healthy"`
	Transport           string `json:"transport,omitempty"`
	ConfiguredTransport string `json:"configuredTransport"`
	FallbackCount       uint64 `json:"fallbackCount"`
	LastFallbackReason  string `json:"lastFallbackReason,omitempty"`
	ReconnectCount      uint64 `json:"reconnectCount"`
	LastCloseReason     string `json:"lastCloseReason,omitempty"`
	// AccessProblem explains why the edge refuses the agent's credentials, and
	// is empty while they are good.
	AccessProblem string `json:"accessProblem,omitempty"`
	// LatestVersion is what the edge said when it last opened a tunnel.
	LatestVersion string `json:"latestVersion,omitempty"`
	// Notice is what the edge wants the user to know now.
	Notice string `json:"notice,omitempty"`
}

// ErrorResponse is returned for HTTP errors with structured detail.
type ErrorResponse struct {
	Error string `json:"error"`
}
