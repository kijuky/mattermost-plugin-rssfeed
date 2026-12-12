package main

import "testing"

func TestGetHeartbeatTime(t *testing.T) {
	tests := []struct {
		name      string
		heartbeat string
		want      int
		wantErr   bool
	}{
		{"empty uses the default", "", 5, false},
		{"one minute is valid", "1", 1, false},
		{"a larger value is valid", "60", 60, false},
		{"zero falls back to the default", "0", 5, true},
		{"a negative value falls back to the default", "-5", 5, true},
		{"an unparsable value falls back to the default", "abc", 5, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &RSSFeedPlugin{configuration: &configuration{Heartbeat: tt.heartbeat}}
			got, err := p.getHeartbeatTime()
			if got != tt.want {
				t.Errorf("getHeartbeatTime() = %d, want %d", got, tt.want)
			}
			if (err != nil) != tt.wantErr {
				t.Errorf("getHeartbeatTime() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
