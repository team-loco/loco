package main

import (
	"context"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

const fakeVolumeRetention = 72 * time.Hour

// fakeVolumeTime is when the fake measures a volume and when it deletes the files of a deleted one.
var fakeVolumeTime = timestamppb.New(time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC))

// cmdFakeVolume runs a volume subcommand of fakeapi and reports whether args named one.
func cmdFakeVolume(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	platform := api.platform
	switch args[0] {
	case "volume":
		requireArgs(ts, neg, args, 4, "fakeapi volume <name> <region> <gibibytes>")
		size, err := strconv.ParseInt(args[3], 10, 32)
		ts.Check(err)
		spec := &deploymentv1.VolumeSpec{Region: args[2], SizeGib: int32(size)}
		addFakeVolume(platform, args[1], spec, platform.environments[0])
	case "volume-used":
		requireArgs(ts, neg, args, 4, "fakeapi volume-used <name> <user> <bytes>")
		used, err := strconv.ParseInt(args[3], 10, 64)
		ts.Check(err)
		volume := platform.resourceBySlug(args[1])
		volume.Environments[0].Volume.UsedBy = &resourcev1.VolumeUser{ResourceSlug: args[2]}
		platform.volumeUsage = append(platform.volumeUsage, &resourcev1.VolumeUsage{
			ResourceId: volume.GetId(), UsedBytes: used, MeasuredAt: fakeVolumeTime,
		})
	case "volume-problem":
		requireArgs(ts, neg, args, 4, "fakeapi volume-problem <name> <message> <detail>")
		volume := platform.resourceBySlug(args[1])
		volume.EnvironmentStatuses[0].Regions = []*resourcev1.RegionStatus{{Message: &args[2], Detail: args[3]}}
	case "volume-backups":
		requireArgs(ts, neg, args, 3, "fakeapi volume-backups <name> <response as JSON>")
		response := &resourcev1.ListVolumeBackupsResponse{}
		ts.Check(protojson.Unmarshal([]byte(ts.ReadFile(args[2])), response))
		platform.volumeBackups[platform.resourceBySlug(args[1]).GetId()] = response
	default:
		return false
	}
	return true
}

// addFakeVolume adds a healthy volume that nothing uses and returns its ID.
func addFakeVolume(
	platform *fakePlatform, name string, spec *deploymentv1.VolumeSpec, env *environmentv1.Environment,
) string {
	platform.addResource(name)
	res := platform.resourceBySlug(name)
	res.Type = resourcev1.ResourceType_RESOURCE_TYPE_VOLUME
	res.Environments = []*resourcev1.ResourceEnvironment{{
		EnvironmentId: env.GetId(),
		Spec:          &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{Volume: spec}},
		Volume:        &resourcev1.VolumeState{},
	}}
	healthy := resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY
	res.EnvironmentStatuses = []*resourcev1.EnvironmentStatus{{
		EnvironmentId: env.GetId(), EnvironmentSlug: env.GetSlug(), Status: healthy,
		Regions: []*resourcev1.RegionStatus{{Region: spec.GetRegion(), Status: healthy}},
	}}
	return res.GetId()
}

// volumeEnvironment is the volume as the environment holds it. The caller holds the API's lock.
func (s *fakeResourceService) volumeEnvironment(
	resourceID, environmentID string,
) (*resourcev1.Resource, *resourcev1.ResourceEnvironment, error) {
	for _, res := range s.api.platform.resources {
		if res.GetId() == resourceID && res.GetEnvironments()[0].GetEnvironmentId() == environmentID {
			return res, res.GetEnvironments()[0], nil
		}
	}
	return nil, nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
}

func (s *fakeResourceService) UpdateResource(
	ctx context.Context, req *resourcev1.UpdateResourceRequest,
) (*resourcev1.UpdateResourceResponse, error) {
	if err := s.recordObjectCall(ctx, "UpdateResource"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	_, environment, err := s.volumeEnvironment(req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	volume := environment.GetSpec().GetVolume()
	if req.GetVolumeSizeGib() < volume.GetSizeGib() {
		return nil, connect.NewError(connect.CodeInvalidArgument, "a volume cannot get smaller than its disk")
	}
	volume.SizeGib = req.GetVolumeSizeGib()
	return &resourcev1.UpdateResourceResponse{}, nil
}

func (s *fakeResourceService) DeleteVolume(
	ctx context.Context, req *resourcev1.DeleteVolumeRequest,
) (*resourcev1.DeleteVolumeResponse, error) {
	if err := s.recordObjectCall(ctx, "DeleteVolume"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	volume, environment, err := s.volumeEnvironment(req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	state := environment.GetVolume()
	switch {
	case req.GetConfirmSlug() != volume.GetSlug():
		return nil, connect.NewError(connect.CodeInvalidArgument, "the confirmation does not match the volume's name")
	case req.GetSkipRetention() && state.GetDeleteAfter() == nil:
		return nil, connect.NewError(connect.CodeFailedPrecondition, "the volume is not being deleted")
	case req.GetSkipRetention():
		s.api.platform.resources = slices.DeleteFunc(s.api.platform.resources, func(res *resourcev1.Resource) bool {
			return res == volume
		})
		return &resourcev1.DeleteVolumeResponse{}, nil
	}
	state.DeleteAfter = fakeVolumeTime
	volume.EnvironmentStatuses[0].Status = resourcev1.ResourceStatus_RESOURCE_STATUS_DELETING
	return &resourcev1.DeleteVolumeResponse{DeleteAfter: fakeVolumeTime}, nil
}

func (s *fakeResourceService) RestoreVolume(
	ctx context.Context, req *resourcev1.RestoreVolumeRequest,
) (*resourcev1.RestoreVolumeResponse, error) {
	if err := s.recordObjectCall(ctx, "RestoreVolume"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	volume, environment, err := s.volumeEnvironment(req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	environment.Volume.DeleteAfter = nil
	volume.EnvironmentStatuses[0].Status = resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY
	return &resourcev1.RestoreVolumeResponse{}, nil
}

func (s *fakeResourceService) ListVolumeUsage(
	ctx context.Context, _ *resourcev1.ListVolumeUsageRequest,
) (*resourcev1.ListVolumeUsageResponse, error) {
	if err := s.recordObjectCall(ctx, "ListVolumeUsage"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	return &resourcev1.ListVolumeUsageResponse{Volumes: s.api.platform.volumeUsage}, nil
}

func (s *fakeResourceService) ListVolumeBackups(
	ctx context.Context, req *resourcev1.ListVolumeBackupsRequest,
) (*resourcev1.ListVolumeBackupsResponse, error) {
	if err := s.recordObjectCall(ctx, "ListVolumeBackups"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	if _, _, err := s.volumeEnvironment(req.GetResourceId(), req.GetEnvironmentId()); err != nil {
		return nil, err
	}
	return s.api.platform.volumeBackups[req.GetResourceId()], nil
}

func (s *fakeResourceService) TriggerVolumeBackup(
	ctx context.Context, req *resourcev1.TriggerVolumeBackupRequest,
) (*resourcev1.TriggerVolumeBackupResponse, error) {
	if err := s.recordObjectCall(ctx, "TriggerVolumeBackup"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	if _, _, err := s.volumeEnvironment(req.GetResourceId(), req.GetEnvironmentId()); err != nil {
		return nil, err
	}
	s.api.platform.volumeBackups[req.GetResourceId()].RequestedAt = fakeVolumeTime
	return &resourcev1.TriggerVolumeBackupResponse{RequestedAt: fakeVolumeTime}, nil
}
