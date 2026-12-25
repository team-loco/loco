package varref_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/team-loco/loco/api/pkg/varref"
)

const (
	stripeRef   = "${{ secrets.STRIPE_KEY }}"
	databaseURL = "DATABASE_URL"
	self        = "SELF"
	apiService  = "api"
)

func environment() varref.Environment {
	return varref.Environment{
		Secrets: map[string]bool{"DB_PASSWORD": true, "STRIPE_KEY": true},
		Resources: map[string]varref.Target{
			apiService: {Port: 8080, PublicHost: "api.example.com", Env: map[string]string{
				"LOG_LEVEL": "info",
				"STRIPE":    stripeRef,
				"AUTH_URL":  "${{ auth.PRIVATE_URL }}/v1",
				databaseURL: "postgres://app:${{ secrets.DB_PASSWORD }}@${{ postgres.PRIVATE_HOST }}:5432/app",
			}},
			"auth":     {Port: 9000},
			"postgres": {},
		},
	}
}

func TestResolveSplitsPlainAndSecretVariables(t *testing.T) {
	got, err := environment().Resolve("web", varref.Target{Port: 3000}, map[string]string{
		"API_URL":   "${{ api.PRIVATE_URL }}",
		"PUBLIC":    "${{api.PUBLIC_URL}}",
		"AUTH":      "${{ api.AUTH_URL }}",
		self:        "${{ web.PORT }}",
		"KEY":       stripeRef,
		databaseURL: "${{ api.DATABASE_URL }}",
		"PLAIN":     "x",
	})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	wantPlain := map[string]string{
		"API_URL": "http://api:8080",
		"PUBLIC":  "https://api.example.com",
		"AUTH":    "http://auth:9000/v1",
		self:      "3000",
		"PLAIN":   "x",
	}
	if !maps.Equal(got.Plain, wantPlain) {
		t.Errorf("Plain = %v, want %v", got.Plain, wantPlain)
	}
	wantSecret := map[string]string{
		"KEY":       stripeRef,
		databaseURL: "postgres://app:${{ secrets.DB_PASSWORD }}@postgres:5432/app",
	}
	if !maps.Equal(got.Secret, wantSecret) {
		t.Errorf("Secret = %v, want %v", got.Secret, wantSecret)
	}
	if want := []string{"DB_PASSWORD", "STRIPE_KEY"}; !slices.Equal(varref.SecretNames(got.Secret), want) {
		t.Errorf("SecretNames() = %v, want %v", varref.SecretNames(got.Secret), want)
	}
	if want := []string{"api"}; !slices.Equal(got.Resources, want) {
		t.Errorf("Resources = %v, want %v", got.Resources, want)
	}
}

func TestResolveRejectsBadReferences(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  error
	}{
		{"missing secret", "${{ secrets.NOPE }}", varref.ErrUnknownSecret},
		{"missing resource", "${{ cart.PORT }}", varref.ErrUnknownResource},
		{"missing variable", "${{ api.NOPE }}", varref.ErrUnknownOutput},
		{"worker has no port", "${{ postgres.PORT }}", varref.ErrUnknownOutput},
		{"malformed", "${{ api }}", varref.ErrMalformed},
		{"lowercase source required", "${{ API.PORT }}", varref.ErrMalformed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := environment().Resolve("web", varref.Target{}, map[string]string{"X": tt.value})
			if !errors.Is(err, tt.want) {
				t.Fatalf("Resolve() error = %v, want %v", err, tt.want)
			}
			variables := varref.VariableErrors(err)
			if len(variables) != 1 || variables[0].Name != "X" {
				t.Errorf("VariableErrors() = %v, want one for X", variables)
			}
		})
	}
}

func TestResolveRejectsCycles(t *testing.T) {
	env := environment()
	env.Resources[apiService] = varref.Target{Env: map[string]string{"A": "${{ web.B }}"}}
	_, err := env.Resolve("web", varref.Target{}, map[string]string{
		"B":  "${{ api.A }}",
		self: "${{ web.SELF }}",
		"OK": "fine",
	})
	if !errors.Is(err, varref.ErrCycle) {
		t.Fatalf("Resolve() error = %v, want %v", err, varref.ErrCycle)
	}
	variables := varref.VariableErrors(err)
	names := make([]string, 0, len(variables))
	for _, variable := range variables {
		names = append(names, variable.Name)
	}
	if want := []string{"B", self}; !slices.Equal(names, want) {
		t.Errorf("failing variables = %v, want %v", names, want)
	}
}

func TestRenderReplacesSecretReferences(t *testing.T) {
	values := map[string]string{"A": "1", "B": "2"}
	got, err := varref.Render("x=${{ secrets.A }};y=${{secrets.B}}", func(ref varref.Ref) (string, error) {
		return values[ref.Key], nil
	})
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if got != "x=1;y=2" {
		t.Errorf("Render() = %q, want %q", got, "x=1;y=2")
	}
}

func TestSecretRefEndsWithTheNameTheBucketKeyCleanupMatches(t *testing.T) {
	ref := varref.Ref{Source: varref.Secrets, Key: "LOCO_BUCKET_KEY"}.String()
	if !strings.HasSuffix(ref, varref.Secrets+".LOCO_BUCKET_KEY }}") {
		t.Fatalf("secret reference = %q, want it to end in %q", ref, varref.Secrets+".LOCO_BUCKET_KEY }}")
	}
}

func TestResolveLimitsTheSizeOfAValue(t *testing.T) {
	const prefix = "x"
	tests := []struct {
		name string
		// size is the length of the value the variable resolves to.
		size int
		want error
	}{
		{"under", varref.MaxValueBytes - 1, nil},
		{"at", varref.MaxValueBytes, nil},
		{"over", varref.MaxValueBytes + 1, varref.ErrTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			half := strings.Repeat("v", (tt.size-len(prefix))/2)
			rest := strings.Repeat("v", tt.size-len(prefix)-len(half))
			env := environment()
			env.Resources[apiService] = varref.Target{Env: map[string]string{"HALF": half}}
			for form, value := range map[string]string{
				"written":  strings.Repeat("v", tt.size),
				"expanded": prefix + "${{ api.HALF }}" + rest,
			} {
				got, err := env.Resolve("web", varref.Target{}, map[string]string{"X": value})
				if !errors.Is(err, tt.want) {
					t.Fatalf("%s: Resolve() error = %v, want %v", form, err, tt.want)
				}
				if tt.want == nil {
					if len(got.Plain["X"]) != tt.size {
						t.Errorf("%s: resolved to %d bytes, want %d", form, len(got.Plain["X"]), tt.size)
					}
					continue
				}
				if variables := varref.VariableErrors(err); len(variables) != 1 || variables[0].Name != "X" {
					t.Errorf("%s: VariableErrors() = %v, want one for X", form, variables)
				}
				if !strings.Contains(err.Error(), "web.X") {
					t.Errorf("%s: error = %q, want it to name web.X", form, err)
				}
			}
		})
	}
}

func TestResolveLimitsTheTotalSizeOfVariables(t *testing.T) {
	// Each of the four names is one byte.
	quarter := strings.Repeat("v", varref.MaxTotalBytes/4-1)
	env := map[string]string{"A": quarter, "B": quarter, "C": quarter, "D": quarter}
	if _, err := environment().Resolve("web", varref.Target{}, env); err != nil {
		t.Fatalf("Resolve() at the limit: %v", err)
	}
	env["D"] += "v"
	_, err := environment().Resolve("web", varref.Target{}, env)
	if !errors.Is(err, varref.ErrTooLarge) {
		t.Fatalf("Resolve() over the limit: error = %v, want %v", err, varref.ErrTooLarge)
	}
	if variables := varref.VariableErrors(err); len(variables) != 1 || variables[0].Name != "D" {
		t.Errorf("VariableErrors() = %v, want one for D", variables)
	}
}

func TestResolveCountsReferencedVariablesInTheTotal(t *testing.T) {
	large := strings.Repeat("v", varref.MaxValueBytes)
	env := environment()
	env.Resources[apiService] = varref.Target{Env: map[string]string{"A": large, "B": large}}
	_, err := env.Resolve("web", varref.Target{}, map[string]string{
		"A": "${{ api.A }}",
		"B": "${{ api.B }}",
	})
	if !errors.Is(err, varref.ErrTooLarge) {
		t.Fatalf("Resolve() error = %v, want %v", err, varref.ErrTooLarge)
	}
}

// Each level repeats the one below four times, so L10 would hold 1 MiB.
func TestResolveStopsNestedRepeatsAtTheLimit(t *testing.T) {
	const top = 10
	env := map[string]string{"L0": "v"}
	for level := 1; level <= top; level++ {
		env[fmt.Sprintf("L%d", level)] = strings.Repeat(fmt.Sprintf("${{ api.L%d }}", level-1), 4)
	}
	environment := varref.Environment{Resources: map[string]varref.Target{apiService: {Env: env}}}
	got, err := environment.Resolve("web", varref.Target{}, map[string]string{"X": "${{ api.L10 }}"})
	if !errors.Is(err, varref.ErrTooLarge) {
		t.Fatalf("Resolve() = %d bytes, error %v, want %v", len(got.Plain["X"]), err, varref.ErrTooLarge)
	}
	if !strings.Contains(err.Error(), "api.L9") {
		t.Errorf("error = %q, want it to name api.L9, the first variable over the limit", err)
	}
}
