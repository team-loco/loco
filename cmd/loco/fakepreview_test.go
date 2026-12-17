package main

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	previewv1 "github.com/team-loco/loco/gen/go/loco/preview/v1"
	"github.com/team-loco/loco/gen/go/loco/preview/v1/previewv1connect"
)

// fakePreviewSlug is the slug the fake gives every preview.
const fakePreviewSlug = "ref-abc123"

type fakePreviewService struct {
	previewv1connect.UnimplementedPreviewServiceHandler

	api *fakeAPI
}

// CreatePreview adds the preview environment once and returns it.
func (s *fakePreviewService) CreatePreview(
	ctx context.Context,
	req *previewv1.CreatePreviewRequest,
) (*previewv1.CreatePreviewResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: previewv1connect.PreviewServiceCreatePreviewProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id, exists := f.platform.environmentID(fakePreviewSlug)
	if !exists {
		f.platform.addEnvironment(fakePreviewSlug)
		env := f.platform.environments[len(f.platform.environments)-1]
		env.Kind = environmentv1.EnvironmentKind_ENVIRONMENT_KIND_PREVIEW
		id = env.GetId()
	}
	return &previewv1.CreatePreviewResponse{Preview: &previewv1.Preview{
		EnvironmentId: id,
		Slug:          fakePreviewSlug,
		Ref:           req.GetRef(),
		ExpiresAt:     timestamppb.New(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)),
	}}, nil
}
