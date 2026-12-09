package cmdutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/team-loco/loco/cmd/internal/ui"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

var ErrNotJob = errors.New("is not a job")

// Job returns the workspace's job called name.
func (t Target) Job(ctx context.Context, name string) (*resourcev1.Resource, error) {
	resource, err := t.Service(ctx, name)
	if err != nil {
		return nil, err
	}
	if IsBucket(resource) {
		return nil, fmt.Errorf("%s %w", name, ErrIsBucket)
	}
	if !IsJob(resource) {
		return nil, fmt.Errorf("%s %w", name, ErrNotJob)
	}
	return resource, nil
}

// IsJob reports whether resource is a job.
func IsJob(resource *resourcev1.Resource) bool {
	return resource.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_JOB
}

// WarnMultiRegionJob tells the user that a job in several regions runs once per region.
func WarnMultiRegionJob(w io.Writer, name string, regions []string) error {
	text := fmt.Sprintf(
		"Warning: job %s runs in %d regions (%s). Each region runs it at every scheduled time, "+
			"so it runs %d times per tick and must be safe to run more than once.",
		name, len(regions), strings.Join(regions, ", "), len(regions),
	)
	_, err := lipgloss.Fprintln(w, lipgloss.NewStyle().Foreground(ui.Warn).Render(text))
	return err
}
