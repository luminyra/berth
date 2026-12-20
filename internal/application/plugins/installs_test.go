package plugins

import "testing"

func TestReturnURLAllowed(t *testing.T) {
	for _, c := range []struct {
		raw, prefix string
		ok          bool
	}{
		{"https://app.example.com/plugins", "https://app.example.com/", true},
		{"https://app.example.com/plugins?x=1", "https://app.example.com/plugins", true},
		{"https://app.example.com/plugins/a", "https://app.example.com/plugins", true},
		{"https://APP.example.com/", "https://app.example.com", true},
		{"https://app.example.com", "https://app.example.com", true},
		{"https://app.example.com.evil.net/", "https://app.example.com", false},
		{"https://app.example.com@evil.net/", "https://app.example.com", false},
		{"https://user@app.example.com/", "https://app.example.com/", false},
		{"https://app.example.com:8443/", "https://app.example.com/", false},
		{"http://app.example.com/", "https://app.example.com/", false},
		{"https://app.example.com/pluginsevil", "https://app.example.com/plugins", false},
		{"https://app.example.com/plugins/../admin", "https://app.example.com/plugins/", false},
		{"https://app.example.com/plugins/..", "https://app.example.com/plugins/", false},
		{"https://app.example.com/?a=1", "https://app.example.com/?a=1", true},
		{"https://app.example.com/?b=1", "https://app.example.com/?a=1", false},
		{"myapp:callback/x", "myapp:callback", true},
		{"myapp:other", "myapp:callback", false},
		{"myapp://host/cb", "myapp://host/", true},
		{"%zz", "https://app.example.com/", false},
	} {
		if got := returnURLAllowed(c.raw, c.prefix); got != c.ok {
			t.Errorf("returnURLAllowed(%q, %q) = %v, want %v", c.raw, c.prefix, got, c.ok)
		}
	}
}
