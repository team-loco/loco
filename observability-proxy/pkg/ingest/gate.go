package ingest

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/go-jose/go-jose/v4"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"google.golang.org/protobuf/types/known/timestamppb"

	ingestv1 "github.com/team-loco/loco/gen/go/loco/ingest/v1"
	"github.com/team-loco/loco/gen/go/loco/ingest/v1/ingestv1connect"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/ingesttoken"
	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/internal/systemtenant"
)

var (
	ErrUnauthenticated = errors.New("missing or invalid ingest token")
	ErrTokenExpired    = errors.New("ingest token expired")
	ErrClusterRevoked  = errors.New("cluster may not send telemetry")
	ErrAuthUnavailable = errors.New("ingest authorization unavailable")

	errJWKSStatus = errors.New("unexpected JWKS response status")
	errJWKSRecent = errors.New("token signed by an unknown key and the JWKS was refreshed recently")
)

// maxAnswerBytes is the largest API answer the gate reads; ListPlacementWindows grows with the workspaces on a cluster.
const maxAnswerBytes = 16 << 20

// maxOutage is how long the proxy uses its last placement and retention answers while the API is unreachable.
const maxOutage = time.Hour

type GateConfig struct {
	ControlPlaneURL     string
	RequestTimeout      time.Duration
	JWKSRefreshInterval time.Duration
	PlacementTTL        time.Duration
	RetentionTTL        time.Duration
	RefetchInterval     time.Duration
	ClockSkew           time.Duration
	// MaxRecordLateness is how far in the past a workspace's record may be.
	MaxRecordLateness time.Duration
	// SystemToken authenticates the control plane's own components; empty admits none.
	SystemToken string
	// SystemRetentionDays is how long the system tenant keeps each signal.
	SystemRetentionDays int32
}

type Gate struct {
	cfg        GateConfig
	http       *http.Client
	placements ingestv1connect.IngestServiceClient
	retention  *retentionCache

	keysMu sync.Mutex
	keys   jose.JSONWebKeySet
	// keysAsked is when the last JWKS fetch ended, whether or not it succeeded.
	keysAsked time.Time

	clustersMu sync.Mutex
	clusters   map[string]*clusterPlacements
}

type window struct {
	placedAt  time.Time
	removedAt time.Time
}

// snapshot is one ListPlacementWindows answer; retention applies to records that name no workspace.
type snapshot struct {
	// windows holds each placed workspace's windows.
	windows   map[string][]window
	retention *ingestv1.Retention
	// workspaces maps each resource of the placed workspaces to its workspace.
	workspaces map[string]string
	// fingerprint is the API's name for the answer.
	fingerprint []byte
	// fetchedAt is when the last ListPlacementWindows call that returned or confirmed the snapshot started.
	fetchedAt time.Time
}

type clusterPlacements struct {
	mu       sync.Mutex
	snapshot snapshot
	revoked  bool
	// outage is the last failure to reach the API, which answers every fetch before retryAt.
	outage  error
	retryAt time.Time
}

func NewGate(cfg GateConfig) *Gate {
	httpClient := &http.Client{Timeout: cfg.RequestTimeout}
	transport := connecthttp.NewTransport(httpClient, cfg.ControlPlaneURL, connecthttp.WithReadMaxBytes(maxAnswerBytes))
	client := ingestv1connect.NewIngestServiceClient(connect.NewClient(transport, rpc.RequestIDInterceptor))
	return &Gate{
		cfg:        cfg,
		http:       httpClient,
		placements: client,
		retention:  newRetentionCache(cfg.RetentionTTL, cfg.RefetchInterval),
		clusters:   map[string]*clusterPlacements{},
	}
}

func (g *Gate) Admit(ctx context.Context, authorization string) (*Admission, error) {
	arrived := time.Now()
	token, ok := bearer.Token(authorization)
	if !ok {
		return nil, ErrUnauthenticated
	}
	if g.cfg.SystemToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(g.cfg.SystemToken)) == 1 {
		return &Admission{gate: g, ClusterID: systemtenant.ControlPlaneClusterID, controlPlane: true}, nil
	}
	claims, err := g.verify(ctx, token, ingesttoken.Verify)
	if err != nil {
		return nil, err
	}
	admission := &Admission{
		gate: g, cluster: g.cluster(claims.ClusterID), token: token, ClusterID: claims.ClusterID, arrived: arrived,
	}
	if err := admission.refresh(ctx); err != nil {
		return nil, &refusal{cluster: claims.ClusterID, err: err}
	}
	return admission, nil
}

// refusal is a request refused after its token's signature named the cluster that sent it.
type refusal struct {
	cluster string
	err     error
}

func (r *refusal) Error() string { return r.err.Error() }

func (r *refusal) Unwrap() error { return r.err }

// unverifiedSender names the sender of a request refused before a token's signature named its cluster.
const unverifiedSender = "unauthenticated"

// senderOf is the verified cluster a refused request came from, or unverifiedSender.
func senderOf(err error) string {
	if refused, ok := errors.AsType[*refusal](err); ok {
		return refused.cluster
	}
	return unverifiedSender
}

// AuthorizePurge admits a purge token from the API and refuses every other bearer token.
func (g *Gate) AuthorizePurge(ctx context.Context, authorization string) error {
	token, ok := bearer.Token(authorization)
	if !ok {
		return ErrUnauthenticated
	}
	_, err := g.verify(ctx, token, ingesttoken.VerifyPurge)
	return err
}

// verify checks token with verifier against the API's key set, refetching the set once for an
// unknown key.
func (g *Gate) verify(
	ctx context.Context,
	token string,
	verifier func(string, jose.JSONWebKeySet, time.Time) (ingesttoken.Claims, error),
) (ingesttoken.Claims, error) {
	keys, _, err := g.keySet(ctx, false)
	if err != nil {
		return ingesttoken.Claims{}, err
	}
	claims, err := verifier(token, keys, time.Now())
	if errors.Is(err, ingesttoken.ErrUnknownKey) {
		var refreshed bool
		if keys, refreshed, err = g.keySet(ctx, true); err != nil {
			return ingesttoken.Claims{}, err
		}
		if !refreshed {
			return ingesttoken.Claims{}, fmt.Errorf("%w: %w", ErrAuthUnavailable, errJWKSRecent)
		}
		claims, err = verifier(token, keys, time.Now())
	}
	if expired, ok := errors.AsType[*ingesttoken.ExpiredError](err); ok {
		return ingesttoken.Claims{}, &refusal{cluster: expired.ClusterID, err: ErrTokenExpired}
	}
	if err != nil {
		return ingesttoken.Claims{}, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	return claims, nil
}

func (g *Gate) keySet(ctx context.Context, unknownKey bool) (jose.JSONWebKeySet, bool, error) {
	g.keysMu.Lock()
	defer g.keysMu.Unlock()
	if g.keys.Keys != nil && (!unknownKey || time.Since(g.keysAsked) < g.cfg.JWKSRefreshInterval) {
		return g.keys, false, nil
	}
	// A canceled request must not use up the refresh interval.
	keys, err := g.fetchKeys(context.WithoutCancel(ctx))
	g.keysAsked = time.Now()
	if err != nil {
		return jose.JSONWebKeySet{}, false, fmt.Errorf("%w: %w", ErrAuthUnavailable, err)
	}
	g.keys = keys
	return keys, true, nil
}

func (g *Gate) fetchKeys(ctx context.Context) (jose.JSONWebKeySet, error) {
	url := strings.TrimSuffix(g.cfg.ControlPlaneURL, "/") + ingesttoken.JWKSPath
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("build JWKS request: %w", err)
	}
	response, err := g.http.Do(request)
	if err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("fetch JWKS: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return jose.JSONWebKeySet{}, fmt.Errorf("%w: %d", errJWKSStatus, response.StatusCode)
	}
	var keys jose.JSONWebKeySet
	if err := json.NewDecoder(response.Body).Decode(&keys); err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("decode JWKS: %w", err)
	}
	return keys, nil
}

func (g *Gate) cluster(id string) *clusterPlacements {
	g.clustersMu.Lock()
	defer g.clustersMu.Unlock()
	cluster, ok := g.clusters[id]
	if !ok {
		cluster = &clusterPlacements{}
		g.clusters[id] = cluster
	}
	return cluster
}

func (c *clusterPlacements) load(ctx context.Context, g *Gate, token string, maxAge time.Duration) (snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snapshot.fetchedAt.IsZero() || time.Since(c.snapshot.fetchedAt) >= maxAge {
		if err := c.fetch(ctx, g, token); err != nil {
			return snapshot{}, err
		}
	}
	if c.revoked {
		return snapshot{}, ErrClusterRevoked
	}
	return c.snapshot, nil
}

// loadSince returns a snapshot fetched at or after since, fetching at most once per refetch interval. It fails while
// the API is unreachable: the workspace may have been placed after the held snapshot.
func (c *clusterPlacements) loadSince(ctx context.Context, g *Gate, token string, since time.Time) (snapshot, error) {
	c.mu.Lock()
	stale := c.snapshot.fetchedAt.Before(since)
	wait := time.Until(c.snapshot.fetchedAt.Add(g.cfg.RefetchInterval))
	c.mu.Unlock()
	if stale {
		if err := sleep(ctx, wait); err != nil {
			return snapshot{}, err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snapshot.fetchedAt.Before(since) {
		if err := c.fetch(ctx, g, token); err != nil {
			return snapshot{}, err
		}
	}
	if c.revoked {
		return snapshot{}, ErrClusterRevoked
	}
	if c.snapshot.fetchedAt.Before(since) {
		return snapshot{}, c.outage
	}
	return c.snapshot, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait for a placement refetch: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

// fetch brings the snapshot up to date. While the API is unreachable it keeps a snapshot younger than maxOutage and
// asks again at most once per refetch interval.
func (c *clusterPlacements) fetch(ctx context.Context, g *Gate, token string) error {
	held := time.Since(c.snapshot.fetchedAt) < maxOutage
	if !time.Now().Before(c.retryAt) {
		err := c.ask(ctx, g, token)
		if !unreachable(err) {
			return err
		}
		c.outage, c.retryAt = err, time.Now().Add(g.cfg.RefetchInterval)
		if held {
			slog.WarnContext(ctx, "using the last placements while the API is unreachable",
				"error", err, "fetched_at", c.snapshot.fetchedAt, feedbackLogAttribute, true)
		}
	}
	if held {
		return nil
	}
	return c.outage
}

// unreachable reports whether an API call failed without an answer about its caller.
func unreachable(err error) bool {
	code := connect.CodeOf(err)
	return code == connect.CodeUnavailable || code == connect.CodeDeadlineExceeded
}

func (c *clusterPlacements) ask(ctx context.Context, g *Gate, token string) error {
	started := time.Now()
	ctx, info := connect.NewClientContext(ctx)
	info.RequestHeader().Set("Authorization", bearer.Header(token))
	since := time.Now().Add(-g.cfg.MaxRecordLateness - g.cfg.ClockSkew)
	resp, err := g.placements.ListPlacementWindows(ctx, &ingestv1.ListPlacementWindowsRequest{
		Since:       timestamppb.New(since),
		Fingerprint: c.snapshot.fingerprint,
	})
	if err != nil && connect.CodeOf(err) == connect.CodePermissionDenied {
		c.revoked = true
		c.snapshot = snapshot{fetchedAt: started}
		return nil
	}
	if err != nil && connect.CodeOf(err) == connect.CodeUnauthenticated {
		return fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	if err != nil {
		return fmt.Errorf("%w: list placement windows: %w", ErrAuthUnavailable, err)
	}
	if resp.GetUnchanged() {
		c.snapshot.fetchedAt = started
		return nil
	}
	if err = checkRetention(resp.GetRetention()); err != nil {
		return err
	}
	windows := map[string][]window{}
	for _, w := range resp.GetWindows() {
		entry := window{placedAt: w.GetPlacedAt().AsTime()}
		if w.GetRemovedAt() != nil {
			entry.removedAt = w.GetRemovedAt().AsTime()
		}
		windows[w.GetWorkspaceId()] = append(windows[w.GetWorkspaceId()], entry)
	}
	c.snapshot = snapshot{
		windows: windows, retention: resp.GetRetention(), workspaces: resp.GetResourceWorkspaces(),
		fingerprint: resp.GetFingerprint(), fetchedAt: started,
	}
	c.revoked = false
	return nil
}

type Admission struct {
	ClusterID string

	// controlPlane admits a control-plane component, whose every record belongs to the system tenant.
	controlPlane bool
	gate         *Gate
	cluster      *clusterPlacements
	token        string
	placements   snapshot
	// arrived is when the request reached the proxy.
	arrived time.Time
}

type verdict string

const (
	accepted              verdict = ""
	rejectNotPlaced       verdict = "workspace_not_placed"
	rejectOutsideOfWindow verdict = "outside_placement_window"
	rejectTooLate         verdict = "older_than_max_lateness"
	rejectPlatformTenant  verdict = "platform_scope_in_workspace"
	rejectNoResource      verdict = "resource_not_found"
	rejectNoRetention     verdict = "retention_unknown"
	rejectTooLarge        verdict = "expanded_size_exceeded"
	rejectSummary         verdict = "summary_metric"
)

// refresh reloads the cluster's snapshot once it is older than the placement TTL.
func (a *Admission) refresh(ctx context.Context) error {
	if a.controlPlane {
		return nil
	}
	placements, err := a.cluster.load(ctx, a.gate, a.token, a.gate.cfg.PlacementTTL)
	if err != nil {
		return err
	}
	a.placements = placements
	return nil
}

func (a *Admission) check(ctx context.Context, workspaceID, resourceID string, at time.Time) (verdict, error) {
	if workspaceID == "" {
		return accepted, nil
	}
	if at.Before(time.Now().Add(-a.gate.cfg.MaxRecordLateness)) {
		return rejectTooLate, nil
	}
	result := a.match(workspaceID, resourceID, at)
	if result == accepted || !a.mayBeNewlyPlaced(at) {
		return result, nil
	}
	placements, err := a.cluster.loadSince(ctx, a.gate, a.token, a.arrived)
	if err != nil {
		return accepted, err
	}
	a.placements = placements
	return a.match(workspaceID, resourceID, at), nil
}

// mayBeNewlyPlaced reports whether a record at this time can belong to a window the snapshot predates.
func (a *Admission) mayBeNewlyPlaced(at time.Time) bool {
	fetchedAt := a.placements.fetchedAt
	return fetchedAt.Before(a.arrived) && !at.Before(fetchedAt.Add(-a.gate.cfg.ClockSkew))
}

func (a *Admission) match(workspaceID, resourceID string, at time.Time) verdict {
	skew := a.gate.cfg.ClockSkew
	windows, ok := a.placements.windows[workspaceID]
	if !ok {
		return rejectNotPlaced
	}
	for _, w := range windows {
		if at.Before(w.placedAt.Add(-skew)) {
			continue
		}
		if !w.removedAt.IsZero() && !at.Before(w.removedAt.Add(skew)) {
			continue
		}
		if resourceID != "" && a.placements.workspaces[resourceID] != workspaceID {
			return rejectNoResource
		}
		return accepted
	}
	return rejectOutsideOfWindow
}

// system reports whether the resource's records belong to the system tenant: every record of a
// control-plane component, and a cluster's platform-scope records that name no workspace.
func (a *Admission) system(resource pcommon.Resource) bool {
	return a.controlPlane || (platformScope(resource) && workspaceOf(resource) == "")
}

// placed reports whether the workspace has a window on the cluster.
func (a *Admission) placed(workspaceID string) bool {
	_, ok := a.placements.windows[workspaceID]
	return ok
}

// checkRetention refuses a retention of 0 days, which ClickHouse would expire at once.
func checkRetention(days *ingestv1.Retention) error {
	if days.GetLogDays() <= 0 || days.GetTraceDays() <= 0 || days.GetMetricDays() <= 0 {
		return fmt.Errorf("%w: control plane sent a retention of %v", ErrAuthUnavailable, days)
	}
	return nil
}
