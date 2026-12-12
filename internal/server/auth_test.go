package server

import "testing"

func TestCan(t *testing.T) {
	tests := []struct {
		name string
		role string
		min  string
		want bool
	}{
		{name: "above minimum", role: "owner", min: "admin", want: true},
		{name: "at minimum", role: "member", min: "member", want: true},
		{name: "below minimum", role: "viewer", min: "member", want: false},
		{name: "unknown role", role: "unknown", min: "viewer", want: false},
		{name: "unknown minimum", role: "viewer", min: "admn", want: false},
		{name: "both unknown", role: "unknown", min: "admn", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := can(tt.role, tt.min); got != tt.want {
				t.Errorf("can(%q, %q) = %t, want %t", tt.role, tt.min, got, tt.want)
			}
		})
	}
}
