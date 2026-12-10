package token

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
)

const secondsPerDay = int64(24 * time.Hour / time.Second)

var errSessionRequired = errors.New(
	"creating API tokens requires a signed-in session: unset LOCO_TOKEN and run 'loco login'",
)

func buildCreateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a new API token",
		Long: `Create a new access token with specified scopes.

The token string is only displayed once upon creation - save it securely.

Tokens can be scoped to different entity types:
  - user (default): Personal tokens for your account
  - org: Organization-level tokens
  - workspace: Workspace-scoped tokens
  - resource: Resource-specific tokens`,
		Args: cobra.ExactArgs(1),
		Example: `  # Create a personal API token with read access
  loco token create my-ci-token --scope read

  # Create a personal token with write access, expires in 7 days
  loco token create deploy-token --scope write --expires 7d

  # Create an organization-scoped token
  loco token create org-deploy-token --entity-type org --entity-id <organization-id> --scope write

  # Create a workspace-scoped token
  loco token create ws-token --entity-type workspace --entity-id <workspace-id> --scope admin`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			asJSON, err := cmdutil.JSONOutput(cmd)
			if err != nil {
				return err
			}

			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}

			name := args[0]

			entityTypeStr, err := cmd.Flags().GetString("entity-type")
			if err != nil {
				return fmt.Errorf("failed to get entity-type flag: %w", err)
			}
			requestedEntityID, err := cmd.Flags().GetString("entity-id")
			if err != nil {
				return fmt.Errorf("failed to get entity-id flag: %w", err)
			}

			entityType, err := parseEntityType(entityTypeStr)
			if err != nil {
				return err
			}

			entityID, err := resolveEntityID(ctx, target.Clients.User, entityType, entityTypeStr, requestedEntityID)
			if err != nil {
				return err
			}

			scopeStrs, err := cmd.Flags().GetStringSlice("scope")
			if err != nil {
				return fmt.Errorf("failed to get scope flag: %w", err)
			}
			var scopes []*tokenv1.EntityScope
			for _, s := range scopeStrs {
				parsedScope, parseErr := parseScope(s)
				if parseErr != nil {
					return parseErr
				}
				scopes = append(scopes, &tokenv1.EntityScope{
					Scope:      parsedScope,
					EntityType: entityType,
					EntityId:   entityID,
				})
			}

			expiresStr, err := cmd.Flags().GetString("expires")
			if err != nil {
				return fmt.Errorf("failed to get expires flag: %w", err)
			}
			expiresSec, err := parseDuration(expiresStr)
			if err != nil {
				return err
			}
			config, err := target.Clients.Config.GetConfig(ctx, &configv1.GetConfigRequest{})
			if err != nil {
				return fmt.Errorf("failed to get token lifetime limit: %w", err)
			}
			maximum := config.GetApiTokenMaxLifetimeSeconds()
			if !cmd.Flags().Changed("expires") {
				expiresSec = min(expiresSec, maximum)
			}
			if expiresSec <= 0 || expiresSec > maximum {
				return fmt.Errorf("token expiration must be between 1 and %d seconds", maximum)
			}

			req := &tokenv1.CreateTokenRequest{
				Name:         name,
				EntityType:   entityType,
				EntityId:     entityID,
				Scopes:       scopes,
				ExpiresInSec: expiresSec,
			}

			resp, err := target.Clients.Token.CreateToken(ctx, req)
			if target.APIToken && connect.CodeOf(err) == connect.CodePermissionDenied {
				return errSessionRequired
			}
			if err != nil {
				return fmt.Errorf("failed to create token: %w", err)
			}

			if asJSON {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Token created successfully!")
			fmt.Fprintln(cmd.OutOrStdout(), "")
			fmt.Fprintf(cmd.OutOrStdout(), "Name: %s\n", resp.GetTokenMetadata().GetName())
			fmt.Fprintf(cmd.OutOrStdout(), "Entity: %s (ID: %s)\n", entityTypeStr, entityID)
			fmt.Fprintf(cmd.OutOrStdout(), "Token: %s\n", resp.GetToken())
			fmt.Fprintln(cmd.OutOrStdout(), "")
			fmt.Fprintln(cmd.OutOrStdout(), "Save this token - it won't be shown again!")
			return nil
		},
	}

	cmd.Flags().String("host", "", "API host URL")
	cmd.Flags().StringSlice("scope", []string{"read"}, "Token scopes: read, write, admin")
	cmd.Flags().String("expires", "30d", "Token expiration (e.g., 1d, 7d; default capped at the server maximum)")
	cmd.Flags().String("entity-type", "user", "Entity type: user, org, workspace, resource")
	cmd.Flags().String("entity-id", "", "Entity ID (required for non-user entity types)")
	cmdutil.AddOutputFlag(cmd)

	return cmd
}

func parseScope(s string) (tokenv1.Scope, error) {
	switch strings.ToLower(s) {
	case "read":
		return tokenv1.Scope_SCOPE_READ, nil
	case "write":
		return tokenv1.Scope_SCOPE_WRITE, nil
	case "admin":
		return tokenv1.Scope_SCOPE_ADMIN, nil
	default:
		return tokenv1.Scope_SCOPE_UNSPECIFIED, fmt.Errorf("invalid scope %q: must be read, write, or admin", s)
	}
}

func parseDuration(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if before, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.ParseInt(before, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: days must be a whole number", s)
		}
		if days > math.MaxInt64/secondsPerDay || days < math.MinInt64/secondsPerDay {
			return 0, fmt.Errorf("invalid duration %q: duration is too large", s)
		}
		return days * secondsPerDay, nil
	}

	dur, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: use format like 1d, 7d, 30d or Go duration", s)
	}
	return int64(dur.Seconds()), nil
}
