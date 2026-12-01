package main

import (
	"errors"
	"fmt"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"

	"github.com/team-loco/loco/controller/internal/builds"
	"github.com/team-loco/loco/controller/internal/controller"
)

const (
	reconcilerApplication       = "application"
	reconcilerBuild             = "build"
	applicationLeaderElectionID = "be6ed5b1.loco.io"
	buildLeaderElectionID       = "loco-build-controller.loco.io"
	applicationServiceName      = "loco-controller"
	buildServiceName            = "loco-build-controller"
)

var (
	errGatewayMissing          = errors.New("the application reconciler requires " + envGateway)
	errWorkspacePrefixMissing  = errors.New("the application reconciler requires " + envWorkspacePrefix)
	errMinReadySecondsMissing  = errors.New("the application reconciler requires " + envMinReadySeconds)
	errDrainSecondsMissing     = errors.New("the application reconciler requires " + envDrainSeconds)
	errHealthyAfterMissing     = errors.New("the application reconciler requires " + envHealthyAfterSeconds)
	errDiskRequestMissing      = errors.New("the application reconciler requires " + envDiskRequest)
	errDiskLimitMissing        = errors.New("the application reconciler requires " + envDiskLimit)
	errDiskRequestAboveLimit   = errors.New(envDiskRequest + " must not exceed " + envDiskLimit)
	errNoLocoNamespace         = errors.New("registry secrets require " + envLocoNamespace)
	errNoPushSecret            = errors.New("builds require a registry push secret outside registry token mode")
	errStaticSecretInTokenMode = errors.New(
		"registry token mode reads the agent's registry Secrets; unset " +
			envRegistryPullSecretName + " and the build push secret",
	)
)

type reconcilerSetup struct {
	serviceName      string
	leaderElectionID string
	cache            cache.Options
	register         func(ctrl.Manager) error
}

func selectReconciler(name string, operator operatorConfig) (reconcilerSetup, error) {
	switch name {
	case reconcilerApplication:
		return applicationSetup(operator)
	case reconcilerBuild:
		return buildSetup(operator)
	default:
		return reconcilerSetup{}, fmt.Errorf(
			"--reconciler must be %q or %q, got %q",
			reconcilerApplication,
			reconcilerBuild,
			name,
		)
	}
}

func applicationSetup(operator operatorConfig) (reconcilerSetup, error) {
	if err := operator.Telemetry.Validate(); err != nil {
		return reconcilerSetup{}, fmt.Errorf("application configuration: %w", err)
	}
	if operator.Gateway == "" {
		return reconcilerSetup{}, errGatewayMissing
	}
	if operator.WorkspaceNamespacePrefix == "" {
		return reconcilerSetup{}, errWorkspacePrefixMissing
	}
	if operator.MinReadySeconds == nil {
		return reconcilerSetup{}, errMinReadySecondsMissing
	}
	if operator.DrainSeconds == nil {
		return reconcilerSetup{}, errDrainSecondsMissing
	}
	if operator.HealthyAfterSeconds == nil {
		return reconcilerSetup{}, errHealthyAfterMissing
	}
	if operator.DiskRequest == nil {
		return reconcilerSetup{}, errDiskRequestMissing
	}
	if operator.DiskLimit == nil {
		return reconcilerSetup{}, errDiskLimitMissing
	}
	if operator.DiskRequest.Cmp(*operator.DiskLimit) > 0 {
		return reconcilerSetup{}, errDiskRequestAboveLimit
	}
	if operator.RegistryTokenMode && operator.PullSecretName != "" {
		return reconcilerSetup{}, errStaticSecretInTokenMode
	}
	if (operator.RegistryTokenMode || operator.PullSecretName != "") && operator.LocoNamespace == "" {
		return reconcilerSetup{}, errNoLocoNamespace
	}
	cacheOptions := controller.CacheOptions(
		operator.LocoNamespace,
		operator.PullSecretName,
		operator.RegistryTokenMode,
	)
	register := func(mgr ctrl.Manager) error {
		reconciler := &controller.ApplicationReconciler{
			Client:                   mgr.GetClient(),
			Scheme:                   mgr.GetScheme(),
			APIReader:                mgr.GetAPIReader(),
			LocoNamespace:            operator.LocoNamespace,
			PullSecretName:           operator.PullSecretName,
			RegistryTokenMode:        operator.RegistryTokenMode,
			Gateway:                  operator.Gateway,
			WorkspaceNamespacePrefix: operator.WorkspaceNamespacePrefix,
			Telemetry:                operator.Telemetry,
			Disk:                     controller.Disk{Request: *operator.DiskRequest, Limit: *operator.DiskLimit},
			MinReadySeconds:          *operator.MinReadySeconds,
			DrainSeconds:             *operator.DrainSeconds,
			HealthyAfter:             time.Duration(*operator.HealthyAfterSeconds) * time.Second,
		}
		return reconciler.SetupWithManager(mgr)
	}
	return reconcilerSetup{
		serviceName:      applicationServiceName,
		leaderElectionID: applicationLeaderElectionID,
		cache:            cacheOptions,
		register:         register,
	}, nil
}

func buildSetup(operator operatorConfig) (reconcilerSetup, error) {
	buildConfig, err := builds.ParseConfig(operator.RawBuildConfig)
	if err != nil {
		return reconcilerSetup{}, fmt.Errorf("build configuration: %w", err)
	}
	staticSecretSet := operator.PullSecretName != "" || buildConfig.PushSecretName != ""
	if operator.RegistryTokenMode && staticSecretSet {
		return reconcilerSetup{}, errStaticSecretInTokenMode
	}
	if !operator.RegistryTokenMode && buildConfig.PushSecretName == "" {
		return reconcilerSetup{}, errNoPushSecret
	}
	if staticSecretSet && operator.LocoNamespace == "" {
		return reconcilerSetup{}, errNoLocoNamespace
	}
	cacheOptions := builds.CacheOptions(buildConfig.Namespace)
	register := func(mgr ctrl.Manager) error {
		reconciler := &builds.Reconciler{
			Client:            mgr.GetClient(),
			Scheme:            mgr.GetScheme(),
			APIReader:         mgr.GetAPIReader(),
			Config:            buildConfig,
			LocoNamespace:     operator.LocoNamespace,
			PullSecretName:    operator.PullSecretName,
			RegistryTokenMode: operator.RegistryTokenMode,
		}
		return reconciler.SetupWithManager(mgr)
	}
	return reconcilerSetup{
		serviceName:      buildServiceName,
		leaderElectionID: buildLeaderElectionID,
		cache:            cacheOptions,
		register:         register,
	}, nil
}
