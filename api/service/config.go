package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/team-loco/loco/api/auth"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/observabilityconfig"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// configCacheControl lets shared caches keep the response briefly; it holds only process-wide values.
const configCacheControl = "public, max-age=60"

// ConfigServer implements the ConfigService, returning default values for use by the CLI and UI.
type ConfigServer struct {
	settings          ConfigSettings
	webAuthEnabled    bool
	orgLinks          []*configv1.OrgLink
	queries           genDb.Querier
	warnDefaultRegion sync.Once
}

// ConfigSettings holds the install-wide values GetConfig reports.
type ConfigSettings struct {
	APIVersion          string
	MinCLIVersion       string
	SchemaURL           string
	ServiceDefaults     servicedefaults.Defaults
	AuthIssuers         []auth.IssuerConfig
	OrgLinks            []OrgLink
	APITokenMaxLifetime time.Duration
	CountLimits         *configv1.CountLimits
	SystemRetentionDays int32
	HistoryRetention    *configv1.HistoryRetention
	DefaultRegion       string
	DeploymentMode      configv1.DeploymentMode
	BucketLinkTTL       time.Duration
}

func NewConfigServer(settings ConfigSettings, queries genDb.Querier) *ConfigServer {
	_, webAuthEnabled := auth.WebIssuer(settings.AuthIssuers)
	return &ConfigServer{
		settings:       settings,
		webAuthEnabled: webAuthEnabled,
		orgLinks:       orgLinksProto(settings.OrgLinks),
		queries:        queries,
	}
}

// liveDefaultRegion returns the configured region, or the installation's only one, while ListRegions lists it.
func (s *ConfigServer) liveDefaultRegion(ctx context.Context) (string, error) {
	region := s.settings.DefaultRegion
	if region == "" {
		var err error
		if region, err = s.onlyRegion(ctx); region == "" || err != nil {
			return "", err
		}
	}
	listed, err := s.queries.ListClusterRegions(ctx, genDb.ListClusterRegionsParams{
		Platform: string(s.settings.ServiceDefaults.TargetPlatform),
	})
	if err != nil {
		return "", fmt.Errorf("list cluster regions: %w", err)
	}
	if slices.ContainsFunc(listed, func(r genDb.ListClusterRegionsRow) bool { return r.Region == region }) {
		return region, nil
	}
	if s.settings.DefaultRegion != "" {
		s.warnDefaultRegion.Do(func() {
			slog.WarnContext(ctx, "LOCO_DEFAULT_REGION is not a live region; ignoring it", "region", region)
		})
	}
	return "", nil
}

// onlyRegion returns the one region that has clusters, deactivated ones included, or "".
func (s *ConfigServer) onlyRegion(ctx context.Context) (string, error) {
	regions, err := s.queries.ListAdminRegions(ctx)
	if err != nil {
		return "", fmt.Errorf("list regions: %w", err)
	}
	regions = slices.DeleteFunc(regions, func(r genDb.ListAdminRegionsRow) bool { return r.ClusterCount == 0 })
	if len(regions) != 1 {
		return "", nil
	}
	return regions[0].Code, nil
}

func (s *ConfigServer) GetConfig(
	ctx context.Context,
	_ *configv1.GetConfigRequest,
) (*configv1.GetConfigResponse, error) {
	if info, ok := connect.CallInfoForServerContext(ctx); ok {
		info.ResponseHeader().Set("Cache-Control", configCacheControl)
	}
	defaultRegion, err := s.liveDefaultRegion(ctx)
	if err != nil {
		return nil, err
	}
	health := configplan.Health(s.settings.ServiceDefaults.Health())
	return &configv1.GetConfigResponse{
		MinCliVersion:              s.settings.MinCLIVersion,
		ApiVersion:                 s.settings.APIVersion,
		ApiTokenMaxLifetimeSeconds: int64(s.settings.APITokenMaxLifetime / time.Second),
		SchemaUrl:                  s.settings.SchemaURL,
		WebAuthEnabled:             s.webAuthEnabled,
		DefaultRegion:              defaultRegion,
		DeploymentMode:             s.settings.DeploymentMode,
		OrgLinks:                   s.orgLinks,
		CountLimits:                s.settings.CountLimits,
		SystemRetentionDays:        s.settings.SystemRetentionDays,
		HistoryRetention:           s.settings.HistoryRetention,
		BucketLinkLifetime:         durationpb.New(s.settings.BucketLinkTTL),
		VolumeRetention:            durationpb.New(volumeRetention),
		SizeLimits: &configv1.SizeLimits{
			MinCpuMillis:   locoControllerV1.MinCPUMillis,
			MaxCpuMillis:   locoControllerV1.MaxCPUMillis,
			MinMemoryBytes: locoControllerV1.MinMemoryBytes,
			MaxMemoryBytes: locoControllerV1.MaxMemoryBytes,
			MinReplicas:    locoControllerV1.MinReplicas,
			MaxReplicas:    locoControllerV1.MaxReplicas,
		},
		ServiceDefaults: &configv1.DefaultServiceConfig{
			Observability: observabilityconfig.Defaults().Proto(),
			HealthCheck:   healthCheckFor(&health),
			Cpu:           s.settings.ServiceDefaults.CPU,
			Memory:        s.settings.ServiceDefaults.Memory,
			MinReplicas:   s.settings.ServiceDefaults.MinReplicas,
			MaxReplicas:   s.settings.ServiceDefaults.MaxReplicas,
			CpuTarget:     s.settings.ServiceDefaults.CPUTarget,
			FailurePolicy: s.settings.ServiceDefaults.FailurePolicy(nil, nil, nil).Proto(),
		},
		JobDefaults: &configv1.DefaultJobConfig{
			Observability:      observabilityconfig.Defaults().Proto(),
			Cpu:                s.settings.ServiceDefaults.CPU,
			Memory:             s.settings.ServiceDefaults.Memory,
			TimeoutSeconds:     s.settings.ServiceDefaults.JobTimeout,
			MinIntervalSeconds: s.settings.ServiceDefaults.JobMinInterval,
			MaxTimeoutSeconds:  locoControllerV1.MaxJobTimeoutSeconds,
			MaxRetries:         locoControllerV1.MaxJobRetries,
		},
		BucketCorsDefaults: servicedefaults.BucketCORS(),
		Databases:          databaseDefaults(),
	}, nil
}
