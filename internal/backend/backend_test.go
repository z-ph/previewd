package backend

import "testing"

func TestStatusRunning(t *testing.T) {
	tests := []struct {
		st   Status
		want bool
	}{
		{Status{}, false},
		{Status{Services: []ServiceState{{State: "running"}}}, true},
		{Status{Services: []ServiceState{{State: "running", Health: "healthy"}, {State: "running"}}}, true},
		{Status{Services: []ServiceState{{State: "running", Health: "unhealthy"}}}, true},
		{Status{Services: []ServiceState{{State: "running"}, {State: "exited"}}}, false},
		{Status{Services: []ServiceState{{State: "running"}, {State: "restarting"}}}, false},
		{Status{Services: []ServiceState{{State: "running"}, {State: "exited", Done: true}}}, true},
		{Status{Services: []ServiceState{{State: "exited", Done: true}}}, false},
	}
	for _, tt := range tests {
		if got := tt.st.Running(); got != tt.want {
			t.Errorf("%+v.Running() = %v, want %v", tt.st, got, tt.want)
		}
	}
}
