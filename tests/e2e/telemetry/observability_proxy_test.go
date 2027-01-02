package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	originHeader        = "Origin"
	contentType         = "Content-Type"
	authorizationHeader = "Authorization"
	protobufContentType = "application/x-protobuf"
	otherWorkspace      = "00000000-0000-7000-8000-999999999999"
	queryWindow         = time.Hour
	ingestTokenTimeout  = time.Minute
	concurrentExports   = 20
	// proxyCacheTTL is the proxy's default INGEST_PLACEMENT_CACHE_TTL and INGEST_RETENTION_CACHE_TTL.
	proxyCacheTTL     = 30 * time.Second
	apiRestartTimeout = 3 * time.Minute
)

// TestIngestStoresLogsWhileTheAPIIsDown stops the API until the proxy's cached placements and retention are stale. It
// runs before the parallel tests, which need the API.
func TestIngestStoresLogsWhileTheAPIIsDown(t *testing.T) {
	w := p.NewTenant(t)
	dir := t.TempDir()
	const app = "e2e-api-outage"
	platform.WriteLocoFile(t, dir, locofile.File{
		Partial:  app,
		Services: map[string]locofile.Service{app: platform.ImageService(p.PublicImage)},
	})
	w.MustLoco(t, dir, "deploy", "--yes")
	token := ingestToken(t)
	stored := func(ctx context.Context, body string) error {
		status, rejected := postLogs(t, ctx, w.ID, "", body, "Bearer "+token)
		if status != http.StatusOK || rejected != 0 {
			return fmt.Errorf("HTTP %d with %d rejected, want 200 with none", status, rejected)
		}
		return nil
	}
	platform.Eventually(t, ingestTokenTimeout, "ingest to accept the placed workspace's log",
		func(ctx context.Context) error { return stored(ctx, "before the outage") })
	var generation int64
	if err := p.DB.QueryRow(t.Context(), "SELECT sync_generation FROM clusters WHERE cluster_key = $1", p.ClusterKey).
		Scan(&generation); err != nil {
		t.Fatal(err)
	}

	p.StopAPI()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), apiRestartTimeout)
		defer cancel()
		if err := p.StartAPI(ctx); err != nil {
			t.Errorf("start the API after the outage: %v", err)
			return
		}
		if err := p.WaitAgentRegistered(ctx, generation); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(proxyCacheTTL + 5*time.Second)
	marker := "e2e-api-outage-" + rand.Text()[:8]
	if err := stored(t.Context(), marker); err != nil {
		t.Fatalf("log of a placed workspace during the outage: %v", err)
	}
	rows, err := p.ClickHouseCount(t.Context(),
		"SELECT count() FROM otel_logs WHERE WorkspaceId = '"+w.ID+"' AND Body = '"+marker+"'")
	if err != nil || rows != 1 {
		t.Fatalf("ClickHouse holds %d rows of the log sent during the outage, %v, want 1", rows, err)
	}
}

// TestObservabilityProxy checks the observability reads and the OTLP ingest proxy: health, token
// authentication, revocation and workspace scope of QueryLogs, its browser CORS answers, and OTLP
// ingest that takes only the enrolled cluster's ingest token and only workspaces placed on it.
func TestObservabilityProxy(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)

	t.Run("health", func(t *testing.T) {
		for _, path := range []string{"/healthz", "/readyz"} {
			if status := httpStatus(t, http.MethodGet, p.ObsProxyURL+path, nil, nil); status != http.StatusOK {
				t.Errorf("observability proxy %s = %d", path, status)
			}
		}
	})

	t.Run("QueryLogs needs a valid token for the workspace", func(t *testing.T) {
		for token, want := range map[string]connect.Code{
			"": connect.CodeUnauthenticated, "loco_k_not-a-token": connect.CodeUnauthenticated,
		} {
			if code := queryLogsCode(t, token, w.ID); code != want {
				t.Errorf("QueryLogs with token %q: code %v, want %v", token, code, want)
			}
		}
		revoked := w.MintToken(t, "e2e-proxy-revoked", tokenv1.Scope_SCOPE_READ)
		if _, err := p.User.Token.RevokeToken(t.Context(), &tokenv1.RevokeTokenRequest{
			Name: "e2e-proxy-revoked", EntityType: tokenv1.EntityType_ENTITY_TYPE_WORKSPACE, EntityId: w.ID,
		}); err != nil {
			t.Fatal(err)
		}
		if code := queryLogsCode(t, revoked, w.ID); code != connect.CodeUnauthenticated {
			t.Errorf("QueryLogs with a revoked token: code %v", code)
		}
		scoped := w.MintToken(t, "e2e-proxy-scoped", tokenv1.Scope_SCOPE_READ)
		if code := queryLogsCode(t, scoped, otherWorkspace); code != connect.CodePermissionDenied {
			t.Errorf("QueryLogs for another workspace: code %v, want permission_denied", code)
		}
		if _, err := p.Clients(scoped).Observability.QueryLogs(t.Context(), queryLogsRequest(w.ID)); err != nil {
			t.Errorf("QueryLogs for the token's workspace: %v", err)
		}
	})

	t.Run("browser preflight and error responses", func(t *testing.T) {
		url := p.APIURL + "/loco.observability.v1.ObservabilityService/QueryLogs"
		preflight := map[string]string{originHeader: platform.DashboardOrigin, "Access-Control-Request-Method": "POST",
			"Access-Control-Request-Headers": "authorization,connect-protocol-version,connect-timeout-ms,content-type"}
		if origin := httpHeader(
			t,
			http.MethodOptions,
			url,
			preflight,
			nil,
			"Access-Control-Allow-Origin",
		); origin != platform.DashboardOrigin {
			t.Errorf("the preflight allows origin %q, want the dashboard", origin)
		}
		body := queryLogsJSON(t, w.ID)
		post := map[string]string{originHeader: platform.DashboardOrigin, contentType: "application/json"}
		if status := httpStatus(t, http.MethodPost, url, post, body); status != http.StatusUnauthorized {
			t.Errorf("an unauthenticated browser request: HTTP %d, want 401", status)
		}
		if origin := httpHeader(
			t,
			http.MethodPost,
			url,
			post,
			body,
			"Access-Control-Allow-Origin",
		); origin != platform.DashboardOrigin {
			t.Errorf("the browser cannot read the authentication error: Access-Control-Allow-Origin %q", origin)
		}
		other := map[string]string{originHeader: "https://other.e2e.test", "Access-Control-Request-Method": "POST"}
		if origin := httpHeader(t, http.MethodOptions, url, other, nil, "Access-Control-Allow-Origin"); origin != "" {
			t.Errorf("another origin is allowed: %q", origin)
		}
	})

	var token string
	t.Run("OTLP ingest requires the enrolled cluster's token", func(t *testing.T) {
		platform.Eventually(
			t,
			ingestTokenTimeout,
			"the agent to write the ingest token",
			func(ctx context.Context) error {
				var err error
				if token, err = p.IngestToken(ctx, p.CollectorNamespace()); err == nil && token == "" {
					err = errors.New("empty ingest token")
				}
				return err
			},
		)
		node, err := p.IngestToken(t.Context(), p.NodeCollectorNamespace())
		if err != nil {
			t.Fatal(err)
		}
		if node != token {
			t.Error("the node collector namespace holds another ingest token")
		}
		marker := "e2e-otlp-ingest-" + rand.Text()[:8]
		for name, header := range map[string]string{
			"no": "", "a forged": "Bearer " + forged(token), "a user session": "Bearer " + p.UserToken,
		} {
			if status, _ := postLogs(t, t.Context(), w.ID, "", marker, header); status != http.StatusUnauthorized {
				t.Errorf("OTLP with %s token: HTTP %d, want 401", name, status)
			}
		}
	})

	t.Run("OTLP ingest accepts placed workspaces only", func(t *testing.T) {
		dir := t.TempDir()
		const app = "e2e-otlp-ingest"
		platform.WriteLocoFile(
			t,
			dir,
			locofile.File{
				Partial:  app,
				Services: map[string]locofile.Service{app: platform.ImageService(p.PublicImage)},
			},
		)
		w.MustLoco(t, dir, "deploy", "--yes")
		marker := "e2e-otlp-ingest-" + rand.Text()[:8]
		// Other ingesters can warm the placement cache before this workspace deploys.
		platform.Eventually(
			t,
			ingestTokenTimeout,
			"ingest admission to observe the placed workspace",
			func(ctx context.Context) error {
				status, rejected := postLogs(
					t,
					ctx,
					w.ID,
					"",
					`{"msg":"`+marker+`","method":"PATCH"}`,
					"Bearer "+token,
				)
				if status != http.StatusOK || rejected != 0 {
					return fmt.Errorf(
						"logs of a placed workspace: HTTP %d with %d rejected, want 200 with none",
						status,
						rejected,
					)
				}
				return nil
			},
		)
		status, rejected := postLogs(
			t,
			t.Context(),
			otherWorkspace,
			"",
			"e2e-otlp-rejected-"+rand.Text()[:8],
			"Bearer "+token,
		)
		if status != http.StatusOK || rejected != 1 {
			t.Errorf(
				"logs of an unplaced workspace: HTTP %d with %d rejected, want 200 with one rejected through partial success",
				status,
				rejected,
			)
		}
		auth := map[string]string{authorizationHeader: "Bearer " + token}
		protobuf := map[string]string{authorizationHeader: "Bearer " + token, contentType: protobufContentType}
		if status := httpStatus(
			t,
			http.MethodPost,
			p.OTLPURL+"/v1/logs",
			protobuf,
			[]byte{0xff, 0xff},
		); status != http.StatusBadRequest {
			t.Errorf("an undecodable OTLP request: HTTP %d, want 400", status)
		}
		auth[contentType] = "application/json"
		if status := httpStatus(
			t,
			http.MethodPost,
			p.OTLPURL+"/v1/logs",
			auth,
			[]byte("{}"),
		); status != http.StatusUnsupportedMediaType {
			t.Errorf("OTLP/JSON: HTTP %d, want 415", status)
		}
		query := p.Clients(w.MintToken(t, "e2e-proxy-ingest", tokenv1.Scope_SCOPE_READ))
		request := queryLogsRequest(w.ID)
		request.Params.Query = "@method:PATCH"
		logs, err := query.Observability.QueryLogs(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range logs.GetEntries() {
			found = found || strings.Contains(entry.GetBody(), marker)
		}
		if !found {
			t.Errorf(
				"QueryLogs @method:PATCH does not return the record written through OTLP ingest (%d entries)",
				len(logs.GetEntries()),
			)
		}
	})

	t.Run("concurrent OTLP exports are stored before they are acknowledged", func(t *testing.T) {
		concurrentExportsAreStored(t, w, token)
	})
}

// concurrentExportsAreStored sends concurrent OTLP exports of w's logs and reads every
// acknowledged record back at once.
func concurrentExportsAreStored(t *testing.T, w *platform.Workspace, token string) {
	t.Helper()
	batch := "e2e-otlp-concurrent-" + rand.Text()[:8]
	statuses := make([]int, concurrentExports)
	errs := make([]error, concurrentExports)
	payloads := make([][]byte, concurrentExports)
	for i := range payloads {
		payloads[i] = platform.OTLPLogs(t, w.ID, "", batchLog(batch, i))
	}
	var wg sync.WaitGroup
	for i, payload := range payloads {
		wg.Go(func() { statuses[i], errs[i] = exportLogs(t.Context(), payload, token) })
	}
	wg.Wait()
	for i := range concurrentExports {
		if errs[i] != nil || statuses[i] != http.StatusOK {
			t.Fatalf("export %d: HTTP %d, %v", i, statuses[i], errs[i])
		}
	}
	query := p.Clients(w.MintToken(t, "e2e-proxy-concurrent", tokenv1.Scope_SCOPE_READ))
	request := queryLogsRequest(w.ID)
	request.Params.Query = "@batch:" + batch
	request.Params.PageSize = 2 * concurrentExports
	logs, err := query.Observability.QueryLogs(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]bool{}
	for _, entry := range logs.GetEntries() {
		stored[entry.GetBody()] = true
	}
	for i := range concurrentExports {
		if !stored[batchLog(batch, i)] {
			t.Errorf("acknowledged export %d is not stored (%d of %d found)", i, len(stored), concurrentExports)
		}
	}
}

func batchLog(batch string, i int) string {
	return fmt.Sprintf(`{"msg":%q,"batch":%q}`, fmt.Sprintf("%s-%d", batch, i), batch)
}

// exportLogs posts an OTLP/HTTP protobuf logs payload with the ingest token and returns the HTTP
// status; it is safe to call from several goroutines.
func exportLogs(ctx context.Context, payload []byte, token string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.OTLPURL+"/v1/logs", bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	request.Header.Set(contentType, protobufContentType)
	request.Header.Set(authorizationHeader, "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		return 0, err
	}
	return response.StatusCode, nil
}

func queryLogsRequest(workspaceID string) *observabilityv1.QueryLogsRequest {
	now := time.Now()
	return &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: workspaceID},
		Params: &observabilityv1.QueryLogsParams{
			StartTime: timestamppb.New(now.Add(-queryWindow)),
			EndTime:   timestamppb.New(now),
		},
	}
}

func queryLogsJSON(t *testing.T, workspaceID string) []byte {
	t.Helper()
	body, err := protojson.Marshal(queryLogsRequest(workspaceID))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func queryLogsCode(t *testing.T, token, workspaceID string) connect.Code {
	t.Helper()
	_, err := p.Clients(token).Observability.QueryLogs(t.Context(), queryLogsRequest(workspaceID))
	return connect.CodeOf(err)
}

// forged keeps a token's header and claims and replaces its signature.
func forged(token string) string {
	signature := make([]byte, 64)
	_, _ = rand.Read(signature)
	return token[:strings.LastIndex(token, ".")+1] + base64.RawURLEncoding.EncodeToString(signature)
}

// postLogs posts one OTLP/HTTP protobuf log record of workspaceID and resourceID, if set, to the
// ingest proxy and returns the HTTP status and the records the proxy reports rejected.
func postLogs(t *testing.T, ctx context.Context, workspaceID, resourceID, body, authorization string) (int, int64) {
	t.Helper()
	payload := platform.OTLPLogs(t, workspaceID, resourceID, body)
	headers := map[string]string{contentType: protobufContentType}
	if authorization != "" {
		headers[authorizationHeader] = authorization
	}
	response := do(t, ctx, http.MethodPost, p.OTLPURL+"/v1/logs", headers, payload)
	if response.status != http.StatusOK {
		return response.status, 0
	}
	decoded := plogotlp.NewExportResponse()
	if err := decoded.UnmarshalProto(response.body); err != nil {
		t.Fatalf("decode the export response: %v", err)
	}
	return response.status, decoded.PartialSuccess().RejectedLogRecords()
}

type httpResponse struct {
	status int
	header http.Header
	body   []byte
}

func do(t *testing.T, ctx context.Context, method, url string, headers map[string]string, body []byte) httpResponse {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return httpResponse{status: response.StatusCode, header: response.Header, body: data}
}

func httpStatus(t *testing.T, method, url string, headers map[string]string, body []byte) int {
	t.Helper()
	return do(t, t.Context(), method, url, headers, body).status
}

func httpHeader(t *testing.T, method, url string, headers map[string]string, body []byte, name string) string {
	t.Helper()
	return do(t, t.Context(), method, url, headers, body).header.Get(name)
}
