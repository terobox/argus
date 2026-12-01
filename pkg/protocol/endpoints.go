package protocol

// IngestPath is the agent's sample-ingest endpoint on the server. The agent and
// server share this constant so the route cannot drift out of sync.
const IngestPath = "/api/v1/report"

// HostPath is the agent's host-info ingest endpoint.
const HostPath = "/api/v1/host"

// NodeTokenHeader is the request header carrying the agent's node token. The
// server compares the plaintext token against a stored SHA-256 hash.
const NodeTokenHeader = "X-Node-Token"

// Admin API endpoints used by the web UI. The agent does not call these; they
// are shared constants so the server's routes and the web UI cannot drift out
// of sync.
const (
	LoginPath  = "/api/v1/auth/login"
	LogoutPath = "/api/v1/auth/logout"
	// PasswordPath changes the signed-in admin's password.
	PasswordPath = "/api/v1/auth/password"
	MePath     = "/api/v1/auth/me"
	NodesPath  = "/api/v1/nodes"

	// SetupPath creates the first admin when the database has none, and
	// SetupStatusPath reports whether that is still possible. Both are public
	// because they must work before any account exists.
	SetupPath       = "/api/v1/setup"
	SetupStatusPath = "/api/v1/setup/status"

	// NodeDetailPath is the mux pattern for a single node's detail (host info);
	// {node_id} is a path value.
	NodeDetailPath = "/api/v1/nodes/{node_id}"

	// NodeTokenPath rotates a node's token and returns the new one; {node_id}
	// is a path value. Only the hash is stored, so this is the only way to get
	// an install command for a node that already exists.
	NodeTokenPath = "/api/v1/nodes/{node_id}/token"

	// StreamPath is the SSE endpoint for live node/sample updates.
	StreamPath = "/api/v1/stream"

	// SeriesPath is the mux pattern for a node's metric series; {node_id} is a
	// path value.
	SeriesPath = "/api/v1/nodes/{node_id}/series"

	// Monitor endpoints manage external availability probes (IP/domain checks).
	// MonitorsPath lists and creates; the {id} patterns target one monitor.
	MonitorsPath       = "/api/v1/monitors"
	MonitorDetailPath  = "/api/v1/monitors/{id}"
	MonitorCheckPath   = "/api/v1/monitors/{id}/check"
	MonitorResultsPath = "/api/v1/monitors/{id}/results"
	MonitorChecksPath  = "/api/v1/monitors/{id}/checks"
	MonitorSummaryPath = "/api/v1/monitors/{id}/summary"

	// MonitorRestorePath brings a soft-deleted monitor back. Deleted monitors are
	// listed with GET MonitorsPath?deleted=1.
	MonitorRestorePath = "/api/v1/monitors/{id}/restore"

	// AlertTestPath sends a test message through every configured notification
	// channel, so an operator can verify webhook settings without waiting for an
	// incident.
	AlertTestPath = "/api/v1/alerts/test"

	// AuditPath lists the admin audit log (newest first, paged with ?before=).
	AuditPath = "/api/v1/audit"

	// SessionsPath lists the active login sessions (GET) and revokes every one
	// except the caller's (DELETE). SessionDetailPath revokes a single session.
	SessionsPath      = "/api/v1/sessions"
	SessionDetailPath = "/api/v1/sessions/{id}"
)
