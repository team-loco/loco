package audit

import (
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/internal/session"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
)

const (
	defaultLimit = 50
	maxPageSize  = 500
	outcomeOK    = "succeeded"
)

var errLimit = errors.New("--limit must be at least 1")

type listFlags struct {
	since, until string
	actor        string
	actorType    string
	actions      []string
	resource     string
	limit        int
}

func newListCmd() *cobra.Command {
	var f listFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List audit records, newest first",
		Long: `List the audit records of the current organization, newest first: when, who, what and the
target. Only organization admins read the audit log.

--workspace narrows the list to one workspace's records and the organization's own.
--since and --until take a duration ago, such as 24h, or a timestamp such as 2026-12-01T09:00:00Z;
the range starts at --since (inclusive) and ends before --until. --actor takes the ID of a
user or API token; -o json shows the IDs.`,
		Example: `  loco audit list
  loco audit list --since 24h --action secret.set --action secret.unset
  loco audit list --workspace production --resource web --limit 200
  loco audit list --actor-type system --since 2026-12-01T00:00:00Z --until 2026-12-02T00:00:00Z
  loco audit list -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runList(cmd, f) },
	}
	cmdutil.AddOrgFlags(cmd)
	cmd.Flags().String("workspace", "", "Only this workspace's records and the organization's own (name or ID)")
	cmd.Flags().StringVar(&f.since, "since", "", "Only records since a duration ago (24h) or an RFC 3339 time")
	cmd.Flags().StringVar(&f.until, "until", "", "Only records before a duration ago (1h) or an RFC 3339 time")
	cmd.Flags().StringVar(&f.actor, "actor", "", "Only records this user or API token ID acted in")
	cmd.Flags().StringVar(&f.actorType, "actor-type", "", "Only principals of this type: user, api_token or system")
	cmd.Flags().StringArrayVar(&f.actions, "action", nil, "Only records of this action, such as secret.set; repeatable")
	cmd.Flags().StringVar(&f.resource, "resource", "", "Only records about this service or job (name or ID)")
	cmd.Flags().IntVarP(&f.limit, "limit", "n", defaultLimit, "Number of records to show")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runList(cmd *cobra.Command, f listFlags) error {
	if f.limit < 1 {
		return errLimit
	}
	now := time.Now()
	start, err := parseTime(f.since, now)
	if err != nil {
		return fmt.Errorf("--since: %w", err)
	}
	end, err := parseTime(f.until, now)
	if err != nil {
		return fmt.Errorf("--until: %w", err)
	}
	if f.actor != "" {
		if _, err = uuid.Parse(f.actor); err != nil {
			return fmt.Errorf("--actor must be a user or API token ID: %w", err)
		}
	}

	ctx := cmd.Context()
	t, err := cmdutil.ResolveLogin(cmd)
	if err != nil {
		return err
	}
	orgID, err := resolveOrgID(cmd, t)
	if err != nil {
		return err
	}
	req := &auditv1.ListAuditRequest{
		OrgId:     orgID,
		StartTime: start,
		EndTime:   end,
		Actions:   f.actions,
		ActorId:   f.actor,
		ActorType: f.actorType,
		PageSize:  int32(min(f.limit, maxPageSize)),
	}
	if err = scopeRequest(cmd, t, req, f.resource); err != nil {
		return err
	}

	records, err := paginate.First(f.limit, func(token string) ([]*auditv1.AuditRecord, string, error) {
		req.PageToken = token
		resp, listErr := t.Clients.Audit.ListAudit(ctx, req)
		if listErr != nil {
			return nil, "", listErr
		}
		return resp.GetRecords(), resp.GetNextPageToken(), nil
	})
	if err != nil {
		return fmt.Errorf("list audit records: %w", err)
	}

	if cmdutil.JSONOutput(cmd) {
		return cmdutil.WriteJSON(cmd.OutOrStdout(), &auditv1.ListAuditResponse{Records: records})
	}
	if len(records) == 0 {
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "No audit records match.")
		return err
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TIME\tWHO\tACTION\tTARGET")
	for _, record := range records {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
			record.GetOccurredAt().AsTime().UTC().Format(time.RFC3339),
			who(record), action(record), target(record),
		)
	}
	return w.Flush()
}

// resolveOrgID passes an organization ID to the API as given, so an organization-owned token that
// is no user's member can read its audit log; only a name is looked up among the caller's organizations.
func resolveOrgID(cmd *cobra.Command, t cmdutil.Target) (string, error) {
	ref, err := cmdutil.ResolveOrg(cmd, session.Load)
	if err != nil {
		return "", err
	}
	if _, parseErr := uuid.Parse(ref); parseErr == nil {
		return ref, nil
	}
	org, err := cmdutil.FindUserOrg(cmd.Context(), t.Clients, ref)
	if err != nil {
		return "", err
	}
	return org.GetId(), nil
}

// scopeRequest narrows req to the --workspace and --resource the command names. A workspace ID goes
// to the API as given, so an admin can read a workspace they are not a member of.
func scopeRequest(cmd *cobra.Command, t cmdutil.Target, req *auditv1.ListAuditRequest, resource string) error {
	workspace, err := cmd.Flags().GetString("workspace")
	if err != nil {
		return fmt.Errorf("error reading workspace flag: %w", err)
	}
	named := isName(resource)
	if _, parseErr := uuid.Parse(workspace); parseErr == nil {
		t.WorkspaceID = workspace
	} else if workspace != "" || named {
		if t, err = t.WithWorkspace(cmd.Context(), cmd); err != nil {
			return err
		}
	}
	if workspace != "" {
		req.WorkspaceId = t.WorkspaceID
	}
	req.ResourceId = resource
	if named {
		service, serviceErr := t.Service(cmd.Context(), resource)
		if serviceErr != nil {
			return serviceErr
		}
		req.ResourceId = service.GetId()
	}
	return nil
}

// isName reports whether ref is a name rather than an ID; empty is neither.
func isName(ref string) bool {
	if ref == "" {
		return false
	}
	_, err := uuid.Parse(ref)
	return err != nil
}

// parseTime reads a duration ago or an RFC 3339 timestamp; empty is no bound.
func parseTime(value string, now time.Time) (*timestamppb.Timestamp, error) {
	if value == "" {
		return nil, nil
	}
	if d, err := time.ParseDuration(value); err == nil {
		if d < 0 {
			return nil, fmt.Errorf("%q must not be negative", value)
		}
		return timestamppb.New(now.Add(-d)), nil
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, fmt.Errorf("%q is neither a duration such as 24h nor an RFC 3339 time", value)
	}
	return timestamppb.New(t), nil
}

// who names the principal, with the email when it has one.
func who(record *auditv1.AuditRecord) string {
	p := record.GetPrincipal()
	name := p.GetName()
	switch {
	case p.GetEmail() != "":
		name = p.GetEmail()
	case name == "":
		name = p.GetType()
	case p.GetType() == "api_token":
		name = "token " + name
	}
	if record.GetActedAsOperator() {
		name += " (Loco admin)"
	}
	return name
}

// action is the record's action, with its outcome when it did not succeed.
func action(record *auditv1.AuditRecord) string {
	if outcome := record.GetOutcome(); outcome != "" && outcome != outcomeOK {
		return record.GetAction() + " (" + outcome + ")"
	}
	return record.GetAction()
}

func target(record *auditv1.AuditRecord) string {
	t := record.GetTarget()
	if t.GetType() == "" {
		return "-"
	}
	name := t.GetName()
	if name == "" {
		name = t.GetId()
	}
	return t.GetType() + " " + name
}
