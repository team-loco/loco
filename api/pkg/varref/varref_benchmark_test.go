package varref_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/team-loco/loco/api/pkg/varref"
)

// BenchmarkResolveEveryResource resolves each resource of an environment in turn, as listing its outputs does.
func BenchmarkResolveEveryResource(b *testing.B) {
	name := func(i int) string { return fmt.Sprintf("svc-%d", i) }
	for _, count := range []int{10, 100, 500} {
		b.Run(fmt.Sprintf("resources=%d", count), func(b *testing.B) {
			resources := make(map[string]varref.Target, count)
			for i := range count {
				next := varref.Ref{Source: name((i + 1) % count), Key: varref.PrivateURL}
				resources[name(i)] = varref.Target{Port: 8080, Env: map[string]string{
					"NEXT_URL": next.String(), "MODE": "release",
				}}
			}
			env := varref.Environment{Resources: resources}
			b.ReportAllocs()
			for b.Loop() {
				for self, target := range resources {
					if _, err := env.Resolve(self, target, target.Env); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

// BenchmarkResourceUsages reads one variable that holds many distinct references.
func BenchmarkResourceUsages(b *testing.B) {
	for _, count := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("references=%d", count), func(b *testing.B) {
			var value strings.Builder
			for i := range count {
				value.WriteString(varref.Ref{Source: fmt.Sprintf("svc-%d", i), Key: varref.PrivateURL}.String())
			}
			env := map[string]string{"URLS": value.String()}
			b.ReportAllocs()
			for b.Loop() {
				if got := len(varref.ResourceUsages(env)); got != count {
					b.Fatalf("usages = %d, want %d", got, count)
				}
			}
		})
	}
}
