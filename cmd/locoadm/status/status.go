package status

import (
	"encoding/json"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/auth"
	"github.com/team-loco/loco/cmd/internal/skew"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

type clusterStatus struct {
	Cluster     json.RawMessage `json:"cluster"`
	Enrollment  string          `json:"enrollment"`
	VersionSkew skew.Skew       `json:"versionSkew"`
}

func Command() *cobra.Command {
	command := &cobra.Command{
		Use:   "status",
		Short: "Read cluster enrollment, heartbeats and administrators from the API",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			login, err := auth.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			config, err := login.Clients.Config.GetConfig(cmd.Context(), &configv1.GetConfigRequest{})
			if err != nil {
				return err
			}
			clusters, err := login.Clients.ClusterAdmin.ListClusters(cmd.Context(), &clusterv1.ListClustersRequest{})
			if err != nil {
				return err
			}
			roles, err := login.Clients.SystemRole.ListSystemRoles(cmd.Context(), &adminv1.ListSystemRolesRequest{})
			if err != nil {
				return err
			}
			report := struct {
				APIVersion      string          `json:"apiVersion"`
				UnclaimedAdmins []string        `json:"unclaimedAdmins"`
				Clusters        []clusterStatus `json:"clusters"`
			}{APIVersion: config.GetApiVersion(), UnclaimedAdmins: []string{}, Clusters: []clusterStatus{}}
			for _, unclaimed := range roles.GetUnclaimed() {
				if unclaimed.GetRole() == adminv1.SystemRole_SYSTEM_ROLE_ADMIN {
					report.UnclaimedAdmins = append(report.UnclaimedAdmins, unclaimed.GetEmail())
				}
			}
			for _, cluster := range clusters.GetClusters() {
				encoded, err := protojson.Marshal(cluster)
				if err != nil {
					return err
				}
				enrollment := "pending"
				if cluster.GetAgentKeyFingerprint() != "" {
					enrollment = "enrolled"
				}
				report.Clusters = append(
					report.Clusters,
					clusterStatus{
						Cluster:     encoded,
						Enrollment:  enrollment,
						VersionSkew: skew.Between(config.GetApiVersion(), cluster.GetAgentVersion()),
					},
				)
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		},
	}
	command.Flags().String("host", "", "API host URL")
	return command
}
