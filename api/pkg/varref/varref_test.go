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
	bigName     = "BIG"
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

func TestResolveNamesTheVariableWithTheMalformedReference(t *testing.T) {
	env := environment()
	env.Resources[apiService] = varref.Target{Env: map[string]string{"BAD": "${{ x }}", "FAR": "${{ billing.BAD }}"}}
	env.Resources["billing"] = varref.Target{Env: map[string]string{"BAD": "${{ y }}"}}
	for value, want := range map[string]string{
		"${{ x }}":                "X: in the value of web.X: ${{ x }}",
		"${{ api.BAD }}":          "X: in the value of api.BAD",
		"${{ api.FAR }}":          "X: in the value of billing.BAD",
		"${{ api.NOPE }}${{ x }}": "X: in the value of web.X: ${{ x }}",
	} {
		_, err := env.Resolve("web", varref.Target{}, map[string]string{"X": value})
		if !errors.Is(err, varref.ErrMalformed) || !strings.HasSuffix(err.Error(), ": "+want) {
			t.Errorf("Resolve(%q) error = %v, want %q", value, err, want)
		}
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
	if names, want := failing(err), []string{"B", self}; !slices.Equal(names, want) {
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
	half := strings.Repeat("v", varref.MaxValueBytes/2)
	env := environment()
	env.Resources[apiService] = varref.Target{Env: map[string]string{"HALF": half}}
	for form, atLimit := range map[string]string{"written": half + half, "expanded": half + "${{ api.HALF }}"} {
		got, err := env.Resolve("web", varref.Target{}, map[string]string{"X": atLimit})
		if err != nil || got.Plain["X"] != half+half {
			t.Errorf("%s at the limit: %d bytes, error %v", form, len(got.Plain["X"]), err)
		}
		_, err = env.Resolve("web", varref.Target{}, map[string]string{"X": atLimit + "v"})
		if !errors.Is(err, varref.ErrValueTooLarge) || !slices.Equal(failing(err), []string{"X"}) {
			t.Errorf("%s over the limit: error = %v, want %v for X", form, err, varref.ErrValueTooLarge)
		}
	}
}

// failing names the variables err reports, in order.
func failing(err error) []string {
	variables := varref.VariableErrors(err)
	names := make([]string, 0, len(variables))
	for _, variable := range variables {
		names = append(names, variable.Name)
	}
	return names
}

func TestResolveLimitsTheTotalOfAResource(t *testing.T) {
	// The names A to D and Z take five bytes, and Z's value one.
	quarter := strings.Repeat("v", varref.MaxTotalBytes/4-2)
	env := map[string]string{"A": quarter, "B": quarter, "C": quarter, "D": quarter + "vv", "Z": "1"}
	if _, err := environment().Resolve("web", varref.Target{}, env); err != nil {
		t.Fatalf("Resolve() at the limit: %v", err)
	}
	env["Z"] = "12"
	_, err := environment().Resolve("web", varref.Target{}, env)
	if !errors.Is(err, varref.ErrTotalTooLarge) || len(varref.VariableErrors(err)) != 0 {
		t.Fatalf("Resolve() over the limit: error = %v, want %v for no variable", err, varref.ErrTotalTooLarge)
	}
}

func TestResolveReadsAFailingVariableOnce(t *testing.T) {
	env := environment()
	env.Resources[apiService] = varref.Target{Env: map[string]string{
		bigName: strings.Repeat("v", 60*1024) + "${{ secrets.NOPE }}",
	}}
	variables := map[string]string{"Z": "1"}
	readers := []string{"A", "B", "C", "D", "E"}
	for _, name := range readers {
		variables[name] = "${{ api.BIG }}"
	}
	_, err := env.Resolve("web", varref.Target{}, variables)
	if got := failing(err); !slices.Equal(got, readers) {
		t.Fatalf("failing variables = %v, want %v", got, readers)
	}
	for _, variable := range varref.VariableErrors(err) {
		want := varref.ErrUnknownSecret.Error() + ": " + variable.Name + " refers to ${{ secrets.NOPE }}"
		if variable.Error() != want {
			t.Errorf("error of %s = %q, want %q", variable.Name, variable, want)
		}
	}
}

func TestResolveCountsNestedReferencesBesideALargeOne(t *testing.T) {
	variables := map[string]string{bigName: strings.Repeat("v", 60*1024), "V9": "x"}
	for i := range 9 {
		variables[fmt.Sprintf("V%d", i)] = fmt.Sprintf("${{ web.BIG }}${{ web.V%d }}", i+1)
	}
	_, err := environment().Resolve("web", varref.Target{}, variables)
	if !errors.Is(err, varref.ErrTotalTooLarge) {
		t.Fatalf("Resolve() error = %v, want %v", err, varref.ErrTotalTooLarge)
	}
}

// Each level repeats the one below four times, so L10 is 1 MiB.
func TestResolveStopsNestedRepeatsAtTheLimit(t *testing.T) {
	const top = 10
	env := map[string]string{"L0": "v"}
	for level := 1; level <= top; level++ {
		env[fmt.Sprintf("L%d", level)] = strings.Repeat(fmt.Sprintf("${{ api.L%d }}", level-1), 4)
	}
	environment := varref.Environment{Resources: map[string]varref.Target{apiService: {Env: env}}}
	_, err := environment.Resolve("web", varref.Target{}, map[string]string{"X": "${{ api.L10 }}"})
	if !errors.Is(err, varref.ErrValueTooLarge) || !strings.Contains(err.Error(), "X: the value of api.L9 ") {
		t.Fatalf("Resolve() error = %v, want %v for api.L9, read by X", err, varref.ErrValueTooLarge)
	}
}

func TestResolveKeepsErrorsShortForManyReadersOfALongName(t *testing.T) {
	const readers = 100
	long := strings.Repeat("n", 60_000)
	for form, value := range map[string]string{
		"secret":    "${{ secrets." + long + " }}",
		"resource":  "${{ nope." + long + " }}",
		"output":    "${{ web." + long + " }}",
		"malformed": "${{ " + long + " }}",
	} {
		variables := map[string]string{bigName: value}
		for i := range readers {
			variables[fmt.Sprintf("V%d", i)] = "${{ web.BIG }}"
		}
		_, err := environment().Resolve("web", varref.Target{}, variables)
		if got := len(failing(err)); got != len(variables) {
			t.Fatalf("%s: %d failing variables, want %d", form, got, len(variables))
		}
		if got := len(err.Error()); got > readers*400 {
			t.Errorf("%s: the errors of %d variables hold %d bytes", form, len(variables), got)
		}
	}

	cycle := map[string]string{long: "${{ web." + long + " }}"}
	large := map[string]string{long: "${{ api.HALF }}${{ api.HALF }}v"}
	for i := range readers {
		name := fmt.Sprintf("V%d", i)
		cycle[name] = "${{ web.V0 }}"
		large[name] = "${{ web.V0 }}"
	}
	cycle["V0"] = "${{ web." + long + " }}"
	large["V0"] = "${{ web." + long + " }}"
	env := environment()
	env.Resources[apiService] = varref.Target{Env: map[string]string{
		"HALF": strings.Repeat("v", varref.MaxValueBytes/2),
	}}
	for want, variables := range map[error]map[string]string{varref.ErrCycle: cycle, varref.ErrValueTooLarge: large} {
		_, err := env.Resolve("web", varref.Target{}, variables)
		if !errors.Is(err, want) {
			t.Fatalf("Resolve() error = %.200v, want %v", err, want)
		}
		if got := len(err.Error()); got > readers*600 {
			t.Errorf("%v: the errors of %d variables hold %d bytes", want, len(variables), got)
		}
	}
}

func TestResolveKeepsAnOrdinaryNameWholeInAnError(t *testing.T) {
	name := strings.Repeat("N", 64)
	_, err := environment().Resolve("web", varref.Target{}, map[string]string{name: "${{ api." + name + " }}"})
	if want := name + " refers to ${{ api." + name + " }}"; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("Resolve() error = %v, want it to end in %q", err, want)
	}
}

func TestResolveNamesTheFirstStepsOfALongCycle(t *testing.T) {
	variables := map[string]string{"V20": "${{ web.V01 }}"}
	for i := 1; i < 20; i++ {
		variables[fmt.Sprintf("V%02d", i)] = fmt.Sprintf("${{ web.V%02d }}", i+1)
	}
	_, err := environment().Resolve("web", varref.Target{}, variables)
	if !errors.Is(err, varref.ErrCycle) || len(failing(err)) != len(variables) {
		t.Fatalf("Resolve() error = %v, want %v for every variable", err, varref.ErrCycle)
	}
	if got := varref.VariableErrors(err)[0].Error(); !strings.HasSuffix(got, " → web.V10 → … → web.V01") ||
		!strings.Contains(got, "V01 leads to web.V01 → web.V02") {
		t.Errorf("error of V01 = %q, want ten steps and the repeated one", got)
	}
}
