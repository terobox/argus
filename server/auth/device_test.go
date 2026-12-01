package auth

import "testing"

func TestDescribeUA(t *testing.T) {
	tests := []struct {
		name      string
		ua        string
		wantLabel string
		wantKind  string
	}{
		{"chrome mac", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36", "Chrome 157 · macOS", "desktop"},
		{"edge windows", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36 Edg/157.0.0.0", "Edge 157 · Windows", "desktop"},
		{"chrome linux", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36", "Chrome 157 · Linux", "desktop"},
		{"safari iphone", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Mobile/15E148 Safari/604.1", "Safari 18 · iOS", "mobile"},
		{"safari ipad", "Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1", "Safari 17 · iPadOS", "tablet"},
		{"safari mac", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15", "Safari 17 · macOS", "desktop"},
		{"firefox mac", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:128.0) Gecko/20100101 Firefox/128.0", "Firefox 128 · macOS", "desktop"},
		{"chrome android", "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Mobile Safari/537.36", "Chrome 130 · Android", "mobile"},
		{"chrome ios", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/130.0.0.0 Mobile/15E148 Safari/604.1", "Chrome 130 · iOS", "mobile"},
		{"curl", "curl/8.4.0", "curl 8", "script"},
		{"python", "python-requests/2.31.0", "python-requests 2", "script"},
		{"hand-written chrome", "Mozilla/5.0 (Chrome/120.0)", "Chrome 120", "unknown"},
		{"bare mozilla", "Mozilla/5.0", "Unknown device", "unknown"},
		{"empty", "", "Unknown device", "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DescribeUA(tt.ua)
			if got.Label != tt.wantLabel || got.Kind != tt.wantKind {
				t.Fatalf("DescribeUA = {%q, kind %q}, want {%q, kind %q}", got.Label, got.Kind, tt.wantLabel, tt.wantKind)
			}
		})
	}
}
