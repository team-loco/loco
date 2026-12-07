package service

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/sourcebucket/sourcebuckettest"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
)

func TestBuildServiceDisabledWithoutConfig(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	resourceID := uuid.NewString()
	buildID := uuid.NewString()
	bucket := sourcebuckettest.New()

	tests := []struct {
		name   string
		config BuildConfig
		bucket SourceBucket
	}{
		{name: "no bucket", config: BuildConfig{RegistryHost: testRegistryHost, SourceMaxBytes: 10}},
		{name: "no registry", config: BuildConfig{SourceMaxBytes: 10}, bucket: bucket},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewBuildServer(nil, nil, tt.bucket, tt.config, limits.Defaults(), GitHubBuilds{})

			createReq := &buildv1.CreateBuildRequest{
				ResourceId:     resourceID,
				DockerfilePath: new(testDockerfile),
				SourceSize:     1,
			}
			_, createErr := s.CreateBuild(ctx, createReq)
			if code := connectCode(t, createErr); code != connect.CodeFailedPrecondition {
				t.Fatalf("create code = %v, want failed precondition", code)
			}

			startReq := &buildv1.StartBuildRequest{BuildId: buildID}
			_, startErr := s.StartBuild(ctx, startReq)
			if code := connectCode(t, startErr); code != connect.CodeFailedPrecondition {
				t.Fatalf("start code = %v, want failed precondition", code)
			}
		})
	}
}

func TestBuildToProtoReportsImageDeletion(t *testing.T) {
	t.Parallel()
	startedAt := time.Now()
	deletedAt := startedAt.Add(time.Minute)
	deleted := buildToProto(genDb.Build{ImageDeletionStartedAt: &startedAt, ImageDeletedAt: &deletedAt})
	if !deleted.GetImageDeletedAt().AsTime().Equal(deletedAt) {
		t.Fatal("deletion confirmation time does not match")
	}
	if !deleted.GetImageDeletionStartedAt().AsTime().Equal(startedAt) {
		t.Fatal("deletion start time does not match")
	}
	reserved := buildToProto(genDb.Build{ImageDeletionStartedAt: &startedAt})
	if reserved.GetImageDeletedAt() != nil {
		t.Fatal("a reserved image reports confirmed deletion")
	}
	if !reserved.GetImageDeletionStartedAt().AsTime().Equal(startedAt) {
		t.Fatal("a reserved image does not report deletion started")
	}
	available := buildToProto(genDb.Build{})
	if available.GetImageDeletedAt() != nil || available.GetImageDeletionStartedAt() != nil {
		t.Fatal("an available image reports deletion")
	}
}
