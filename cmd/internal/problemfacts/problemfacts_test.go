package problemfacts

import "testing"

func TestText(t *testing.T) {
	two, zero, three := int32(2), int32(0), int32(3)
	for name, tc := range map[string]struct {
		exit, restarts, limit *int32
		want                  string
	}{
		"nothing":            {want: ""},
		"exit and budget":    {exit: &two, restarts: &zero, limit: &two, want: "exit code 2, 0 of 2 restarts"},
		"restarts no budget": {restarts: &three, want: "3 restarts"},
	} {
		if got := Text(tc.exit, tc.restarts, tc.limit); got != tc.want {
			t.Errorf("%s: Text = %q, want %q", name, got, tc.want)
		}
	}
}
