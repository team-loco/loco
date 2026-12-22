package skew

import "testing"

func TestBetween(t *testing.T) {
	t.Parallel()
	const (
		api    = "1.2.3"
		commit = "sha-40b035286d141b97dcce0b6b323a506cd420ed8d"
		local  = "0.0.0-local.gaaaaaaaaaaaa"
	)
	for _, tc := range []struct {
		api, agent string
		want       Skew
	}{
		{api, api, Supported},
		{api, "v1.2.3", Supported},
		{api, "1.2.0", Supported},
		{api, "1.1.9", Supported},
		{api, "1.0.9", Unsupported},
		{api, "0.9.0", Unsupported},
		{api, "1.2.4", Ahead},
		{api, "1.3.0", Ahead},
		{api, "2.0.0", Ahead},
		{api, commit, Unknown},
		{commit, api, Unknown},
		{commit, commit, Supported},
		{local, local, Supported},
		{local, "0.0.0-local.gbbbbbbbbbbbb", Unknown},
		{"0.0.0-main.gbbbbbbbbbbbb", local, Unknown},
		{api, local, Unknown},
		{api, "1.2.3+dirty", Unknown},
		{api, "", Unknown},
		{"", "", Unknown},
	} {
		if got := Between(tc.api, tc.agent); got != tc.want {
			t.Errorf("Between(%q, %q) = %s, want %s", tc.api, tc.agent, got, tc.want)
		}
	}
}
