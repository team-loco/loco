package installation

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/logquery"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	verificationPort          int32 = 8080
	verificationPoll                = 2 * time.Second
	verificationCleanup             = time.Minute
	verificationResponseLimit       = 4096
	verificationLogSeconds          = 1
	verificationVariable            = "LOCO_VERIFY_SECRET"
	verificationSecretPrefix        = "LOCO_VERIFY_"
)

var (
	errVerification       = errors.New("installation source verification failed")
	errVerificationTarget = errors.New(
		"verification requires a build-enabled worker that the environment deploys to",
	)
	errVerificationWorkerUnavailable = errors.New(
		"the worker is not available: it is offline or not healthy",
	)
	errVerificationBuild          = fmt.Errorf("verify source build: %w", errVerification)
	errVerificationHTTPS          = fmt.Errorf("verify HTTPS: %w", errVerification)
	errVerificationLogs           = fmt.Errorf("verify application logs: %w", errVerification)
	errVerificationCleanup        = errors.New("verification resource cleanup failed")
	errVerificationSecretDelivery = fmt.Errorf("verify deployed secret delivery: %w", errVerification)
	errVerificationSecretStorage  = fmt.Errorf("verify encrypted secret storage: %w", errVerification)
	errVerificationCAFile         = errors.New("CA file contains no PEM certificate")
)

type Status struct {
	Phase   string         `json:"phase"`
	Workers []WorkerStatus `json:"workers"`
}
type WorkerStatus struct {
	Name      string `json:"name"`
	ClusterID string `json:"clusterID"`
	Ready     bool   `json:"ready"`
}

type VerificationTarget struct {
	Worker        string
	EnvironmentID string
	CAFile        string
}

func verifyApplication(
	ctx context.Context,
	clients *rpc.Clients,
	probe *http.Client,
	region, appDomain string,
	environment *environmentv1.Environment,
) (err error) {
	started := timestamppb.Now()
	name := "verify-" + uuid.NewString()
	marker := "loco-" + uuid.NewString()
	secret := rand.Text()
	secretName := verificationSecretPrefix + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", ""))
	secretDigest := sha256.Sum256([]byte(secret))
	secretProof := hex.EncodeToString(secretDigest[:])
	domain := name + "." + appDomain
	configuration, configErr := clients.Config.GetConfig(ctx, &configv1.GetConfigRequest{})
	if configErr != nil {
		return errVerification
	}
	defaults := configuration.GetServiceDefaults()
	file := locofile.File{Version: locofile.Version, Partial: name, Services: map[string]locofile.Service{name: {
		Dockerfile: locofile.DefaultDockerfile,
		Port:       new(verificationPort),
		Domains:    []string{domain},
		Env:        map[string]string{verificationVariable: "${{ secrets." + secretName + " }}"},
		Health: &locofile.Health{
			Path: "/",
		},
		Regions: map[string]locofile.Region{
			region: {
				CPU:      defaults.GetCpu(),
				Memory:   defaults.GetMemory(),
				Replicas: &locofile.Replicas{Min: new(defaults.GetMinReplicas()), Max: new(defaults.GetMaxReplicas())},
			},
		},
	}}}
	data, marshalErr := json.Marshal(file)
	if marshalErr != nil {
		return errVerification
	}
	if _, setErr := clients.Secret.SetSecrets(ctx, &secretv1.SetSecretsRequest{
		EnvironmentId: environment.GetId(),
		Values:        map[string]string{secretName: secret},
	}); setErr != nil {
		return errVerificationSecretStorage
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), verificationCleanup)
		defer cancel()
		if _, deleteErr := clients.Secret.DeleteSecrets(cleanup, &secretv1.DeleteSecretsRequest{
			EnvironmentId: environment.GetId(),
			Names:         []string{secretName},
		}); deleteErr != nil {
			err = errors.Join(err, errVerificationCleanup)
		}
	}()
	plan, planErr := clients.Plan.Plan(ctx, &planv1.PlanRequest{File: data, EnvironmentId: environment.GetId()})
	if planErr != nil {
		return errVerification
	}
	var resourceID string
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), verificationCleanup)
		defer cancel()
		if resourceID == "" {
			resource, lookupErr := clients.Resource.GetResource(
				cleanup,
				verificationResourceKey(environment.GetWorkspaceId(), name),
			)
			if connect.CodeOf(lookupErr) == connect.CodeNotFound {
				return
			}
			if lookupErr != nil || resource.GetResource().GetPartial() != name {
				err = errors.Join(err, errVerificationCleanup)
				return
			}
			resourceID = resource.GetResource().GetId()
		}
		if _, cleanupErr := clients.Resource.DeleteResource(
			cleanup,
			&resourcev1.DeleteResourceRequest{ResourceId: resourceID},
		); cleanupErr != nil {
			err = errors.Join(err, errVerificationCleanup)
		}
	}()
	if _, provisionErr := clients.Plan.Apply(ctx, &planv1.ApplyRequest{
		File:          data,
		EnvironmentId: environment.GetId(),
		Revision:      plan.GetRevision(),
		Images:        plan.GetImages(),
		Provision:     []string{name},
	}); provisionErr != nil {
		return errVerification
	}
	resource, lookupErr := clients.Resource.GetResource(
		ctx,
		verificationResourceKey(environment.GetWorkspaceId(), name),
	)
	if lookupErr != nil || resource.GetResource().GetPartial() != name {
		return errVerification
	}
	resourceID = resource.GetResource().GetId()
	archive, archiveErr := verificationArchive(marker)
	if archiveErr != nil {
		return archiveErr
	}
	build, buildErr := clients.Build.CreateBuild(ctx, &buildv1.CreateBuildRequest{
		ResourceId: resourceID, DockerfilePath: new(locofile.DefaultDockerfile), SourceSize: int64(len(archive)),
	})
	if buildErr != nil {
		return errVerification
	}
	if uploadErr := verificationUpload(ctx, build.GetUploadUrl(), archive); uploadErr != nil {
		return uploadErr
	}
	if _, startErr := clients.Build.StartBuild(
		ctx,
		&buildv1.StartBuildRequest{BuildId: build.GetBuildId()},
	); startErr != nil {
		return errVerification
	}
	if waitErr := verificationBuild(ctx, clients, build.GetBuildId()); waitErr != nil {
		return waitErr
	}
	plan, planErr = clients.Plan.Plan(ctx, &planv1.PlanRequest{File: data, EnvironmentId: environment.GetId()})
	if planErr != nil || len(plan.GetErrors()) > 0 {
		return errVerification
	}
	if _, applyErr := clients.Plan.Apply(ctx, &planv1.ApplyRequest{
		File: data, EnvironmentId: environment.GetId(), Revision: plan.GetRevision(), Images: plan.GetImages(),
		Builds: map[string]string{name: build.GetBuildId()},
	}); applyErr != nil {
		return errVerification
	}
	if probeErr := verificationProbe(ctx, probe, "https://"+domain, marker); probeErr != nil {
		return probeErr
	}
	if probeErr := verificationProbe(ctx, probe, "https://"+domain+"/cgi-bin/proof", secretProof); probeErr != nil {
		return errVerificationSecretDelivery
	}
	request := &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{
			WorkspaceId:   environment.GetWorkspaceId(),
			EnvironmentId: environment.GetId(),
			ResourceIds:   []string{resourceID},
		},
		Params: &observabilityv1.QueryLogsParams{
			Query:     logquery.Quote(marker) + " region:" + logquery.Quote(region),
			StartTime: started,
		},
	}
	if logsErr := verificationLogs(ctx, clients, request, marker); logsErr != nil {
		return logsErr
	}
	return nil
}

func verificationResourceKey(workspace, name string) *resourcev1.GetResourceRequest {
	return &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_SlugKey{
			SlugKey: &resourcev1.GetResourceSlugKey{WorkspaceId: workspace, Slug: name},
		},
	}
}

func verificationArchive(marker string) ([]byte, error) {
	files := map[string]string{
		"Dockerfile": fmt.Sprintf(
			probeDockerfile+"COPY --chmod=0444 index.html /www/index.html\n"+
				"COPY --chmod=0555 proof /www/cgi-bin/proof\nRUN chmod 0555 /www\nUSER 65534\n"+
				"CMD [\"sh\",\"-c\",\"while :; do echo %s; sleep %d; done & exec httpd -f -p %d -h /www\"]\n",
			marker, verificationLogSeconds, verificationPort,
		),
		"index.html": marker,
		"proof": "#!/bin/sh\nprintf 'Content-Type: text/plain\\r\\n\\r\\n'\n" +
			"printf %s \"$" + verificationVariable + "\" | sha256sum | cut -d' ' -f1 | tr -d '\\n'\n",
	}
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	writer := tar.NewWriter(compressed)
	for name, data := range files {
		header := &tar.Header{Name: name, Size: int64(len(data)), Mode: 0600}
		if err := writer.WriteHeader(header); err != nil {
			return nil, errVerification
		}
		if _, err := io.WriteString(writer, data); err != nil {
			return nil, errVerification
		}
	}
	if err := writer.Close(); err != nil {
		return nil, errVerification
	}
	if err := compressed.Close(); err != nil {
		return nil, errVerification
	}
	return archive.Bytes(), nil
}

func verificationUpload(ctx context.Context, url string, data []byte) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(data))
	if err != nil {
		return errVerification
	}
	request.Header.Set("Content-Type", "application/gzip")
	response, err := rpc.NewHTTPClient().Do(request)
	if err != nil {
		return errVerification
	}
	closeErr := response.Body.Close()
	if closeErr != nil || response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return errVerification
	}
	return nil
}

func verificationBuild(ctx context.Context, clients *rpc.Clients, id string) error {
	for {
		response, err := clients.Build.GetBuild(ctx, &buildv1.GetBuildRequest{BuildId: id})
		if err != nil {
			return errVerificationBuild
		}
		switch response.GetBuild().GetStatus() {
		case buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED:
			return nil
		case buildv1.BuildStatus_BUILD_STATUS_FAILED:
			return errVerificationBuild
		case buildv1.BuildStatus_BUILD_STATUS_CANCELED:
			return errVerificationBuild
		}
		if err := verificationWait(ctx); err != nil {
			return errVerificationBuild
		}
	}
}

func verificationClient(caFile string) (*http.Client, error) {
	var roots *x509.CertPool
	if caFile != "" {
		data, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read CA file: %w", err)
		}
		roots, err = x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("load system certificate roots: %w", err)
		}
		if !roots.AppendCertsFromPEM(data) {
			return nil, errVerificationCAFile
		}
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func verificationProbe(ctx context.Context, client *http.Client, url, marker string) error {
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return errVerificationHTTPS
		}
		response, err := client.Do(request)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(response.Body, verificationResponseLimit))
			closeErr := response.Body.Close()
			if readErr != nil || closeErr != nil {
				return errVerificationHTTPS
			}
			if response.StatusCode == http.StatusOK && string(body) == marker {
				return nil
			}
		}
		if err := verificationWait(ctx); err != nil {
			return errVerificationHTTPS
		}
	}
}

func verificationLogs(
	ctx context.Context,
	clients *rpc.Clients,
	request *observabilityv1.QueryLogsRequest,
	marker string,
) error {
	for {
		request.Params.EndTime = timestamppb.Now()
		response, err := clients.Observability.QueryLogs(ctx, request)
		if err != nil {
			return errVerificationLogs
		}
		for _, entry := range response.GetEntries() {
			if strings.Contains(entry.GetBody(), marker) {
				return nil
			}
		}
		if err := verificationWait(ctx); err != nil {
			return errVerificationLogs
		}
	}
}

func verificationWait(ctx context.Context) error {
	timer := time.NewTimer(verificationPoll)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return errVerification
	case <-timer.C:
		return nil
	}
}

//go:embed probe.Dockerfile
var probeDockerfile string

func VerifyAPI(ctx context.Context, clients *rpc.Clients, target VerificationTarget) (Status, error) {
	probe, err := verificationClient(target.CAFile)
	if err != nil {
		return Status{}, err
	}
	environment, err := clients.Environment.GetEnvironment(
		ctx,
		&environmentv1.GetEnvironmentRequest{EnvironmentId: target.EnvironmentID},
	)
	if err != nil {
		return Status{}, err
	}
	region, domain, err := verificationRegion(ctx, clients, target)
	if err != nil {
		return Status{}, err
	}
	err = verifyApplication(ctx, clients, probe, region.GetRegion(), domain, environment.GetEnvironment())
	if err != nil {
		return Status{}, err
	}
	worker := region.GetCluster()
	return Status{
		Phase:   "verified",
		Workers: []WorkerStatus{{Name: worker.GetName(), ClusterID: worker.GetId(), Ready: true}},
	}, nil
}

// verificationRegion finds the region whose deploys from the environment land on the worker, and
// an app domain the worker serves.
func verificationRegion(
	ctx context.Context,
	clients *rpc.Clients,
	target VerificationTarget,
) (*resourcev1.RegionInfo, string, error) {
	regions, err := clients.Resource.ListRegions(
		ctx,
		&resourcev1.ListRegionsRequest{EnvironmentId: target.EnvironmentID},
	)
	if err != nil {
		return nil, "", err
	}
	index := slices.IndexFunc(regions.GetRegions(), func(region *resourcev1.RegionInfo) bool {
		cluster := region.GetCluster()
		return cluster.GetName() == target.Worker || cluster.GetId() == target.Worker
	})
	if index < 0 || !regions.GetRegions()[index].GetCluster().GetBuilds() {
		return nil, "", errVerificationTarget
	}
	region := regions.GetRegions()[index]
	if !takesDeploys(region) {
		return nil, "", errVerificationWorkerUnavailable
	}
	domains, err := clients.Domain.ListAppDomains(
		ctx,
		&domainv1.ListAppDomainsRequest{EnvironmentId: target.EnvironmentID},
	)
	if err != nil {
		return nil, "", err
	}
	for _, domain := range domains.GetAppDomains() {
		if slices.Contains(domain.GetRegions(), region.GetRegion()) {
			return region, domain.GetDomain(), nil
		}
	}
	return nil, "", errVerificationTarget
}

// takesDeploys matches the healthy, recently heard-from clusters deploys land on.
func takesDeploys(region *resourcev1.RegionInfo) bool {
	offline := region.GetAvailability() == resourcev1.RegionAvailability_REGION_AVAILABILITY_OFFLINE
	return !offline && region.GetHealthStatus() == "healthy"
}
