package main

import "testing"

func TestFeedURLAllowed(t *testing.T) {
	tests := []struct {
		name      string
		url       string
		allowHTTP bool
		wantErr   bool
	}{
		{"https is accepted", "https://example.com/feed.xml", false, false},
		{"http is refused by default", "http://example.com/feed.xml", false, true},
		{"http is accepted when allowed", "http://example.com/feed.xml", true, false},
		{"the scheme is not case sensitive", "HTTP://example.com/feed.xml", false, true},
		{"an invalid URL is refused", "http://[::1", false, true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := feedURLAllowed(test.url, test.allowHTTP)
			if (err != nil) != test.wantErr {
				t.Errorf("feedURLAllowed(%q, %v) error = %v, wantErr %v", test.url, test.allowHTTP, err, test.wantErr)
			}
		})
	}
}
