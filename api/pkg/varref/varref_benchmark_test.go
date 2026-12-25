package varref_test

import (
	"fmt"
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
