package resource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
)

var errRevealNotBucket = errors.New("--reveal shows a bucket's keys; it has no keys to reveal")

func newRotateKeysCmd() *cobra.Command {
	var revokeOld bool
	cmd := &cobra.Command{
		Use:   "rotate-keys <bucket>",
		Short: "Replace a bucket's keys in one environment",
		Long: `Make a new access key and secret key for a bucket in one environment.

The keys a rotation replaces keep working for 24 hours, then stop. Services and jobs that read the
bucket's keys through ${{ <bucket>.S3_ACCESS_KEY_ID }} and ${{ <bucket>.S3_SECRET_ACCESS_KEY }} get
the new keys on their next deploy; deploy them within that day. A bucket keeps one replaced pair,
so a rotation within those 24 hours is refused unless --revoke-old is set.

--revoke-old is for keys that leaked: the keys in use now, and any pair an earlier rotation
replaced, stop working immediately. Services and jobs using this bucket fail until they redeploy
with the new keys. --env or LOCO_ENV names the environment; a workspace with a single environment uses it.

Examples:
  loco resource rotate-keys uploads --env production
  loco resource rotate-keys uploads --env production --revoke-old --yes`,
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
			if !revokeOld {
				if err = refuseInsideGrace(ctx, t, resource.GetId(), name); err != nil {
					return err
				}
			}
			question := fmt.Sprintf(
				"Rotate the keys of bucket %s in %s? The current keys keep working for 24 hours; "+
					"services and jobs that use them get the new keys on their next deploy.",
				name, environment,
			)
			if revokeOld {
				question = fmt.Sprintf(
					"Rotate the keys of bucket %s in %s and revoke the old keys? The keys in use now stop "+
						"working immediately. Services and jobs using this bucket fail until they redeploy "+
						"with the new keys.",
					name, environment,
				)
			}
			if confirmed, confirmErr := cmdutil.Confirm(cmd, question); !confirmed {
				return confirmErr
			}
			if _, err = t.Clients.Resource.RotateBucketKeys(ctx, &resourcev1.RotateBucketKeysRequest{
				ResourceId: resource.GetId(), EnvironmentId: t.Environment.GetId(), RevokePrevious: revokeOld,
			}); err != nil {
				return fmt.Errorf("rotate the keys of %s: %w", name, err)
			}
			if revokeOld {
				fmt.Fprintf(cmd.OutOrStdout(),
					"Rotated the keys of %s in %s. The old keys stopped working; services and jobs using "+
						"this bucket fail until they redeploy with the new keys.\n",
					name, environment)
				return nil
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
	cmd.Flags().BoolVar(&revokeOld, "revoke-old", false,
		"Stop the keys in use now immediately instead of in 24 hours, for keys that leaked")
	return cmd
}

// refuseInsideGrace fails while the keys the bucket's last rotation replaced still work, before
// the prompt; the API refuses that rotation too.
func refuseInsideGrace(ctx context.Context, t cmdutil.Target, resourceID, name string) error {
	outputs, err := t.Clients.Resource.ListResourceOutputs(ctx, &resourcev1.ListResourceOutputsRequest{
		EnvironmentId: t.Environment.GetId(), ResourceId: resourceID,
	})
	if err != nil {
		return fmt.Errorf("read the keys of %s: %w", name, err)
	}
	for _, listed := range outputs.GetResources() {
		if expiry := listed.GetPreviousKeysExpireAt(); expiry != nil {
			return fmt.Errorf(
				"the keys the last rotation of %s replaced still work until %s; rotate after then, "+
					"or pass --revoke-old to stop them and the current keys now",
				name, expiry.AsTime().UTC().Format(time.RFC3339))
		}
	}
	return nil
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
				EnvironmentId: t.Environment.GetId(), ResourceId: resource.GetId(),
			})
			if err != nil {
				return fmt.Errorf("list outputs: %w", err)
			}
			if len(listed.GetResources()) == 0 {
				return fmt.Errorf("%s is not in environment %s", name, t.Environment.GetSlug())
			}
			outputs := listed.GetResources()[0].GetOutputs()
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
	var hidden []string
	for _, output := range outputs {
		value := output.GetValue()
		if output.GetSecret() {
			value = secret
			if secret == "" {
				hidden = append(hidden, output.GetKey())
			}
		}
		if _, err := fmt.Fprintf(stdout, "%s=%s\n", output.GetKey(), value); err != nil {
			return err
		}
	}
	for _, key := range hidden {
		if _, err := fmt.Fprintf(stderr, "%s is hidden; pass --reveal to print it.\n", key); err != nil {
			return err
		}
	}
	return nil
}

// renderBucketStatus prints a bucket's state, region, address, expiry rules and CORS origins in
// each environment.
func renderBucketStatus(stdout io.Writer, name string, resource *resourcev1.Resource) error {
	if err := renderStatusHeader(stdout, "Bucket", name); err != nil {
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
			"Region:  " + spec.GetRegion(),
			"Address: " + publicURLLabel(resource, environment.GetEnvironmentId()),
			"Expiry:  " + expiryLabel(spec.GetExpiryRules()),
			"CORS:    " + corsLabel(spec.GetCorsRules()),
		}
		for _, region := range environment.GetRegions() {
			if message := region.GetMessage(); message != "" {
				lines = append(lines, "Message: "+message)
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

// corsLabel lists the origins whose pages may use the bucket from the browser.
func corsLabel(rules []*deploymentv1.BucketCorsRule) string {
	if len(rules) == 0 {
		return "none; browsers block web pages from using the bucket"
	}
	var origins []string
	for _, rule := range rules {
		origins = append(origins, rule.GetOrigins()...)
	}
	return strings.Join(origins, ", ")
}

// expiryLabel lists the expiry rules, such as "tmp/ after 7 days, every object after 365 days".
func expiryLabel(rules []*deploymentv1.BucketExpiryRule) string {
	if len(rules) == 0 {
		return "none; objects stay until deleted"
	}
	labels := make([]string, 0, len(rules))
	for _, rule := range rules {
		labels = append(
			labels,
			locofile.ExpiryRuleLabel(locofile.BucketExpiryRule{Folder: rule.GetPrefix(), Days: rule.GetDays()}),
		)
	}
	return strings.Join(labels, ", ")
}
