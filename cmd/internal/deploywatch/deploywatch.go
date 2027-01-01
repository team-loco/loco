// Package deploywatch follows a deployment's WatchDeployment stream until the deployment ends.
package deploywatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"connectrpc.com/connect/v2"
	"golang.org/x/net/http2"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
)

const (
	retryDelay = time.Second
	// reconnectTimeout is how long new streams may go without delivering an event.
	reconnectTimeout = 5 * time.Minute
)

// errNoEvent is why a wait ended when its first stream hung.
var errNoEvent = errors.New("the API sent no event")

// Follow calls onEvent with each event of the deployment's watch stream and returns the deployment
// once it ended: running and started, superseded, failed or canceled. It reopens a dropped
// stream where the last activity entry left off, until no stream delivers an event for
// reconnectTimeout, and stops with the context's error when ctx ends.
func Follow(
	ctx context.Context,
	client deploymentv1connect.DeploymentServiceClient,
	id string,
	onEvent func(*deploymentv1.WatchDeploymentResponse) error,
) (*deploymentv1.Deployment, error) {
	var cursor int64
	// streams ends with ctx, and when silence runs out. silence runs from the start and
	// from each drop until the next event.
	streams, giveUp := context.WithCancel(ctx)
	defer giveUp()
	silence := time.AfterFunc(reconnectTimeout, giveUp)
	defer silence.Stop()
	delivering := false
	dropped := errNoEvent
	for {
		stream, err := client.WatchDeployment(
			streams,
			&deploymentv1.WatchDeploymentRequest{DeploymentId: id, AfterSeq: cursor},
		)
		if err == nil {
			for {
				event, receiveErr := stream.Receive()
				if receiveErr != nil {
					err = errors.Join(receiveErr, stream.Close())
					break
				}
				silence.Stop()
				delivering = true
				for _, entry := range event.GetActivity() {
					cursor = entry.GetSeq()
				}
				if eventErr := onEvent(event); eventErr != nil {
					return nil, errors.Join(eventErr, stream.Close())
				}
				if !event.GetHasMoreActivity() && Ended(event.GetDeployment()) {
					return event.GetDeployment(), stream.Close()
				}
			}
		}
		if streams.Err() == nil {
			if !retryable(err) {
				return nil, fmt.Errorf("watch deployment %s: %w", id, err)
			}
			dropped = err
		}
		if delivering {
			silence.Reset(reconnectTimeout)
			delivering = false
		}
		select {
		case <-time.After(retryDelay):
			continue
		case <-streams.Done():
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("watch deployment %s: %w", id, ctx.Err())
		}
		return nil, fmt.Errorf("watch deployment %s: could not reconnect for %s: %w", id, reconnectTimeout, dropped)
	}
}

// retryable is whether a watch stream's error is a dropped connection a new stream can resume.
// An HTTP/2 reset arrives as CodeInternal, like an internal error of the API, which has no StreamError.
func retryable(err error) bool {
	if _, reset := errors.AsType[http2.StreamError](err); reset {
		return true
	}
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded:
		return true
	default:
		return errors.Is(err, io.EOF)
	}
}

// Ended is whether the deployment reached an end state. A deployment runs before it starts while
// its replicas are ready but not yet available.
func Ended(d *deploymentv1.Deployment) bool {
	switch d.GetStatus() {
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING:
		return d.GetStartedAt() != nil
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_SUPERSEDED,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELED:
		return true
	default:
		return false
	}
}
