package resource

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/ui"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// secretAccessKey is the bucket output that holds its secret key; the API owns the name.
const secretAccessKey = "S3_SECRET_ACCESS_KEY"

var errRevealNotBucket = errors.New("--reveal shows a bucket's keys; it has no keys to reveal")

func newRotateKeysCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rotate-keys <bucket>",
		Short: "Replace a bucket's keys in one environment",
		Long: `Make a new access key and secret key for a bucket in one environment.

The old keys keep working for 24 hours, then stop. Services and jobs that read the bucket's
keys through ${{ <bucket>.S3_ACCESS_KEY_ID }} and ${{ <bucket>.S3_SECRET_ACCESS_KEY }} get the
new keys on their next deploy, so deploy them within that day. --env or LOCO_ENV names the
environment; a workspace with a single environment uses it.

Examples:
  loco resource rotate-keys uploads --env production
  loco resource rotate-keys uploads --env production --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name := args[0]
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			if t, err = t.WithEnvironment(ctx, cmd, false); err != nil {
				return err
			}
			resource, err := t.Bucket(ctx, name)
			if err != nil {
				return err
			}
			environment := t.Environment.GetSlug()
			question := fmt.Sprintf(
				"Rotate the keys of bucket %s in %s? The old keys keep working for 24 hours; "+
					"services and jobs that use them get the new keys on their next deploy.",
				name, environment,
			)
			if confirmed, confirmErr := cmdutil.Confirm(cmd, question); !confirmed {
				return confirmErr
			}
			if _, err = t.Clients.Resource.RotateBucketKeys(ctx, &resourcev1.RotateBucketKeysRequest{
				ResourceId: resource.GetId(), EnvironmentId: t.Environment.GetId(),
			}); err != nil {
				return fmt.Errorf("rotate the keys of %s: %w", name, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"Rotated the keys of %s in %s. The old keys stop working in 24 hours; "+
					"deploy the services and jobs that use them before then.\n",
				name, environment)
			return nil
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmd.Flags().BoolP("yes", "y", false, "Rotate without asking for confirmation")
	return cmd
}

func newOutputsCmd() *cobra.Command {
	var reveal bool
	cmd := &cobra.Command{
		Use:   "outputs <name>",
		Short: "Print the values other resources can refer to",
		Long: `Print a resource's outputs in one environment as KEY=value lines, the values
${{ <name>.KEY }} refers to. A bucket's outputs are S3_ENDPOINT, S3_REGION, S3_BUCKET,
S3_ACCESS_KEY_ID and S3_SECRET_ACCESS_KEY, which any S3 client connects with.

The secret key prints empty unless --reveal is set; each reveal is recorded in the audit log.
--env or LOCO_ENV names the environment; a workspace with a single environment uses it.

Examples:
  loco resource outputs uploads --env staging
  loco resource outputs uploads --env staging --reveal > .env`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name := args[0]
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			if t, err = t.WithEnvironment(ctx, cmd, false); err != nil {
				return err
			}
			resource, err := t.Service(ctx, name)
			if err != nil {
				return err
			}
			if reveal && !cmdutil.IsBucket(resource) {
				return fmt.Errorf("%s: %w", name, errRevealNotBucket)
			}
			listed, err := t.Clients.Resource.ListResourceOutputs(ctx, &resourcev1.ListResourceOutputsRequest{
				EnvironmentId: t.Environment.GetId(),
			})
			if err != nil {
				return fmt.Errorf("list outputs: %w", err)
			}
			var outputs []*resourcev1.ResourceOutput
			for _, entry := range listed.GetResources() {
				if entry.GetResourceId() == resource.GetId() {
					outputs = entry.GetOutputs()
				}
			}
			secret := ""
			if reveal {
				keys, revealErr := t.Clients.Resource.RevealBucketKeys(ctx, &resourcev1.RevealBucketKeysRequest{
					ResourceId: resource.GetId(), EnvironmentId: t.Environment.GetId(),
				})
				if revealErr != nil {
					return fmt.Errorf("reveal the keys of %s: %w", name, revealErr)
				}
				secret = keys.GetSecretAccessKey()
			}
			return writeOutputs(cmd.OutOrStdout(), cmd.ErrOrStderr(), outputs, secret)
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmd.Flags().BoolVar(&reveal, "reveal", false, "Print a bucket's secret key")
	return cmd
}

// writeOutputs prints each output as KEY=value, a secret one with secret, or empty with a note.
func writeOutputs(stdout, stderr io.Writer, outputs []*resourcev1.ResourceOutput, secret string) error {
	if len(outputs) == 0 {
		_, err := fmt.Fprintln(stderr, "No outputs in this environment.")
		return err
	}
	hidden := false
	for _, output := range outputs {
		value := output.GetValue()
		if output.GetSecret() {
			value = secret
			hidden = hidden || secret == ""
		}
		if _, err := fmt.Fprintf(stdout, "%s=%s\n", output.GetKey(), value); err != nil {
			return err
		}
	}
	if !hidden {
		return nil
	}
	_, err := fmt.Fprintf(stderr, "%s is hidden; pass --reveal to print it.\n", secretAccessKey)
	return err
}

// renderBucketStatus prints a bucket's state, region, endpoint and expiry rules in each environment.
func renderBucketStatus(stdout io.Writer, name string, resource *resourcev1.Resource) error {
	title := lipgloss.NewStyle().Foreground(ui.Accent).Bold(true).MarginBottom(1).Render("Bucket Status")
	label := lipgloss.NewStyle().Foreground(ui.Fg3).Width(18).Render("Bucket:")
	block := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(ui.Line2).
		Padding(1, 2).Margin(1, 2).Render(label + " " + lipgloss.NewStyle().Foreground(ui.Fg).Bold(true).Render(name))
	if _, err := lipgloss.Fprintln(stdout, title); err != nil {
		return err
	}
	if _, err := lipgloss.Fprintln(stdout, block); err != nil {
		return err
	}
	statuses := resource.GetEnvironmentStatuses()
	if len(statuses) == 0 {
		_, err := lipgloss.Fprintln(stdout, sectionStyle.Render(notDeployedMessage))
		return err
	}
	now := time.Now()
	for _, environment := range statuses {
		if err := renderEnvironmentHeading(stdout, environment, now); err != nil {
			return err
		}
		spec := bucketSpec(resource, environment.GetEnvironmentId())
		lines := []string{
			"Region:   " + spec.GetRegion(),
			"Endpoint: " + publicURLLabel(resource, environment.GetEnvironmentId()),
			"Expiry:   " + expiryLabel(spec.GetExpiryRules()),
		}
		for _, region := range environment.GetRegions() {
			if message := region.GetMessage(); message != "" {
				lines = append(lines, "Message:  "+message)
			}
		}
		if _, err := lipgloss.Fprintln(stdout, tableMargin.Render(strings.Join(lines, "\n"))); err != nil {
			return err
		}
	}
	return nil
}

func bucketSpec(resource *resourcev1.Resource, environmentID string) *deploymentv1.BucketSpec {
	for _, environment := range resource.GetEnvironments() {
		if environment.GetEnvironmentId() == environmentID {
			return environment.GetSpec().GetBucket()
		}
	}
	return nil
}

// expiryLabel lists the expiry rules, such as "tmp/ after 7 days, every object after 365 days".
func expiryLabel(rules []*deploymentv1.BucketExpiryRule) string {
	if len(rules) == 0 {
		return "none; objects stay until deleted"
	}
	labels := make([]string, 0, len(rules))
	for _, rule := range rules {
		folder := rule.GetPrefix()
		if folder == "" {
			folder = "every object"
		}
		labels = append(labels, fmt.Sprintf("%s after %d days", folder, rule.GetDays()))
	}
	return strings.Join(labels, ", ")
}
