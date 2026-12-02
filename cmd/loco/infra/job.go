package infra

import (
	"io"
	"maps"
	"slices"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	"github.com/team-loco/loco/internal/locofile"
)

// warnMultiRegionJobs warns once for each job that runs in several regions in any of the
// environments.
func warnMultiRegionJobs(w io.Writer, file *locofile.File, environments []string) error {
	warned := map[string]bool{}
	for _, environment := range environments {
		jobs, err := locofile.ResolveJobs(file, environment)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(jobs)) {
			regions := slices.Sorted(maps.Keys(jobs[name].Regions))
			if len(regions) < 2 || warned[name] {
				continue
			}
			warned[name] = true
			if err := cmdutil.WarnMultiRegionJob(w, name, regions); err != nil {
				return err
			}
		}
	}
	return nil
}
