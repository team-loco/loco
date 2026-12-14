package problemfacts

import "testing"

func TestText(t *testing.T) {
	one, two, zero, three := int32(1), int32(2), int32(0), int32(3)
	for name, tc := range map[string]struct {
		exit, restarts, limit *int32
		want                  string
	}{
		"nothing":            {want: ""},
		"exit and budget":    {exit: &two, restarts: &zero, limit: &two, want: "exit code 2, 0 restarts, limit 2"},
		"restarts no budget": {restarts: &three, want: "3 restarts"},
		"one restart":        {restarts: &one, want: "1 restart"},
	} {
		if got := Text(tc.exit, tc.restarts, tc.limit); got != tc.want {
			t.Errorf("%s: Text = %q, want %q", name, got, tc.want)
		}
	}
}

func TestLine(t *testing.T) {
	for _, tc := range []struct{ message, cause, numbers, want string }{
		{"Stopped", "", "", "Stopped"},
		{"Failing", "restarting", "3 restarts", "Failing: restarting (3 restarts)"},
		{"The build failed.", "RUN go build", "", "The build failed. RUN go build"},
		{"A replica restarted.", "", "exit code 2", "A replica restarted. (exit code 2)"},
	} {
		if got := Line(tc.message, tc.cause, tc.numbers); got != tc.want {
			t.Errorf("Line = %q, want %q", got, tc.want)
		}
	}
}
