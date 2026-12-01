package auth

import "strings"

// Device is a human-readable summary of a User-Agent string, used to tell the
// browsers and tools that touch the admin API apart in the audit log and the
// session list. It is derived from a header the client controls, so it is for
// display only and never an authentication signal.
type Device struct {
	// Label is the one-line summary shown in the UI, e.g. "Chrome 157 · macOS".
	Label   string `json:"label"`
	Browser string `json:"browser"`
	OS      string `json:"os"`
	// Kind is one of "desktop", "mobile", "tablet", "script" or "unknown".
	Kind string `json:"kind"`
}

// scriptClients are command-line and library HTTP clients. They are called out
// as "script" because a browser-less session on an admin account is the thing
// an operator most wants to notice.
var scriptClients = []struct{ token, name string }{
	{"curl/", "curl"},
	{"wget/", "wget"},
	{"python-requests", "python-requests"},
	{"python-urllib", "python-urllib"},
	{"go-http-client", "Go http client"},
	{"okhttp", "okhttp"},
	{"httpie", "HTTPie"},
	{"postman", "Postman"},
}

// DescribeUA parses ua into a Device. It recognises the common desktop and
// mobile browsers and platforms; anything else degrades to a generic label
// rather than guessing.
func DescribeUA(ua string) Device {
	ua = strings.TrimSpace(ua)
	lower := strings.ToLower(ua)
	d := Device{Kind: "unknown"}
	if ua == "" {
		d.Label = "Unknown device"
		return d
	}

	for _, c := range scriptClients {
		if strings.Contains(lower, c.token) {
			d.Browser = c.name
			d.Kind = "script"
			d.Label = c.name
			if v := majorAfter(lower, c.token); v != "" {
				d.Label += " " + v
			}
			return d
		}
	}

	d.OS, d.Kind = parseOS(lower)
	d.Browser = parseBrowser(lower)

	switch {
	case d.Browser != "" && d.OS != "":
		d.Label = d.Browser + " · " + d.OS
	case d.Browser != "":
		d.Label = d.Browser
	case d.OS != "":
		d.Label = d.OS
	default:
		d.Label = "Unknown device"
	}
	return d
}

// parseOS maps a lower-cased User-Agent to a platform name and device kind. The
// order matters: iPhone and iPad user agents also contain "mac os x", and
// Android user agents also contain "linux".
func parseOS(lower string) (name, kind string) {
	switch {
	case strings.Contains(lower, "iphone"):
		return "iOS", "mobile"
	case strings.Contains(lower, "ipad"):
		return "iPadOS", "tablet"
	case strings.Contains(lower, "android"):
		if strings.Contains(lower, "mobile") {
			return "Android", "mobile"
		}
		return "Android", "tablet"
	case strings.Contains(lower, "windows"):
		return "Windows", "desktop"
	case strings.Contains(lower, "cros"):
		return "ChromeOS", "desktop"
	case strings.Contains(lower, "mac os x"), strings.Contains(lower, "macintosh"):
		return "macOS", "desktop"
	case strings.Contains(lower, "linux"), strings.Contains(lower, "x11"):
		return "Linux", "desktop"
	}
	return "", "unknown"
}

// parseBrowser names the browser and its major version. Chromium derivatives
// advertise "Chrome/" as well, so the more specific tokens are checked first.
func parseBrowser(lower string) string {
	for _, b := range []struct{ token, name string }{
		{"edgios/", "Edge"},
		{"edga/", "Edge"},
		{"edg/", "Edge"},
		{"opr/", "Opera"},
		{"fxios/", "Firefox"},
		{"firefox/", "Firefox"},
		{"crios/", "Chrome"},
		{"chrome/", "Chrome"},
	} {
		if strings.Contains(lower, b.token) {
			if v := majorAfter(lower, b.token); v != "" {
				return b.name + " " + v
			}
			return b.name
		}
	}
	// Safari carries its real version in "Version/", and only counts as Safari
	// when no Chromium token matched above.
	if strings.Contains(lower, "safari/") && strings.Contains(lower, "version/") {
		if v := majorAfter(lower, "version/"); v != "" {
			return "Safari " + v
		}
		return "Safari"
	}
	return ""
}

// majorAfter returns the run of digits that follows token in s (after an
// optional slash), or "" when the token is absent or not followed by a digit.
func majorAfter(s, token string) string {
	i := strings.Index(s, token)
	if i < 0 {
		return ""
	}
	// Some tokens end before the slash ("python-requests/2.31"), others include
	// it ("curl/8.4"); accept both.
	rest := strings.TrimPrefix(s[i+len(token):], "/")
	n := 0
	for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
		n++
	}
	return rest[:n]
}
