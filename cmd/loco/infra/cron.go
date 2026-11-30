package infra

import (
	"io"
	"maps"
	"slices"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	"github.com/team-loco/loco/internal/locofile"
)

// warnMultiRegionCrons warns once for each cron job that runs in several regions in any of the
// environments.
func warnMultiRegionCrons(w io.Writer, file *locofile.File, environments []string) error {
	warned := map[string]bool{}
	for _, environment := range environments {
		crons, err := locofile.ResolveCrons(file, environment)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(crons)) {
			regions := slices.Sorted(maps.Keys(crons[name].Regions))
			if len(regions) < 2 || warned[name] {
				continue
			}
			warned[name] = true
			if err := cmdutil.WarnMultiRegionCron(w, name, regions); err != nil {
				return err
			}
		}
	}
	return nil
}
